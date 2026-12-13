package apiv1

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrStreamNotSupported is returned by Client.Stream if the daemon has no event stream (404), e.g. because it is
// older than the push API. Clients can fall back to polling the REST endpoints.
var ErrStreamNotSupported = errors.New("the fan2go daemon has no event stream (" + StreamPath + "), it may be too old")

// maxEventSize is the largest event the client accepts. A snapshot carries the RPM curves of all fans, a history
// event the values of the last minutes (the daemon keeps it below half of this, see internal/live).
const maxEventSize = 16 << 20

// Event is one event of the stream. Exactly one of the data fields is set, matching Type. Events of unknown types
// (from a newer daemon) are passed on with only Type and Data set.
type Event struct {
	Type string
	// Data is the raw JSON of the event.
	Data json.RawMessage

	Snapshot *Snapshot
	History  *History
	Values   *Values
	Fan      *FanUpdate
	Warnings []WarningEntry
}

// Client connects to the push API of a fan2go daemon.
type Client struct {
	// BaseURL is the URL of the REST API, e.g. "http://127.0.0.1:9001".
	BaseURL string
	// HTTPClient is used for the requests, http.DefaultClient if nil. It must not have a Timeout, since the stream
	// doesn't end on its own.
	HTTPClient *http.Client
}

// StreamOptions are the options of Client.Stream.
type StreamOptions struct {
	// Interval is the minimum time between two values events, see IntervalParam. 0 means every control cycle.
	Interval time.Duration
	// MaxHistory limits the history sent after the snapshot to the cycles of the last MaxHistory, see
	// HistoryParam. 0 means all recorded cycles.
	MaxHistory time.Duration
	// NoHistory asks for no history event.
	NoHistory bool
	// OnPing, if set, is called for every comment line of the stream, e.g. the keep-alive ping the daemon sends every
	// PingInterval. It runs on the goroutine of Stream, like onEvent. Clients that detect dead connections by the time
	// since the last event use it to keep the connection of a daemon with a long control cycle alive.
	OnPing func()
}

// Stream connects to the event stream and calls onEvent for every event, in order, until ctx is done, the
// connection ends or onEvent returns an error. The first event is always a snapshot.
//
// It returns ctx.Err() if ctx is done, ErrStreamNotSupported if the daemon has no stream, the error of onEvent, or
// the error that ended the connection (io.ErrUnexpectedEOF if the daemon closed it, e.g. on a config reload). It
// doesn't reconnect: callers reconnect after a delay and start over with the next snapshot.
func (c *Client) Stream(ctx context.Context, opts StreamOptions, onEvent func(Event) error) error {
	streamURL, err := c.streamURL(opts)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")

	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrStreamNotSupported
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("event stream: unexpected status %s", resp.Status)
	}
	if mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mediaType != "text/event-stream" {
		// e.g. a proxy's error page
		return fmt.Errorf("event stream: unexpected content type %q", resp.Header.Get("Content-Type"))
	}

	err = readEvents(resp.Body, onEvent, opts.OnPing)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (c *Client) streamURL(opts StreamOptions) (string, error) {
	base, err := url.Parse(strings.TrimSuffix(c.BaseURL, "/"))
	if err != nil {
		return "", fmt.Errorf("invalid base URL %q: %w", c.BaseURL, err)
	}
	u := base.JoinPath(StreamPath)
	// JoinPath drops the trailing slash of StreamPath
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	q := u.Query()
	if opts.Interval > 0 {
		q.Set(IntervalParam, opts.Interval.String())
	}
	switch {
	case opts.NoHistory:
		q.Set(HistoryParam, "0")
	case opts.MaxHistory > 0:
		q.Set(HistoryParam, opts.MaxHistory.String())
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// readEvents parses a text/event-stream body (https://html.spec.whatwg.org/multipage/server-sent-events.html) and
// calls onEvent for each event with data, and onPing (if not nil) for each comment line. Lines end with LF, CRLF or CR. The "id" and "retry" fields are ignored:
// every connection starts with a snapshot.
func readEvents(body io.Reader, onEvent func(Event) error, onPing func()) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64<<10), maxEventSize)
	scanner.Split(scanLines())

	first := true
	var eventType string
	var data bytes.Buffer
	for scanner.Scan() {
		line := scanner.Bytes()
		if first {
			line = bytes.TrimPrefix(line, []byte("\uFEFF"))
			first = false
		}
		if len(line) == 0 {
			// the end of an event
			if data.Len() > 0 {
				if eventType == "" {
					eventType = "message"
				}
				event, err := decodeEvent(eventType, bytes.TrimSuffix(data.Bytes(), []byte("\n")))
				if err != nil {
					return err
				}
				if err := onEvent(event); err != nil {
					return err
				}
			}
			eventType = ""
			data.Reset()
			continue
		}
		if line[0] == ':' {
			// a comment, e.g. the keep-alive ping
			if onPing != nil {
				onPing()
			}
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			eventType = string(value)
		case "data":
			if data.Len()+len(value) >= maxEventSize {
				return fmt.Errorf("event stream: event larger than %d bytes", maxEventSize)
			}
			data.Write(value)
			data.WriteByte('\n')
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errUnexpectedEOF
}

// scanLines returns a bufio.SplitFunc that splits at LF, CRLF and CR, the line endings of text/event-stream. A CR is
// the end of a line right away, so an event isn't held back until the next byte arrives; an LF right after it is
// skipped then.
func scanLines() bufio.SplitFunc {
	skipLF := false
	return func(data []byte, atEOF bool) (int, []byte, error) {
		// skipped is the LF of a CRLF whose CR ended the previous line. It is skipped in the same call: a Scanner
		// reads more data before it calls again after a call without a token.
		skipped := 0
		if skipLF && len(data) > 0 {
			skipLF = false
			if data[0] == '\n' {
				skipped = 1
				data = data[1:]
			}
		}
		if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
			skipLF = data[i] == '\r'
			return skipped + i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return skipped + len(data), data, nil
		}
		return skipped, nil, nil
	}
}

var errUnexpectedEOF = fmt.Errorf("event stream ended: %w", io.ErrUnexpectedEOF)

func decodeEvent(eventType string, data []byte) (Event, error) {
	event := Event{Type: eventType, Data: json.RawMessage(bytes.Clone(data))}
	var target any
	switch eventType {
	case EventSnapshot:
		event.Snapshot = &Snapshot{}
		target = event.Snapshot
	case EventHistory:
		event.History = &History{}
		target = event.History
	case EventValues:
		event.Values = &Values{}
		target = event.Values
	case EventFan:
		event.Fan = &FanUpdate{}
		target = event.Fan
	case EventWarnings:
		target = &event.Warnings
	default:
		return event, nil
	}
	if err := json.Unmarshal(data, target); err != nil {
		return Event{}, fmt.Errorf("event stream: invalid %s event: %w", eventType, err)
	}
	return event, nil
}

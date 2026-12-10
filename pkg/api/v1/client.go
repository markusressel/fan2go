package apiv1

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrStreamNotSupported is returned by Client.Stream if the daemon has no event stream (404), e.g. because it is
// older than the push API. Clients can fall back to polling the REST endpoints.
var ErrStreamNotSupported = errors.New("the fan2go daemon has no event stream (" + StreamPath + "), it may be too old")

// maxEventSize is the largest event the client accepts. A snapshot carries the RPM curves of all fans.
const maxEventSize = 16 << 20

// Event is one event of the stream. Exactly one of the data fields is set, matching Type. Events of unknown types
// (from a newer daemon) are passed on with only Type and Data set.
type Event struct {
	Type string
	// Data is the raw JSON of the event.
	Data json.RawMessage

	Snapshot *Snapshot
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
}

// Stream connects to the event stream and calls onEvent for every event, in order, until ctx is done, the
// connection ends or onEvent returns an error. The first event is always a snapshot.
//
// It returns ctx.Err() if ctx is done, ErrStreamNotSupported if the daemon has no stream, the error of onEvent, or
// the error that ended the connection (io.ErrUnexpectedEOF if the daemon closed it, e.g. on a config reload). It
// doesn't reconnect: callers reconnect after a delay and start over with the next snapshot.
func (c *Client) Stream(ctx context.Context, opts StreamOptions, onEvent func(Event) error) error {
	streamUrl, err := c.streamUrl(opts)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamUrl, nil)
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

	err = readEvents(resp.Body, onEvent)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (c *Client) streamUrl(opts StreamOptions) (string, error) {
	base, err := url.Parse(strings.TrimSuffix(c.BaseURL, "/"))
	if err != nil {
		return "", fmt.Errorf("invalid base URL %q: %w", c.BaseURL, err)
	}
	u := base.JoinPath(StreamPath)
	// JoinPath drops the trailing slash of StreamPath
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	if opts.Interval > 0 {
		q := u.Query()
		q.Set(IntervalParam, opts.Interval.String())
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

// readEvents parses a text/event-stream body (https://html.spec.whatwg.org/multipage/server-sent-events.html) and
// calls onEvent for each event with data.
func readEvents(body io.Reader, onEvent func(Event) error) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64<<10), maxEventSize)

	eventType := ""
	var data bytes.Buffer
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			// end of an event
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
		if strings.HasPrefix(line, ":") {
			// comment, e.g. the keep-alive ping
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventType = value
		case "data":
			data.WriteString(value)
			data.WriteByte('\n')
		}
		// "id" and "retry" are not used: every connection starts with a snapshot
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errUnexpectedEOF
}

var errUnexpectedEOF = fmt.Errorf("event stream ended: %w", io.ErrUnexpectedEOF)

func decodeEvent(eventType string, data []byte) (Event, error) {
	event := Event{Type: eventType, Data: json.RawMessage(bytes.Clone(data))}
	var target any
	switch eventType {
	case EventSnapshot:
		event.Snapshot = &Snapshot{}
		target = event.Snapshot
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

package apiv1

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClient_Stream_DecodesEvents(t *testing.T) {
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		assert.Equal(t, StreamPath, r.URL.Path)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, ": ping\n\n")
		_, _ = fmt.Fprint(w, "event: snapshot\nid: 1\ndata: {\"generation\":\"g1\",\"seq\":1,\"fans\":{\"cpu\":{\"config\":{\"id\":\"cpu\"},\"maxPwm\":255,\"fanCurveData\":{\"0\":0,\"255\":1800},\"pwm\":100,\"targetPwm\":null,\"rpm\":900}}}\n\n")
		_, _ = fmt.Fprint(w, "event: values\nid: 2\ndata: {\"generation\":\"g1\",\"seq\":2,\"fans\":{\"cpu\":{\"pwm\":110,\"rpm\":950,\"rpmMovingAvg\":940}},\"sensors\":{\"t\":{\"value\":42000,\"stale\":true}}}\n\n")
		_, _ = fmt.Fprint(w, "event: warnings\ndata: [{\"kind\":\"fan\",\"id\":\"cpu\",\"code\":\"flatRpmCurve\",\"message\":\"m\"}]\n\n")
		_, _ = fmt.Fprint(w, "event: future\ndata: {\"x\":1}\n\n")
	}))
	defer server.Close()

	var events []Event
	pingsBeforeFirstEvent := -1
	pings := 0
	opts := StreamOptions{Interval: 500 * time.Millisecond, OnPing: func() { pings++ }}
	err := (&Client{BaseURL: server.URL + "/"}).Stream(context.Background(), opts, func(e Event) error {
		if pingsBeforeFirstEvent < 0 {
			pingsBeforeFirstEvent = pings
		}
		events = append(events, e)
		return nil
	})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, 1, pingsBeforeFirstEvent, "the ping is reported in order, before the snapshot")
	assert.Equal(t, 1, pings)
	assert.Equal(t, "interval=500ms", gotQuery)

	require.Len(t, events, 4)
	require.NotNil(t, events[0].Snapshot)
	fan := events[0].Snapshot.Fans["cpu"]
	require.NotNil(t, fan.MaxPwm)
	assert.Equal(t, 255, *fan.MaxPwm)
	assert.Nil(t, fan.MinPwm, "missing")
	require.NotNil(t, fan.Pwm)
	assert.Equal(t, 100, *fan.Pwm)
	assert.Nil(t, fan.TargetPwm, "null")
	assert.Equal(t, 1800.0, fan.FanCurveData[255])
	assert.JSONEq(t, `{"id":"cpu"}`, string(fan.Config))

	require.NotNil(t, events[1].Values)
	assert.Equal(t, uint64(2), events[1].Values.Seq)
	require.NotNil(t, events[1].Values.Fans["cpu"].Rpm)
	assert.Equal(t, 950, *events[1].Values.Fans["cpu"].Rpm)
	assert.True(t, events[1].Values.Sensors["t"].Stale)

	assert.Equal(t, []WarningEntry{{Kind: "fan", ID: "cpu", Code: "flatRpmCurve", Message: "m"}}, events[2].Warnings)

	assert.Equal(t, "future", events[3].Type)
	assert.JSONEq(t, `{"x":1}`, string(events[3].Data))
}

func TestClient_Stream_NotSupported(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	err := (&Client{BaseURL: server.URL}).Stream(context.Background(), StreamOptions{}, func(Event) error { return nil })
	assert.ErrorIs(t, err, ErrStreamNotSupported)
}

func TestClient_Stream_StopsOnHandlerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: values\ndata: {}\n\nevent: values\ndata: {}\n\n")
	}))
	defer server.Close()

	stop := errors.New("stop")
	calls := 0
	err := (&Client{BaseURL: server.URL}).Stream(context.Background(), StreamOptions{}, func(Event) error {
		calls++
		return stop
	})
	assert.ErrorIs(t, err, stop)
	assert.Equal(t, 1, calls)
}

func TestClient_Stream_ContextCancel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: values\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	err := (&Client{BaseURL: server.URL}).Stream(ctx, StreamOptions{}, func(Event) error {
		cancel()
		return nil
	})
	assert.ErrorIs(t, err, context.Canceled)
}

// A response that isn't an event stream (e.g. the error page of a proxy) is an error, not an empty stream.
func TestClient_Stream_WrongContentType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<html>Bad gateway</html>")
	}))
	defer server.Close()

	err := (&Client{BaseURL: server.URL}).Stream(context.Background(), StreamOptions{}, func(Event) error {
		t.Error("unexpected event")
		return nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "text/html")
}

func parse(t *testing.T, body string) ([]Event, error) {
	t.Helper()
	var events []Event
	err := readEvents(strings.NewReader(body), func(e Event) error {
		events = append(events, e)
		return nil
	}, nil)
	return events, err
}

// The parser follows the text/event-stream format for the fields it uses.
func TestReadEvents_Format(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		// expected are "type data" of the events
		expected []string
	}{
		{"LF", "event: a\ndata: 1\n\n", []string{"a 1"}},
		{"CRLF", "event: a\r\ndata: 1\r\n\r\nevent: b\r\ndata: 2\r\n\r\n", []string{"a 1", "b 2"}},
		{"CR", "event: a\rdata: 1\r\revent: b\rdata: 2\r\r", []string{"a 1", "b 2"}},
		{"byte order mark", "\uFEFFevent: a\ndata: 1\n\n", []string{"a 1"}},
		{"no space after the colon", "event:a\ndata:1\n\n", []string{"a 1"}},
		{"only the first space is removed", "event: a\ndata:  1\n\n", []string{"a  1"}},
		{"several data lines", "event: a\ndata: 1\ndata: 2\n\n", []string{"a 1\n2"}},
		{"default type", "data: 1\n\n", []string{"message 1"}},
		{"comments and unknown fields", ": ping\n\nevent: a\nid: 7\nretry: 10\nfoo: x\ndata: 1\n\n", []string{"a 1"}},
		{"no data, no event", "event: a\n\nevent: b\ndata: 2\n\n", []string{"b 2"}},
		{"an incomplete event at the end is dropped", "event: a\ndata: 1\n\nevent: b\ndata: 2\n", []string{"a 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, err := parse(t, tc.body)
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			var actual []string
			for _, e := range events {
				actual = append(actual, e.Type+" "+string(e.Data))
			}
			assert.Equal(t, tc.expected, actual)
		})
	}
}

// An event is dispatched as soon as its empty line arrived, also with CR line endings, where the next byte could be
// an LF that belongs to the same line ending.
func TestReadEvents_DispatchesWithoutWaitingForMoreData(t *testing.T) {
	reader, writer := io.Pipe()
	events := make(chan Event)
	go func() {
		_ = readEvents(reader, func(e Event) error {
			events <- e
			return nil
		}, nil)
	}()
	defer func() { _ = writer.Close() }()

	for _, ending := range []string{"\n", "\r\n", "\r"} {
		_, err := writer.Write([]byte("event: values\ndata: {}" + ending + ending))
		require.NoError(t, err)
		select {
		case e := <-events:
			assert.Equal(t, EventValues, e.Type)
		case <-time.After(5 * time.Second):
			t.Fatalf("the event with the line ending %q was not dispatched", ending)
		}
	}
}

// An event larger than maxEventSize is an error, also if it is split into many data lines.
func TestReadEvents_MaxEventSize(t *testing.T) {
	line := "data: " + strings.Repeat("x", 1<<20) + "\n"
	_, err := parse(t, "event: a\n"+strings.Repeat(line, maxEventSize>>20+1)+"\n")
	require.Error(t, err)
	assert.NotErrorIs(t, err, io.ErrUnexpectedEOF)

	_, err = parse(t, "event: a\ndata: "+strings.Repeat("x", maxEventSize)+"\n\n")
	assert.ErrorIs(t, err, bufio.ErrTooLong)
}

// An invalid event of a known type ends the stream with an error.
func TestReadEvents_InvalidData(t *testing.T) {
	_, err := parse(t, "event: values\ndata: {\n\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid values event")
}

func TestClient_Stream_History(t *testing.T) {
	tests := []struct {
		name      string
		opts      StreamOptions
		wantQuery string
	}{
		{"all", StreamOptions{}, ""},
		{"limited", StreamOptions{MaxHistory: 5 * time.Minute}, "history=5m0s"},
		{"none", StreamOptions{NoHistory: true, MaxHistory: time.Minute}, "history=0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotQuery string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotQuery = r.URL.RawQuery
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "event: history\ndata: {\"generation\":\"g\",\"times\":[\"2026-12-11T10:00:00Z\",\"2026-12-11T10:00:00.2Z\"],\"fans\":{\"cpu\":{\"pwm\":[100,null],\"rpm\":[900,950],\"rpmMovingAvg\":[900,940]}},\"sensors\":{\"t\":{\"value\":[42000,null]}},\"curves\":{\"c\":{\"value\":[null,51]}}}\n\n")
			}))
			defer server.Close()

			var events []Event
			err := (&Client{BaseURL: server.URL}).Stream(context.Background(), tt.opts, func(e Event) error {
				events = append(events, e)
				return nil
			})
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			assert.Equal(t, tt.wantQuery, gotQuery)
			require.Len(t, events, 1)
			history := events[0].History
			require.NotNil(t, history)
			assert.Len(t, history.Times, 2)
			pwm, sensor, curve := 100, 42000.0, 51.0
			assert.Equal(t, []*int{&pwm, nil}, history.Fans["cpu"].Pwm, "null is a gap")
			assert.Equal(t, []*float64{&sensor, nil}, history.Sensors["t"].Value)
			assert.Equal(t, []*float64{nil, &curve}, history.Curves["c"].Value)
		})
	}
}

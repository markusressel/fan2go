package apiv1

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
		_, _ = fmt.Fprint(w, "event: snapshot\nid: 1\ndata: {\"generation\":\"g1\",\"seq\":1,\"fans\":{\"cpu\":{\"config\":{\"id\":\"cpu\"},\"maxPwm\":255,\"fanCurveData\":{\"0\":0,\"255\":1800},\"pwm\":100,\"rpm\":900}}}\n\n")
		_, _ = fmt.Fprint(w, "event: values\nid: 2\ndata: {\"generation\":\"g1\",\"seq\":2,\"fans\":{\"cpu\":{\"pwm\":110,\"rpm\":950,\"rpmMovingAvg\":940}},\"sensors\":{\"t\":{\"value\":42000,\"stale\":true}}}\n\n")
		_, _ = fmt.Fprint(w, "event: warnings\ndata: [{\"kind\":\"fan\",\"id\":\"cpu\",\"code\":\"flatRpmCurve\",\"message\":\"m\"}]\n\n")
		_, _ = fmt.Fprint(w, "event: future\ndata: {\"x\":1}\n\n")
	}))
	defer server.Close()

	var events []Event
	err := (&Client{BaseURL: server.URL + "/"}).Stream(context.Background(), StreamOptions{Interval: 500 * time.Millisecond}, func(e Event) error {
		events = append(events, e)
		return nil
	})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, "interval=500ms", gotQuery)

	require.Len(t, events, 4)
	require.NotNil(t, events[0].Snapshot)
	fan := events[0].Snapshot.Fans["cpu"]
	assert.Equal(t, 255, fan.MaxPwm)
	assert.Equal(t, 100, fan.Pwm)
	assert.Equal(t, 1800.0, fan.FanCurveData[255])
	assert.JSONEq(t, `{"id":"cpu"}`, string(fan.Config))

	require.NotNil(t, events[1].Values)
	assert.Equal(t, uint64(2), events[1].Values.Seq)
	assert.Equal(t, 950, events[1].Values.Fans["cpu"].Rpm)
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

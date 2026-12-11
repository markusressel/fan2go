package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/markusressel/fan2go/internal/live"
	"github.com/markusressel/fan2go/internal/registry"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const streamTestTickRate = 10 * time.Millisecond

// startHub runs a hub for reg (on its own ticker) until the returned cancel function is called.
func startHub(t *testing.T, reg *registry.Registry) (*live.Hub, context.Context, context.CancelFunc) {
	t.Helper()
	hub := live.NewHub(reg, live.Options{Generation: "gen-1", TickRate: streamTestTickRate, SensorStaleTimeout: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return hub, ctx, cancel
}

// sseReader reads the events of a text/event-stream body.
type sseReader struct {
	scanner *bufio.Scanner
}

type sseEvent struct {
	eventType, id, data string
	comment             bool
}

func newSseReader(body io.Reader) *sseReader {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64<<10), 16<<20)
	return &sseReader{scanner: scanner}
}

// next returns the next event or comment, or an error at the end of the stream.
func (r *sseReader) next() (sseEvent, error) {
	var e sseEvent
	for r.scanner.Scan() {
		line := r.scanner.Text()
		if line == "" {
			return e, nil
		}
		if strings.HasPrefix(line, ":") {
			e.comment = true
			continue
		}
		field, value, _ := strings.Cut(line, ": ")
		switch field {
		case "event":
			e.eventType = value
		case "id":
			e.id = value
		case "data":
			e.data += value
		}
	}
	if err := r.scanner.Err(); err != nil {
		return e, err
	}
	return e, io.EOF
}

func openStream(t *testing.T, ctx context.Context, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// The stream starts with the snapshot, followed by values events, on the path with and without trailing slash.
func TestStream_SnapshotFirstThenValues(t *testing.T) {
	reg := createTestRegistry(t)
	hub, _, _ := startHub(t, reg)
	server := httptest.NewServer(CreateRestService(reg, hub))
	defer server.Close()

	for _, path := range []string{"/stream/", "/stream", "/stream/?interval=20ms"} {
		t.Run(path, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			resp := openStream(t, ctx, server.URL+path)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
			assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"))
			assert.Empty(t, resp.Header.Get("Content-Encoding"))

			reader := newSseReader(resp.Body)
			first, err := reader.next()
			require.NoError(t, err)
			assert.Equal(t, apiv1.EventSnapshot, first.eventType)
			var snapshot apiv1.Snapshot
			require.NoError(t, json.Unmarshal([]byte(first.data), &snapshot))
			assert.Equal(t, "gen-1", snapshot.Generation)
			assert.Len(t, snapshot.Fans, 3)
			assert.Len(t, snapshot.Sensors, 4)
			assert.Len(t, snapshot.Curves, 4)
			assert.Len(t, snapshot.Controllers, 3)
			assert.Len(t, snapshot.Warnings, 1)

			lastSeq := snapshot.Seq
			for i := 0; i < 3; i++ {
				e, err := reader.next()
				require.NoError(t, err)
				if e.eventType != apiv1.EventValues {
					continue
				}
				var values apiv1.Values
				require.NoError(t, json.Unmarshal([]byte(e.data), &values))
				assert.Greater(t, values.Seq, lastSeq)
				lastSeq = values.Seq
				assert.Len(t, values.Fans, 3)
			}
		})
	}
}

// An invalid interval or history is rejected with the usual error body.
func TestStream_InvalidParams(t *testing.T) {
	reg := createTestRegistry(t)
	hub, _, _ := startHub(t, reg)
	rest := CreateRestService(reg, hub)

	for _, param := range []string{apiv1.IntervalParam, apiv1.HistoryParam} {
		for _, value := range []string{"abc", "-1s", "5"} {
			t.Run(param+"="+value, func(t *testing.T) {
				code, body := get(t, rest, "/stream/?"+param+"="+value)
				assert.Equal(t, http.StatusBadRequest, code)
				problem := decodeProblem(t, http.StatusBadRequest, body)
				assert.Contains(t, problem.Detail, param+" '"+value+"'")
			})
		}
	}
}

// A client that connects while the hub has recorded cycles gets the history event between the snapshot and the
// first values event, unless it asks for none.
func TestStream_HistoryBetweenSnapshotAndValues(t *testing.T) {
	reg := createTestRegistry(t)
	hub, _, _ := startHub(t, reg)
	server := httptest.NewServer(CreateRestService(reg, hub))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// the first client: the hub records while it is connected
	first := readSnapshot(t, openStream(t, ctx, server.URL+"/stream/"))
	for received := 0; received < 3; {
		e, err := first.next()
		require.NoError(t, err)
		if e.eventType == apiv1.EventValues {
			received++
		}
	}

	readTypes := func(path string) []sseEvent {
		reader := newSseReader(openStream(t, ctx, server.URL+path).Body)
		var events []sseEvent
		for {
			e, err := reader.next()
			require.NoError(t, err)
			events = append(events, e)
			if e.eventType == apiv1.EventValues {
				return events
			}
		}
	}

	events := readTypes("/stream/")
	require.Len(t, events, 3)
	assert.Equal(t, apiv1.EventSnapshot, events[0].eventType)
	assert.Equal(t, apiv1.EventHistory, events[1].eventType)
	assert.Empty(t, events[1].id)
	assert.Equal(t, apiv1.EventValues, events[2].eventType)
	var snapshot apiv1.Snapshot
	require.NoError(t, json.Unmarshal([]byte(events[0].data), &snapshot))
	var history apiv1.History
	require.NoError(t, json.Unmarshal([]byte(events[1].data), &history))
	assert.Equal(t, "gen-1", history.Generation)
	require.GreaterOrEqual(t, len(history.Times), 3)
	assert.False(t, history.Times[len(history.Times)-1].After(snapshot.Time))
	assert.Len(t, history.Fans, 3)
	assert.Len(t, history.Fans["hwmon_fan"].Pwm, len(history.Times))

	events = readTypes("/stream/?history=0")
	require.Len(t, events, 2)
	assert.Equal(t, apiv1.EventSnapshot, events[0].eventType)
	assert.Equal(t, apiv1.EventValues, events[1].eventType)

	// with a limit: only the cycles after snapshot time - limit
	events = readTypes("/stream/?history=" + (2 * streamTestTickRate).String())
	require.Len(t, events, 3)
	require.NoError(t, json.Unmarshal([]byte(events[0].data), &snapshot))
	var limited apiv1.History
	require.NoError(t, json.Unmarshal([]byte(events[1].data), &limited))
	require.NotEmpty(t, limited.Times)
	assert.True(t, limited.Times[0].After(snapshot.Time.Add(-2*streamTestTickRate)))
}

// Without a hub, there is no stream (clients fall back to polling).
func TestStream_NotRegisteredWithoutHub(t *testing.T) {
	code, _ := get(t, CreateRestService(createTestRegistry(t), nil), "/stream/")
	assert.Equal(t, http.StatusNotFound, code)
}

// After the hub stopped, new streams are refused.
func TestStream_HubStopped(t *testing.T) {
	reg := createTestRegistry(t)
	hub, _, cancel := startHub(t, reg)
	cancel()
	<-hub.Done()
	code, body := get(t, CreateRestService(reg, hub), "/stream/")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Contains(t, decodeProblem(t, http.StatusServiceUnavailable, body).Detail, "try again")
}

// Above api.maxStreamClients, new streams are refused with 503 and a problem detail.
func TestStream_TooManyClients(t *testing.T) {
	reg := createTestRegistry(t)
	hub := live.NewHub(reg, live.Options{Generation: "gen-1", TickRate: streamTestTickRate, MaxClients: 1})
	subscription, _, err := hub.Subscribe(live.SubscribeOptions{})
	require.NoError(t, err)
	defer subscription.Close()

	code, body := get(t, CreateRestService(reg, hub), "/stream/")

	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "Too many clients of the event stream (api.maxStreamClients: 1), try again later",
		decodeProblem(t, http.StatusServiceUnavailable, body).Detail)
}

// The stream sends a keep-alive comment while idle.
func TestStream_Ping(t *testing.T) {
	previous := streamPingInterval
	streamPingInterval = 20 * time.Millisecond
	t.Cleanup(func() { streamPingInterval = previous })

	reg := createTestRegistry(t)
	hub, _, _ := startHub(t, reg)
	server := httptest.NewServer(CreateRestService(reg, hub))
	defer server.Close()

	// an interval much longer than the ping interval
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp := openStream(t, ctx, server.URL+"/stream/?interval=1h")
	reader := newSseReader(resp.Body)
	first, err := reader.next()
	require.NoError(t, err)
	require.Equal(t, apiv1.EventSnapshot, first.eventType)
	e, err := reader.next()
	require.NoError(t, err)
	assert.True(t, e.comment)
	assert.Empty(t, e.eventType)
}

// serveCounted serves rest and closes the returned channel when the handler of the first request has returned.
func serveCounted(t *testing.T, rest http.Handler) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	returned := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer once.Do(func() { close(returned) })
		rest.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, returned
}

func waitReturned(t *testing.T, returned <-chan struct{}) {
	t.Helper()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler didn't return")
	}
}

// readSnapshot reads the first event of a stream, which must be the snapshot.
func readSnapshot(t *testing.T, resp *http.Response) *sseReader {
	t.Helper()
	reader := newSseReader(resp.Body)
	first, err := reader.next()
	require.NoError(t, err)
	require.Equal(t, apiv1.EventSnapshot, first.eventType)
	return reader
}

// The handler returns when the client disconnects, and when the hub stops (config reload or shutdown).
func TestStream_HandlerReturns(t *testing.T) {
	reg := createTestRegistry(t)

	t.Run("client disconnects", func(t *testing.T) {
		hub, _, _ := startHub(t, reg)
		server, returned := serveCounted(t, CreateRestService(reg, hub))
		before := live.CurrentStats()
		ctx, cancel := context.WithCancel(context.Background())
		readSnapshot(t, openStream(t, ctx, server.URL+"/stream/"))
		cancel()
		waitReturned(t, returned)
		after := live.CurrentStats()
		assert.Equal(t, before.Disconnects[0]+1, after.Disconnects[0], "counted as reason client")
		assert.Equal(t, before.Clients, after.Clients)
	})

	t.Run("hub stops", func(t *testing.T) {
		hub, _, cancelHub := startHub(t, reg)
		server, returned := serveCounted(t, CreateRestService(reg, hub))
		before := live.CurrentStats()
		readSnapshot(t, openStream(t, context.Background(), server.URL+"/stream/"))
		cancelHub()
		waitReturned(t, returned)
		after := live.CurrentStats()
		assert.Equal(t, before.Disconnects[2]+1, after.Disconnects[2], "counted as reason closed")
		assert.Equal(t, before.Clients, after.Clients)
	})
}

// stalledWriter is a ResponseWriter of a client that stopped reading: after the first write, writes block until the
// write deadline.
type stalledWriter struct {
	header http.Header
	// release unblocks the writes without a deadline at the end of the test
	release  chan struct{}
	mu       sync.Mutex
	writes   int
	deadline time.Time
}

func (w *stalledWriter) Header() http.Header { return w.header }
func (w *stalledWriter) WriteHeader(int)     {}
func (w *stalledWriter) Flush()              {}

func (w *stalledWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = deadline
	return nil
}

func (w *stalledWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	first, deadline := w.writes == 1, w.deadline
	w.mu.Unlock()
	if first {
		return len(p), nil
	}
	var expired <-chan time.Time
	if !deadline.IsZero() {
		expired = time.After(time.Until(deadline))
	}
	select {
	case <-expired:
		return 0, os.ErrDeadlineExceeded
	case <-w.release:
		return 0, net.ErrClosed
	}
}

// Regression: a client that stopped reading blocked its handler in Write forever, even after the hub stopped and
// the server's graceful shutdown timed out, which kept the registry of the old config alive.
func TestStream_StalledClientTimesOut(t *testing.T) {
	previous := streamWriteTimeout
	streamWriteTimeout = 20 * time.Millisecond
	t.Cleanup(func() { streamWriteTimeout = previous })

	reg := createTestRegistry(t)
	hub, _, _ := startHub(t, reg)
	rest := CreateRestService(reg, hub)
	writer := &stalledWriter{header: http.Header{}, release: make(chan struct{})}
	t.Cleanup(func() { close(writer.release) })
	before := live.CurrentStats()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		rest.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/stream/", nil))
	}()
	waitReturned(t, returned)
	assert.Equal(t, before.Disconnects[1]+1, live.CurrentStats().Disconnects[1], "counted as reason writeTimeout")
	writer.mu.Lock()
	defer writer.mu.Unlock()
	assert.Equal(t, 2, writer.writes, "the snapshot, then the blocked values event")
}

// slowWriter is a ResponseWriter of a slow client: a write takes delayPerKiB per KiB, and fails if it ends after the
// write deadline.
type slowWriter struct {
	header      http.Header
	delayPerKiB time.Duration
	mu          sync.Mutex
	deadline    time.Time
	written     []byte
}

func (w *slowWriter) Header() http.Header { return w.header }
func (w *slowWriter) WriteHeader(int)     {}
func (w *slowWriter) Flush()              {}

func (w *slowWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = deadline
	return nil
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(time.Duration(len(p)) * w.delayPerKiB / 1024)
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.deadline.IsZero() && time.Now().After(w.deadline) {
		return 0, os.ErrDeadlineExceeded
	}
	w.written = append(w.written, p...)
	return len(p), nil
}

// Regression: one write deadline covered the snapshot and the history, so a slow client never got them. The
// deadline is now extended per chunk: a client that keeps reading gets the initial events, however long they take.
func TestStream_SlowClientGetsTheInitialEvents(t *testing.T) {
	previousTimeout, previousChunkSize := streamWriteTimeout, streamWriteChunkSize
	streamWriteTimeout = 100 * time.Millisecond
	streamWriteChunkSize = 1024
	t.Cleanup(func() { streamWriteTimeout, streamWriteChunkSize = previousTimeout, previousChunkSize })

	reg := createTestRegistry(t)
	hub, _, cancel := startHub(t, reg)
	rest := CreateRestService(reg, hub)
	// a chunk takes 50ms, the snapshot (about 4 KiB) more than the write timeout
	writer := &slowWriter{header: http.Header{}, delayPerKiB: 50 * time.Millisecond}
	ctx, cancelRequest := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		rest.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/stream/", nil).WithContext(ctx))
	}()

	require.Eventually(t, func() bool {
		writer.mu.Lock()
		defer writer.mu.Unlock()
		return strings.Contains(string(writer.written), "event: values")
	}, 10*time.Second, 10*time.Millisecond, "the snapshot and a values event arrive")
	cancelRequest()
	cancel()
	waitReturned(t, returned)

	writer.mu.Lock()
	defer writer.mu.Unlock()
	snapshot, err := newSseReader(strings.NewReader(string(writer.written))).next()
	require.NoError(t, err)
	assert.Equal(t, apiv1.EventSnapshot, snapshot.eventType)
	assert.Greater(t, len(snapshot.data), 3*streamWriteChunkSize, "the snapshot takes longer than one write deadline")
}

// startEchoServer serves rest like the daemon (graceful shutdown with a timeout of 5s) until ctx is done, and returns
// its base URL and a channel that is closed when the server has stopped.
func startEchoServer(t *testing.T, ctx context.Context, rest *echo.Echo) (string, <-chan struct{}) {
	t.Helper()
	addresses := make(chan net.Addr, 1)
	stopped := make(chan struct{})
	startConfig := echo.StartConfig{
		Address:          "127.0.0.1:0",
		HideBanner:       true,
		HidePort:         true,
		GracefulTimeout:  5 * time.Second,
		ListenerAddrFunc: func(addr net.Addr) { addresses <- addr },
	}
	go func() {
		defer close(stopped)
		_ = startConfig.Start(ctx, rest)
	}()
	select {
	case addr := <-addresses:
		return "http://" + addr.String(), stopped
	case <-time.After(5 * time.Second):
		t.Fatal("the server didn't start")
		return "", nil
	}
}

// On a config reload or shutdown, the server and the hub of the cycle stop with the same context: the server
// shuts down right away, without waiting for the streams up to its graceful timeout.
func TestStream_ServerShutdownDoesNotWaitForStreams(t *testing.T) {
	reg := createTestRegistry(t)
	hub, cycleCtx, cancelCycle := startHub(t, reg)
	baseUrl, stopped := startEchoServer(t, cycleCtx, CreateRestService(reg, hub))

	resp := openStream(t, context.Background(), baseUrl+"/stream/")
	reader := newSseReader(resp.Body)
	first, err := reader.next()
	require.NoError(t, err)
	require.Equal(t, apiv1.EventSnapshot, first.eventType)

	start := time.Now()
	cancelCycle()
	select {
	case <-stopped:
	case <-time.After(4 * time.Second):
		t.Fatal("the server waited for the stream")
	}
	assert.Less(t, time.Since(start), time.Second)

	// the client sees the end of the stream
	for {
		if _, err := reader.next(); err != nil {
			break
		}
	}
}

// End to end: the client of pkg/api/v1 against the REST server of the daemon.
func TestStream_EndToEndWithClient(t *testing.T) {
	reg := createTestRegistry(t)
	hub, cycleCtx, cancelCycle := startHub(t, reg)
	baseUrl, _ := startEchoServer(t, cycleCtx, CreateRestService(reg, hub))
	client := &apiv1.Client{BaseURL: baseUrl}

	t.Run("events until the client stops", func(t *testing.T) {
		var types []string
		var snapshot *apiv1.Snapshot
		var values []*apiv1.Values
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopErr := errors.New("enough")
		err := client.Stream(ctx, apiv1.StreamOptions{Interval: 2 * streamTestTickRate}, func(e apiv1.Event) error {
			types = append(types, e.Type)
			switch e.Type {
			case apiv1.EventSnapshot:
				snapshot = e.Snapshot
			case apiv1.EventValues:
				values = append(values, e.Values)
				if len(values) == 3 {
					return stopErr
				}
			}
			return nil
		})
		require.ErrorIs(t, err, stopErr)
		require.Equal(t, apiv1.EventSnapshot, types[0])
		require.NotNil(t, snapshot)
		assert.Equal(t, "gen-1", snapshot.Generation)
		assert.Equal(t, floatPtr(1234.5), snapshot.Fans["hwmon_fan"].RpmMovingAvg)
		assert.Equal(t, "running", snapshot.Controllers["hwmon_fan"].State)
		for i, v := range values {
			assert.Equal(t, "gen-1", v.Generation)
			assert.Equal(t, intPtr(128), v.Fans["hwmon_fan"].Pwm)
			if i > 0 {
				assert.GreaterOrEqual(t, v.Seq-values[i-1].Seq, uint64(2), "interval of 2 cycles")
			}
		}
	})

	t.Run("a later client gets the history", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopErr := errors.New("enough")
		var types []string
		var history *apiv1.History
		err := client.Stream(ctx, apiv1.StreamOptions{MaxHistory: time.Hour}, func(e apiv1.Event) error {
			types = append(types, e.Type)
			if e.Type == apiv1.EventHistory {
				history = e.History
			}
			if e.Type == apiv1.EventValues {
				return stopErr
			}
			return nil
		})
		require.ErrorIs(t, err, stopErr)
		require.GreaterOrEqual(t, len(types), 3)
		assert.Equal(t, []string{apiv1.EventSnapshot, apiv1.EventHistory}, types[:2])
		require.NotNil(t, history)
		assert.Equal(t, "gen-1", history.Generation)
		assert.NotEmpty(t, history.Times)
		require.Contains(t, history.Fans, "hwmon_fan")
		require.NotNil(t, history.Fans["hwmon_fan"].Pwm[0])
		assert.Equal(t, 128, *history.Fans["hwmon_fan"].Pwm[0])
		assert.Len(t, history.Fans["hwmon_fan"].RpmMovingAvg, len(history.Times))
		assert.Len(t, history.Sensors, 4)
		assert.Len(t, history.Curves, 4)
	})

	t.Run("the daemon ends the stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := client.Stream(ctx, apiv1.StreamOptions{}, func(e apiv1.Event) error {
			if e.Type == apiv1.EventSnapshot {
				// e.g. a config reload
				cancelCycle()
			}
			return nil
		})
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.NoError(t, ctx.Err())
	})
}

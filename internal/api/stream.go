package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/markusressel/fan2go/internal/live"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// streamPingInterval is the time between two keep-alive comments on an idle stream, so that proxies and clients
// don't take it for dead (e.g. while a client's interval is long). A variable for tests.
var streamPingInterval = apiv1.PingInterval

// streamWriteTimeout is the time a write of a chunk (streamWriteChunkSize) to the client of a stream may take. A
// client that stops reading (but keeps the connection open) would otherwise block its handler in Write forever:
// neither the end of the hub nor the server's graceful shutdown (which doesn't close connections when it times out)
// would end it, and the handler would keep the registry of its config alive. A variable for tests.
var streamWriteTimeout = 10 * time.Second

// streamWriteChunkSize is the size of the chunks the events are written in, each with its own write deadline. With
// one deadline for all initial events, a client would need about 800 KB/s to receive a history of 8 MiB within
// streamWriteTimeout; per chunk of 64 KiB, about 6.5 KB/s are enough. A variable for tests.
var streamWriteChunkSize = 64 << 10

var streamPing = []byte(": ping\n\n")

func registerStreamEndpoint(rest *echo.Echo, hub *live.Hub) {
	rest.GET(apiv1.StreamPath, func(c *echo.Context) error {
		return stream(c, hub)
	})
}

// stream serves the event stream of the push API (text/event-stream): the snapshot first, then the values, fan and
// warnings events of the hub, until the client disconnects or the hub stops (config reload, shutdown).
func stream(c *echo.Context, hub *live.Hub) error {
	var opts live.SubscribeOptions
	interval, _, ok := durationParam(c, apiv1.IntervalParam)
	if !ok {
		return badDurationParam(c, apiv1.IntervalParam, "500ms")
	}
	opts.Interval = interval
	maxHistory, present, ok := durationParam(c, apiv1.HistoryParam)
	if !ok {
		return badDurationParam(c, apiv1.HistoryParam, "5m")
	}
	// absent: all recorded cycles, 0: none
	opts.MaxHistory = maxHistory
	opts.NoHistory = present && maxHistory == 0

	subscription, initial, err := hub.Subscribe(opts)
	if errors.Is(err, live.ErrClosed) {
		return newProblem(http.StatusServiceUnavailable, "The daemon is reloading its config or shutting down, try again")
	}
	if errors.Is(err, live.ErrTooManyClients) {
		return newProblem(http.StatusServiceUnavailable, fmt.Sprintf(
			"Too many clients of the event stream (api.maxStreamClients: %d), try again later", hub.MaxClients()))
	}
	if errors.Is(err, live.ErrEncoding) {
		// logged by the hub
		return newProblem(http.StatusInternalServerError, "The daemon can't encode the data of the stream, see its log")
	}
	if err != nil {
		return err
	}
	defer subscription.Close()

	response := c.Response()
	header := response.Header()
	header.Set(echo.HeaderContentType, "text/event-stream")
	header.Set(echo.HeaderCacheControl, "no-cache")
	// tells reverse proxies like nginx not to buffer the stream
	header.Set("X-Accel-Buffering", "no")
	response.WriteHeader(http.StatusOK)

	controller := http.NewResponseController(response)
	extendDeadline := func() error {
		// not supported by every ResponseWriter (e.g. httptest.ResponseRecorder), which can't block either
		if err := controller.SetWriteDeadline(time.Now().Add(streamWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil
	}
	write := func(events ...[]byte) error {
		for _, event := range events {
			for chunk := range slices.Chunk(event, streamWriteChunkSize) {
				if err := extendDeadline(); err != nil {
					return err
				}
				if _, err := response.Write(chunk); err != nil {
					return err
				}
			}
		}
		if err := extendDeadline(); err != nil {
			return err
		}
		return controller.Flush()
	}
	// the snapshot and the history
	if err := write(initial...); err != nil {
		live.RecordDisconnect(writeErrorReason(err))
		return nil
	}

	ping := time.NewTicker(streamPingInterval)
	defer ping.Stop()
	ctx := c.Request().Context()
	for {
		select {
		case <-ctx.Done():
			live.RecordDisconnect(live.DisconnectClient)
			return nil
		case <-subscription.Done():
			live.RecordDisconnect(live.DisconnectClosed)
			return nil
		case <-ping.C:
			if err := write(streamPing); err != nil {
				live.RecordDisconnect(writeErrorReason(err))
				return nil
			}
		case <-subscription.Ready():
			if err := write(subscription.Pending()...); err != nil {
				live.RecordDisconnect(writeErrorReason(err))
				return nil
			}
		}
	}
}

// durationParam returns the query parameter name as a Go duration, and whether it is present. ok is false if it is
// invalid or negative.
func durationParam(c *echo.Context, name string) (value time.Duration, present bool, ok bool) {
	raw := c.QueryParam(name)
	if raw == "" {
		return 0, false, true
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed < 0 {
		return 0, true, false
	}
	return parsed, true, true
}

func badDurationParam(c *echo.Context, name string, example string) error {
	return newProblem(http.StatusBadRequest,
		"Invalid "+name+" '"+c.QueryParam(name)+"': expected a non-negative duration, e.g. "+example)
}

// writeErrorReason returns why a write to the client of a stream failed: it stopped reading (the write deadline
// passed), or the connection is gone.
func writeErrorReason(err error) live.DisconnectReason {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return live.DisconnectWriteTimeout
	}
	return live.DisconnectClient
}

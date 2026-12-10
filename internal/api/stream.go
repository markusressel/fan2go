package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/markusressel/fan2go/internal/live"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// streamPingInterval is the time between two keep-alive comments on an idle stream, so that proxies and clients
// don't take it for dead (e.g. while a client's interval is long). A variable for tests.
var streamPingInterval = 15 * time.Second

var streamPing = []byte(": ping\n\n")

func registerStreamEndpoint(rest *echo.Echo, hub *live.Hub) {
	rest.GET(apiv1.StreamPath, func(c *echo.Context) error {
		return stream(c, hub)
	})
}

// stream serves the event stream of the push API (text/event-stream): the snapshot first, then the values, fan and
// warnings events of the hub, until the client disconnects or the hub stops (config reload, shutdown).
func stream(c *echo.Context, hub *live.Hub) error {
	var interval time.Duration
	if raw := c.QueryParam(apiv1.IntervalParam); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed < 0 {
			return c.JSONPretty(http.StatusBadRequest, &Result{
				Name:    "Bad request",
				Message: "Invalid " + apiv1.IntervalParam + " '" + raw + "': expected a non-negative duration, e.g. 500ms",
			}, indentationChar)
		}
		interval = parsed
	}

	subscription, snapshot, err := hub.Subscribe(interval)
	if errors.Is(err, live.ErrClosed) {
		return c.JSONPretty(http.StatusServiceUnavailable, &Result{
			Name:    "Unavailable",
			Message: "The daemon is reloading its config or shutting down, try again",
		}, indentationChar)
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
	write := func(events ...[]byte) error {
		for _, event := range events {
			if _, err := response.Write(event); err != nil {
				return err
			}
		}
		return controller.Flush()
	}
	if err := write(snapshot); err != nil {
		// the client is gone
		return nil
	}

	ping := time.NewTicker(streamPingInterval)
	defer ping.Stop()
	ctx := c.Request().Context()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-subscription.Done():
			return nil
		case <-ping.C:
			if err := write(streamPing); err != nil {
				return nil
			}
		case <-subscription.Ready():
			if err := write(subscription.Pending()...); err != nil {
				return nil
			}
		}
	}
}

package internal

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime/debug"
	"sync"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/markusressel/fan2go/internal/api"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/live"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/statistics"
	"github.com/markusressel/fan2go/internal/ui"
)

const webserverShutdownTimeout = 5 * time.Second

// webserverReadHeaderTimeout and webserverIdleTimeout close connections that don't send a request header in time
// or stay idle between requests, so they don't hold a goroutine forever. Neither limits the event stream, which
// is one long response.
const (
	webserverReadHeaderTimeout = 10 * time.Second
	webserverIdleTimeout       = 2 * time.Minute
)

// setServerTimeouts sets the timeouts of all webservers of the daemon. It sets no ReadTimeout or WriteTimeout:
// the event stream and pprof profiles are long responses.
func setServerTimeouts(s *http.Server) {
	s.ReadTimeout = 0
	s.ReadHeaderTimeout = webserverReadHeaderTimeout
	s.IdleTimeout = webserverIdleTimeout
}

// runProfilingWebserver serves the pprof endpoints on address until ctx is done, then shuts the server down.
// An error while starting the server is logged and doesn't stop the daemon, so it always returns nil.
func runProfilingWebserver(ctx context.Context, address string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	ui.Info("Starting profiling webserver...")
	listener, err := net.Listen("tcp", address)
	if err != nil {
		ui.Error("Error running profiling webserver: %v", err)
		<-ctx.Done()
		return nil
	}
	ui.Info("Profiling webserver listening on %s", listener.Addr().String())

	server := &http.Server{Handler: mux}
	setServerTimeouts(server)
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	select {
	case err = <-serveErr:
		ui.Error("Error running profiling webserver: %v", err)
		<-ctx.Done()
		return nil
	case <-ctx.Done():
	}

	ui.Info("Stopping profiling webserver...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), webserverShutdownTimeout)
	defer cancel()
	err = server.Shutdown(shutdownCtx)
	if err != nil {
		ui.Warning("Error stopping profiling webserver: %v", err)
		_ = server.Close()
	}
	// Serve returns http.ErrServerClosed after Shutdown or Close
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		ui.Warning("Profiling webserver stopped with an error: %v", err)
	}
	ui.Debug("Profiling webserver stopped.")
	return nil
}

// startWebservers starts the REST API and the statistics server (if enabled) for the given registry, until ctx is
// done. evaluator (may be nil) drives the push API of the REST API, generation identifies the orchestrator cycle in
// it (see live.Generation).
func startWebservers(ctx context.Context, reg *registry.Registry, evaluator *curves.CurveEvaluator, generation string, wg *sync.WaitGroup) {
	if !configuration.CurrentConfig.Api.Enabled && !configuration.CurrentConfig.Statistics.Enabled {
		return
	}
	ui.Info("Starting Webservers...")

	if configuration.CurrentConfig.Api.Enabled {
		startRestServer(ctx, reg, evaluator, generation, wg)
	}

	if configuration.CurrentConfig.Statistics.Enabled {
		startStatisticsServer(ctx, wg)
	}
}

func startRestServer(ctx context.Context, reg *registry.Registry, evaluator *curves.CurveEvaluator, generation string, wg *sync.WaitGroup) {
	ui.Info("Starting REST api server...")

	// the hub of the push API stops with the cycle, which ends the streams: the server's graceful shutdown
	// doesn't wait for them
	hub, unsubscribe := newLiveHub(reg, evaluator, generation)
	wg.Add(1)
	go func() {
		defer wg.Done()
		// a failed reload keeps the evaluator of the previous cycle: its subscribers must not pile up
		defer unsubscribe()
		defer func() {
			if r := recover(); r != nil {
				// the push API is optional: a panic must not stop the daemon
				ui.Error("Panic in the push API, its streams have stopped: %v\n%s", r, debug.Stack())
			}
		}()
		hub.Run(ctx)
	}()

	restServer := api.CreateRestService(reg, hub)
	apiConfig := configuration.CurrentConfig.Api
	restAddress := webserverAddress(apiConfig.Host, apiConfig.Port)

	runWebserver(ctx, wg, "REST api server", restServer, restAddress, func(err error) {
		ui.ErrorAndNotify("REST Error", "Cannot start REST Api endpoint (%s)", err.Error())
	})
}

func startStatisticsServer(ctx context.Context, wg *sync.WaitGroup) {
	ui.Info("Starting statistics server...")

	echoPrometheus := statistics.CreateStatisticsService()
	statisticsConfig := configuration.CurrentConfig.Statistics
	prometheusAddress := webserverAddress(statisticsConfig.Host, statisticsConfig.Port)

	runWebserver(ctx, wg, "Statistics server", echoPrometheus, prometheusAddress, func(err error) {
		ui.ErrorAndNotify("Statistics Error", "Cannot start prometheus metrics endpoint (%s)", err.Error())
	})
}

// runWebserver serves the given echo instance on address in the background until ctx is done,
// then shuts it down gracefully. wg is released once the server has stopped.
func runWebserver(ctx context.Context, wg *sync.WaitGroup, name string, server *echo.Echo, address string, onStartError func(err error)) {
	startConfig := echo.StartConfig{
		Address:    address,
		HideBanner: true,
		HidePort:   true,
		ListenerAddrFunc: func(addr net.Addr) {
			ui.Info("%s listening on %s", name, addr.String())
		},
		BeforeServeFunc: func(s *http.Server) error {
			// echo v5 sets a 30s ReadTimeout by default, echo v4 did not set any timeout
			setServerTimeouts(s)
			return nil
		},
		GracefulTimeout: webserverShutdownTimeout,
		OnShutdownError: func(err error) {
			ui.Warning("Error stopping %s: %v", name, err)
		},
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		// Start blocks until ctx is done and the graceful shutdown has finished.
		// It returns nil after a regular shutdown and an error only if the server could not be started or failed.
		err := startConfig.Start(ctx, server)
		// a failing Listen is expected if ctx was cancelled before the server could start
		if err != nil && ctx.Err() == nil {
			onStartError(err)
		}
		ui.Debug("%s stopped", name)
	}()
}

// newLiveHub returns the hub of the push API for the given registry, and a function that ends its subscription to
// evaluator (call it once the hub has stopped). It ticks on the cycles of evaluator, or on its own ticker if
// evaluator is nil.
func newLiveHub(reg *registry.Registry, evaluator *curves.CurveEvaluator, generation string) (*live.Hub, func()) {
	options := live.Options{
		Generation:         generation,
		TickRate:           configuration.CurrentConfig.FanController.AdjustmentTickRate,
		SensorStaleTimeout: configuration.CurrentConfig.GetSensorStaleTimeout(),
		MaxClients:         configuration.CurrentConfig.Api.MaxStreamClients,
	}
	unsubscribe := func() {}
	if evaluator != nil {
		cycles := evaluator.Subscribe()
		options.Cycles = cycles
		unsubscribe = func() { evaluator.Unsubscribe(cycles) }
	}
	return live.NewHub(reg, options), unsubscribe
}

func webserverAddress(host string, port int) string {
	return fmt.Sprintf("%s:%d", host, port)
}

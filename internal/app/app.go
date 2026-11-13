// Package app assembles the service from its parts and runs it.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stivenlaiton20/settle/internal/config"
	"github.com/stivenlaiton20/settle/internal/httpapi"
	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/outbox"
	"github.com/stivenlaiton20/settle/internal/postgres"
	"github.com/stivenlaiton20/settle/internal/telemetry"
)

// Serve runs the API, the admin endpoints and the outbox relay until ctx is
// cancelled, then shuts down in the order that loses no requests:
//
//  1. Report not ready and keep serving. The load balancer needs a moment to
//     notice and stop sending traffic; closing the listener first would turn
//     the requests already on their way into connection errors.
//  2. Stop accepting connections and let in-flight requests finish.
//  3. Stop the relay and the admin endpoints, which have to outlive the API
//     so the last requests are still observable.
func Serve(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, log *slog.Logger) error {
	store := postgres.NewStore(pool)
	metrics := telemetry.NewMetrics()
	readiness := httpapi.NewReadiness(store.Ping)

	metrics.TrackPending(func() float64 {
		readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		pending, err := store.Pending(readCtx)
		if err != nil {
			return -1
		}
		return float64(pending)
	})

	api := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpapi.NewRouter(httpapi.Config{
			Ledger:  ledger.NewService(store),
			Log:     log,
			Metrics: metrics,
			APIKeys: cfg.APIKeys,
			Timeout: cfg.RequestTimeout,
			Docs:    cfg.Docs,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// Longer than the request timeout, so a slow handler is cut off by
		// its own deadline with a proper error body rather than by the
		// connection closing under it.
		WriteTimeout: cfg.RequestTimeout + 5*time.Second,
		IdleTimeout:  90 * time.Second,
	}
	admin := &http.Server{
		Addr:              cfg.AdminAddr,
		Handler:           httpapi.NewAdminHandler(metrics.Handler(), readiness),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// Binding here, before anything is started, turns "address already in
	// use" into a startup error instead of a log line from a goroutine.
	apiListener, err := net.Listen("tcp", api.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", api.Addr, err)
	}
	adminListener, err := net.Listen("tcp", admin.Addr)
	if err != nil {
		apiListener.Close()
		return fmt.Errorf("listening on %s: %w", admin.Addr, err)
	}

	serverErrors := make(chan error, 2)
	go func() { serverErrors <- api.Serve(apiListener) }()
	go func() { serverErrors <- admin.Serve(adminListener) }()

	relayCtx, stopRelay := context.WithCancel(context.Background())
	defer stopRelay()
	var relay sync.WaitGroup
	if cfg.EventSinkURL != "" {
		sink := outbox.NewHTTPSink(cfg.EventSinkURL, cfg.EventSinkToken)
		r := &outbox.Relay{Source: store, Publish: sink.Publish, Log: log, Observe: metrics.ObserveDrain}
		relay.Go(func() { r.Run(relayCtx) })
		log.Info("relaying events", "sink", cfg.EventSinkURL)
	} else {
		log.Warn("no event sink configured: events will accumulate in the outbox")
	}

	log.Info("serving", "api", apiListener.Addr().String(), "admin", adminListener.Addr().String())

	select {
	case err := <-serverErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server stopped unexpectedly: %w", err)
		}
	case <-ctx.Done():
	}

	log.Info("shutting down", "drain_delay", cfg.DrainDelay, "grace", cfg.ShutdownGrace)
	readiness.Drain()
	time.Sleep(cfg.DrainDelay)

	graceCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGrace)
	defer cancel()
	shutdownErr := api.Shutdown(graceCtx)

	stopRelay()
	relay.Wait()

	return errors.Join(shutdownErr, admin.Shutdown(graceCtx))
}

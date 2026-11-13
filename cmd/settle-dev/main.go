// Command settle-dev runs the whole service on one machine with no Docker
// and no database to install: it starts an embedded PostgreSQL, applies the
// migrations, loads a small marketplace so there is something to look at,
// and serves the API with its documentation.
//
// It is for development only. The API key is fixed and printed at startup.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/stivenlaiton20/settle/internal/app"
	"github.com/stivenlaiton20/settle/internal/config"
	"github.com/stivenlaiton20/settle/internal/embeddedpg"
	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/postgres"
)

const (
	apiKey       = "dev-key"
	apiAddr      = "127.0.0.1:8080"
	adminAddr    = "127.0.0.1:9090"
	postgresPort = 54329
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "settle-dev:", err)
		os.Exit(1)
	}
}

func run() error {
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	dataDir, err := filepath.Abs(filepath.Join(".dev", "postgres"))
	if err != nil {
		return err
	}
	fmt.Println("Starting PostgreSQL. The first run unpacks it and takes a minute.")
	database, err := embeddedpg.Start(embeddedpg.Options{Port: postgresPort, DataDir: dataDir})
	if err != nil {
		return err
	}
	defer database.Stop()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.Open(ctx, database.URL, 10)
	if err != nil {
		return err
	}
	defer pool.Close()

	if _, err := postgres.Migrate(ctx, pool); err != nil {
		return err
	}
	if err := seed(ctx, ledger.NewService(postgres.NewStore(pool))); err != nil {
		return fmt.Errorf("loading sample data: %w", err)
	}

	fmt.Printf(`
  settle is running.

    API docs   http://%s/docs
    API key    %s
    Metrics    http://%s/metrics
    Database   %s

  In the docs, press Authorize and paste the API key.
  Press Ctrl+C to stop. The data is kept in .dev/ between runs.

`, apiAddr, apiKey, adminAddr, database.URL)

	return app.Serve(ctx, config.Config{
		HTTPAddr:       apiAddr,
		AdminAddr:      adminAddr,
		APIKeys:        []string{apiKey},
		RequestTimeout: 10 * time.Second,
		ShutdownGrace:  5 * time.Second,
		EventSinkURL:   os.Getenv("SETTLE_EVENT_SINK_URL"),
		EventSinkToken: os.Getenv("SETTLE_EVENT_SINK_TOKEN"),
		Docs:           true,
	}, pool, log)
}

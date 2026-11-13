// Command settle runs the ledger service.
//
//	settle serve     run the API
//	settle migrate   apply pending database migrations and exit
//
// Migrations are a separate command so that a deployment can run them
// before the new version serves anything, with database credentials the
// serving process is never given.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/stivenlaiton20/settle/internal/app"
	"github.com/stivenlaiton20/settle/internal/config"
	"github.com/stivenlaiton20/settle/internal/postgres"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "settle:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "serve"
	if len(args) > 0 {
		command = args[0]
	}
	if command != "serve" && command != "migrate" {
		return fmt.Errorf("unknown command %q: expected serve or migrate", command)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if command == "serve" {
		if err := cfg.RequireAPIKeys(); err != nil {
			return err
		}
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})).
		With("service", "settle", "version", version)

	// SIGTERM is what Kubernetes sends before it kills a pod; SIGINT is
	// Ctrl+C. Either one starts a graceful shutdown.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	pool, err := postgres.Open(connectCtx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	cancel()
	if err != nil {
		return err
	}
	defer pool.Close()

	if command == "migrate" {
		applied, err := postgres.Migrate(ctx, pool)
		if err != nil {
			return err
		}
		log.Info("migrations up to date", "applied", applied)
		return nil
	}
	return app.Serve(ctx, cfg, pool, log)
}

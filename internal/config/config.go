// Package config reads the service configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	// HTTPAddr serves the API.
	HTTPAddr string
	// AdminAddr serves health checks and metrics, on a separate port so the
	// public ingress never routes to it.
	AdminAddr string

	DatabaseURL      string
	DatabaseMaxConns int32

	APIKeys []string

	// RequestTimeout bounds a single API request.
	RequestTimeout time.Duration
	// DrainDelay is how long the service keeps serving after it has started
	// reporting not ready, to give load balancers time to notice.
	DrainDelay time.Duration
	// ShutdownGrace is how long in-flight requests get to finish after the
	// drain delay.
	ShutdownGrace time.Duration

	// EventSinkURL receives ledger events. Empty disables the relay; events
	// then accumulate in the outbox until one is configured.
	EventSinkURL   string
	EventSinkToken string

	LogLevel slog.Level
	Docs     bool
}

// Load reads every setting and reports all the problems it finds at once,
// rather than making the operator fix them one restart at a time.
func Load() (Config, error) {
	var problems []error
	note := func(err error) {
		if err != nil {
			problems = append(problems, err)
		}
	}

	cfg := Config{
		HTTPAddr:       env("SETTLE_HTTP_ADDR", ":8080"),
		AdminAddr:      env("SETTLE_ADMIN_ADDR", ":9090"),
		DatabaseURL:    os.Getenv("SETTLE_DATABASE_URL"),
		EventSinkURL:   os.Getenv("SETTLE_EVENT_SINK_URL"),
		EventSinkToken: os.Getenv("SETTLE_EVENT_SINK_TOKEN"),
	}
	if cfg.DatabaseURL == "" {
		note(errors.New("SETTLE_DATABASE_URL is required"))
	}

	for _, key := range strings.Split(os.Getenv("SETTLE_API_KEYS"), ",") {
		if key = strings.TrimSpace(key); key != "" {
			cfg.APIKeys = append(cfg.APIKeys, key)
		}
	}

	var err error
	maxConns, err := intEnv("SETTLE_DATABASE_MAX_CONNS", 10)
	note(err)
	cfg.DatabaseMaxConns = int32(maxConns)

	cfg.RequestTimeout, err = durationEnv("SETTLE_REQUEST_TIMEOUT", 10*time.Second)
	note(err)
	cfg.DrainDelay, err = durationEnv("SETTLE_DRAIN_DELAY", 5*time.Second)
	note(err)
	cfg.ShutdownGrace, err = durationEnv("SETTLE_SHUTDOWN_GRACE", 20*time.Second)
	note(err)

	cfg.Docs, err = boolEnv("SETTLE_DOCS", false)
	note(err)

	if err := cfg.LogLevel.UnmarshalText([]byte(env("SETTLE_LOG_LEVEL", "info"))); err != nil {
		note(fmt.Errorf("SETTLE_LOG_LEVEL: %w", err))
	}

	return cfg, errors.Join(problems...)
}

// RequireAPIKeys is checked before serving and not by Load, because the
// migrate command shares the configuration and has no use for API keys. A
// migration job should not need to be handed a credential it never reads.
func (c Config) RequireAPIKeys() error {
	if len(c.APIKeys) == 0 {
		return errors.New("SETTLE_API_KEYS is required: one or more keys separated by commas")
	}
	return nil
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func intEnv(name string, fallback int) (int, error) {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return fallback, fmt.Errorf("%s: %q is not a positive integer", name, raw)
	}
	return value, nil
}

func durationEnv(name string, fallback time.Duration) (time.Duration, error) {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < 0 {
		return fallback, fmt.Errorf("%s: %q is not a duration such as 10s or 2m", name, raw)
	}
	return value, nil
}

func boolEnv(name string, fallback bool) (bool, error) {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback, fmt.Errorf("%s: %q is not true or false", name, raw)
	}
	return value, nil
}

// Package outbox relays the events the ledger has committed to whoever is
// listening.
//
// The ledger writes each event in the same transaction as the transfer it
// describes. That removes the failure in which the transfer commits and the
// process dies before announcing it, and the opposite one in which an event
// goes out for a transfer that then rolls back. What it cannot give is
// exactly-once delivery: a relay can publish an event and crash before
// marking it, and the event is then published again. Consumers deduplicate
// on the event id.
package outbox

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

type Message struct {
	ID        uuid.UUID
	Type      string
	Payload   json.RawMessage
	CreatedAt time.Time
}

// PublishFunc delivers one message. Returning nil means the message may be
// marked as published and never offered again.
type PublishFunc func(ctx context.Context, m Message) error

// Source is where pending messages come from.
type Source interface {
	Drain(ctx context.Context, limit int, publish PublishFunc) (int, error)
}

// Observer is told how each drain went. The relay does not know what a
// metric is; it reports what happened and the caller decides what to count.
type Observer func(published int, err error)

const (
	DefaultInterval  = time.Second
	DefaultBatchSize = 50
	maxBackoff       = 30 * time.Second
)

type Relay struct {
	Source   Source
	Publish  PublishFunc
	Interval time.Duration
	Batch    int
	Log      *slog.Logger
	Observe  Observer
}

// Run drains the source until the context is cancelled.
//
// A full batch is followed immediately by another, so a backlog clears at
// the speed of the sink rather than one batch per tick. A failed drain backs
// off, doubling up to thirty seconds: when the sink is down there is nothing
// to gain from asking it again every second.
func (r *Relay) Run(ctx context.Context) {
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	batch := r.Batch
	if batch <= 0 {
		batch = DefaultBatchSize
	}

	failures := 0
	for {
		published, err := r.Source.Drain(ctx, batch, r.Publish)
		if r.Observe != nil {
			r.Observe(published, err)
		}

		wait := interval
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			failures++
			wait = backoff(interval, failures)
			r.Log.Warn("outbox drain failed", "error", err, "published", published, "retry_in", wait)
		case published == batch:
			failures = 0
			wait = 0
		default:
			failures = 0
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func backoff(base time.Duration, failures int) time.Duration {
	wait := base
	for range failures {
		wait *= 2
		if wait >= maxBackoff {
			return maxBackoff
		}
	}
	return wait
}

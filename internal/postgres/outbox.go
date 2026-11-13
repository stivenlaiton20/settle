package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/stivenlaiton20/settle/internal/outbox"
)

// Drain hands up to limit pending events to publish, oldest first, and marks
// the ones it accepted as published. It stops at the first failure so that
// events are never delivered out of order by a single relay, and returns how
// many were published together with that failure.
//
// SKIP LOCKED lets several replicas drain at once without coordinating: each
// one claims rows the others are not already holding. The rows stay locked
// while publish runs, which means a transaction is open across network
// calls. That is a deliberate trade: the batch is small and the publisher
// has a short timeout, and in exchange a relay that dies mid-batch needs no
// lease to expire before another one picks its rows up.
func (s *Store) Drain(ctx context.Context, limit int, publish outbox.PublishFunc) (int, error) {
	var (
		published  []int64
		publishErr error
	)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`SELECT id, event_id, event_type, payload, created_at
			   FROM outbox
			  WHERE published_at IS NULL
			  ORDER BY id
			  LIMIT $1
			    FOR UPDATE SKIP LOCKED`, limit)
		if err != nil {
			return err
		}

		type pending struct {
			rowID   int64
			message outbox.Message
		}
		batch, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pending, error) {
			var p pending
			err := row.Scan(&p.rowID, &p.message.ID, &p.message.Type, &p.message.Payload, &p.message.CreatedAt)
			return p, err
		})
		if err != nil {
			return err
		}

		for _, p := range batch {
			if publishErr = publish(ctx, p.message); publishErr != nil {
				break
			}
			published = append(published, p.rowID)
		}
		if len(published) == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE outbox SET published_at = now() WHERE id = ANY($1)`, published)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("draining outbox: %w", err)
	}
	return len(published), publishErr
}

// Pending counts the events still waiting to be relayed.
func (s *Store) Pending(ctx context.Context) (int64, error) {
	var count int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE published_at IS NULL`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("counting pending events: %w", err)
	}
	return count, nil
}

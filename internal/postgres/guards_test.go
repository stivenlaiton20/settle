package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/stivenlaiton20/settle/internal/outbox"
	"github.com/stivenlaiton20/settle/internal/pgtest"
	"github.com/stivenlaiton20/settle/internal/postgres"
)

// The tests in this file go around the application and write SQL directly,
// the way a migration script or someone with psql would. They pin down what
// the database refuses on its own.

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func TestDatabaseRefusesATransferThatDoesNotBalance(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)
	ctx := context.Background()

	err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		id := uuid.New()
		if _, err := tx.Exec(ctx,
			`INSERT INTO transfers (id, idempotency_key, request_hash, kind, currency)
			 VALUES ($1, $2, '\x00', 'transfer', 'COP')`, id, id.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO entries (transfer_id, account_id, direction, amount, balance_after)
			 VALUES ($1, $2, 'debit', 500, 9500), ($1, $3, 'credit', 400, 400)`,
			id, alice.ID, bruno.ID)
		return err
	})

	if got := sqlState(err); got != "23514" {
		t.Fatalf("commit returned %v (state %q), want a check violation", err, got)
	}
}

func TestDatabaseRefusesToRewriteHistory(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	ctx := context.Background()

	statements := map[string]string{
		"update an entry":   `UPDATE entries SET amount = 1 WHERE account_id = $1`,
		"delete an entry":   `DELETE FROM entries WHERE account_id = $1`,
		"delete a transfer": `DELETE FROM transfers WHERE id IN (SELECT transfer_id FROM entries WHERE account_id = $1)`,
	}
	for name, statement := range statements {
		t.Run(name, func(t *testing.T) {
			_, err := f.pool.Exec(ctx, statement, alice.ID)
			if got := sqlState(err); got != "23001" {
				t.Fatalf("got %v (state %q), want a restrict violation", err, got)
			}
		})
	}

	t.Run("truncate entries", func(t *testing.T) {
		_, err := f.pool.Exec(ctx, `TRUNCATE entries`)
		if got := sqlState(err); got != "23001" {
			t.Fatalf("got %v (state %q), want a restrict violation", err, got)
		}
	})
}

func TestDatabaseRefusesToOverdrawACustomer(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)

	_, err := f.pool.Exec(context.Background(),
		`UPDATE accounts SET balance = -1 WHERE id = $1`, alice.ID)

	if got := sqlState(err); got != "23514" {
		t.Fatalf("got %v (state %q), want a check violation", err, got)
	}
}

func TestMigrationsApplyOnceUnderConcurrentStartup(t *testing.T) {
	pool := pgtest.NewPool(t)
	ctx := context.Background()

	// NewPool has already migrated. Starting from nothing is the case worth
	// testing: several replicas booting against an empty database.
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatalf("resetting schema: %v", err)
	}

	const replicas = 6
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		applied int
	)
	for range replicas {
		wg.Go(func() {
			ran, err := postgres.Migrate(ctx, pool)
			if err != nil {
				t.Errorf("Migrate: %v", err)
			}
			mu.Lock()
			applied += len(ran)
			mu.Unlock()
		})
	}
	wg.Wait()

	if applied != 1 {
		t.Errorf("migrations were applied %d times across %d replicas, want 1", applied, replicas)
	}
}

func TestEveryTransferLeavesOneEventInTheOutbox(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)
	drainAll(t, f)

	first := f.transfer("order-1", alice, bruno, 1_000)
	f.transfer("order-1", alice, bruno, 1_000)
	second := f.transfer("order-2", alice, bruno, 2_000)

	messages := drainAll(t, f)
	if len(messages) != 2 {
		t.Fatalf("got %d events, want 2: a replay must not announce the transfer again", len(messages))
	}
	for i, want := range []uuid.UUID{first.Transfer.ID, second.Transfer.ID} {
		if messages[i].Type != "transfer.posted" {
			t.Errorf("event %d has type %q", i, messages[i].Type)
		}
		if !containsID(messages[i].Payload, want) {
			t.Errorf("event %d does not describe transfer %s: %s", i, want, messages[i].Payload)
		}
	}

	if pending, err := f.store.Pending(context.Background()); err != nil || pending != 0 {
		t.Errorf("pending = %d, err = %v, want 0", pending, err)
	}
}

func TestAFailedPublishLeavesTheEventPending(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)
	drainAll(t, f)
	f.transfer("order-1", alice, bruno, 1_000)
	f.transfer("order-2", alice, bruno, 1_000)
	f.transfer("order-3", alice, bruno, 1_000)
	ctx := context.Background()

	sinkDown := errors.New("sink is down")
	calls := 0
	published, err := f.store.Drain(ctx, 10, func(context.Context, outbox.Message) error {
		calls++
		if calls == 2 {
			return sinkDown
		}
		return nil
	})

	if !errors.Is(err, sinkDown) {
		t.Fatalf("Drain returned %v, want the sink error", err)
	}
	if published != 1 || calls != 2 {
		t.Errorf("published %d after %d calls, want 1 after 2: draining must stop at the first failure", published, calls)
	}
	if remaining := drainAll(t, f); len(remaining) != 2 {
		t.Errorf("%d events were left, want 2", len(remaining))
	}
}

func drainAll(t *testing.T, f *fixture) []outbox.Message {
	t.Helper()
	var messages []outbox.Message
	_, err := f.store.Drain(context.Background(), 1_000, func(_ context.Context, m outbox.Message) error {
		messages = append(messages, m)
		return nil
	})
	if err != nil {
		t.Fatalf("Drain: %v", err)
	}
	return messages
}

func containsID(payload []byte, id uuid.UUID) bool {
	return bytes.Contains(payload, []byte(id.String()))
}

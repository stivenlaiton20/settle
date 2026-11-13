package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/stivenlaiton20/settle/internal/ledger"
)

const (
	uniqueViolation       = "23505"
	reversedOnceIndex     = "transfers_reversed_once"
	entryColumns          = "e.seq, e.transfer_id, e.account_id, e.direction, e.amount, e.balance_after, e.created_at"
	entryColumnsWithMoney = entryColumns + ", a.currency"
)

// Post records a posting exactly once per idempotency key.
//
// The transfer row is inserted first and doubles as the idempotency record.
// If another request with the same key is in flight, the insert blocks on
// the unique index until that request commits or rolls back; it then either
// finds the row and replays it, or wins the insert and carries on. No
// separate lookup can race with it, because there is no separate lookup.
//
// A posting that is refused rolls the insert back with everything else, so a
// request that failed for lack of funds can be retried with the same key
// once the funds are there.
func (s *Store) Post(ctx context.Context, cmd ledger.PostCommand) (ledger.Result, error) {
	var result ledger.Result
	fingerprint := cmd.Posting.Fingerprint()

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		inserted, err := insertTransfer(ctx, tx, cmd, fingerprint[:])
		if err != nil {
			return err
		}
		if !inserted {
			result.Replayed = true
			result.Transfer, err = replay(ctx, tx, cmd.IdempotencyKey, fingerprint[:])
			return err
		}

		accounts, err := lockAccounts(ctx, tx, cmd.Posting.AccountIDs())
		if err != nil {
			return err
		}
		movements, err := cmd.Posting.Apply(accounts)
		if err != nil {
			return err
		}
		if err := writeMovements(ctx, tx, cmd.TransferID, movements); err != nil {
			return err
		}

		result.Transfer, err = loadTransfer(ctx, tx, cmd.TransferID)
		if err != nil {
			return err
		}
		return enqueueEvent(ctx, tx, result.Transfer)
	})
	if err != nil {
		return ledger.Result{}, err
	}
	return result, nil
}

func insertTransfer(ctx context.Context, tx pgx.Tx, cmd ledger.PostCommand, fingerprint []byte) (bool, error) {
	var reverses *uuid.UUID
	if id := cmd.Posting.Reverses(); id != uuid.Nil {
		reverses = &id
	}

	tag, err := tx.Exec(ctx,
		`INSERT INTO transfers (id, idempotency_key, request_hash, kind, currency, reference, reverses)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT ON CONSTRAINT transfers_idempotency_key_unique DO NOTHING`,
		cmd.TransferID, cmd.IdempotencyKey, fingerprint, string(cmd.Posting.Kind()),
		cmd.Posting.Currency().Code(), cmd.Posting.Reference(), reverses)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == reversedOnceIndex {
			return false, ledger.ErrAlreadyReversed
		}
		return false, fmt.Errorf("inserting transfer: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func replay(ctx context.Context, tx pgx.Tx, key string, fingerprint []byte) (ledger.Transfer, error) {
	var (
		id     uuid.UUID
		stored []byte
	)
	err := tx.QueryRow(ctx,
		`SELECT id, request_hash FROM transfers WHERE idempotency_key = $1`, key).
		Scan(&id, &stored)
	if err != nil {
		return ledger.Transfer{}, fmt.Errorf("reading the original transfer: %w", err)
	}
	if !bytes.Equal(stored, fingerprint) {
		return ledger.Transfer{}, ledger.ErrIdempotencyKeyReused
	}
	return loadTransfer(ctx, tx, id)
}

// writeMovements inserts the entries and moves the balances in one round
// trip to the database.
func writeMovements(ctx context.Context, tx pgx.Tx, transferID uuid.UUID, movements []ledger.Movement) error {
	batch := &pgx.Batch{}
	for _, m := range movements {
		batch.Queue(
			`INSERT INTO entries (transfer_id, account_id, direction, amount, balance_after)
			 VALUES ($1, $2, $3, $4, $5)`,
			transferID, m.AccountID, string(m.Direction), m.Amount.Minor(), m.BalanceAfter.Minor())
		batch.Queue(
			`UPDATE accounts SET balance = $2 WHERE id = $1`,
			m.AccountID, m.BalanceAfter.Minor())
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("writing entries: %w", err)
	}
	return nil
}

func enqueueEvent(ctx context.Context, tx pgx.Tx, transfer ledger.Transfer) error {
	event, err := transfer.Event()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		return fmt.Errorf("encoding event: %w", err)
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO outbox (event_id, event_type, payload) VALUES ($1, $2, $3)`,
		event.ID, event.Type, payload)
	if err != nil {
		return fmt.Errorf("writing event to the outbox: %w", err)
	}
	return nil
}

func (s *Store) Transfer(ctx context.Context, id uuid.UUID) (ledger.Transfer, error) {
	return loadTransfer(ctx, s.pool, id)
}

func loadTransfer(ctx context.Context, q querier, id uuid.UUID) (ledger.Transfer, error) {
	var (
		transfer ledger.Transfer
		kind     string
		currency string
		reverses *uuid.UUID
	)
	err := q.QueryRow(ctx,
		`SELECT id, kind, currency, reference, reverses, created_at FROM transfers WHERE id = $1`, id).
		Scan(&transfer.ID, &kind, &currency, &transfer.Reference, &reverses, &transfer.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ledger.Transfer{}, fmt.Errorf("%w: %s", ledger.ErrTransferNotFound, id)
	}
	if err != nil {
		return ledger.Transfer{}, fmt.Errorf("reading transfer %s: %w", id, err)
	}

	zero, err := toMoney(0, currency)
	if err != nil {
		return ledger.Transfer{}, fmt.Errorf("transfer %s: %w", id, err)
	}
	transfer.Kind = ledger.TransferKind(kind)
	transfer.Currency = zero.Currency()
	if reverses != nil {
		transfer.Reverses = *reverses
	}

	rows, err := q.Query(ctx,
		`SELECT `+entryColumnsWithMoney+`
		   FROM entries e JOIN accounts a ON a.id = e.account_id
		  WHERE e.transfer_id = $1
		  ORDER BY e.seq`, id)
	if err != nil {
		return ledger.Transfer{}, fmt.Errorf("reading entries of transfer %s: %w", id, err)
	}
	transfer.Entries, err = pgx.CollectRows(rows, scanEntry)
	if err != nil {
		return ledger.Transfer{}, fmt.Errorf("reading entries of transfer %s: %w", id, err)
	}
	return transfer, nil
}

// Entries returns one page of an account statement, newest first. A before
// value of zero starts from the most recent entry.
func (s *Store) Entries(ctx context.Context, accountID uuid.UUID, before int64, limit int) ([]ledger.Entry, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+entryColumnsWithMoney+`
		   FROM entries e JOIN accounts a ON a.id = e.account_id
		  WHERE e.account_id = $1 AND ($2::bigint = 0 OR e.seq < $2)
		  ORDER BY e.seq DESC
		  LIMIT $3`,
		accountID, before, limit)
	if err != nil {
		return nil, fmt.Errorf("reading statement of account %s: %w", accountID, err)
	}
	entries, err := pgx.CollectRows(rows, scanEntry)
	if err != nil {
		return nil, fmt.Errorf("reading statement of account %s: %w", accountID, err)
	}
	return entries, nil
}

func scanEntry(row pgx.CollectableRow) (ledger.Entry, error) {
	var (
		entry        ledger.Entry
		direction    string
		amount       int64
		balanceAfter int64
		currency     string
	)
	err := row.Scan(&entry.Seq, &entry.TransferID, &entry.AccountID, &direction,
		&amount, &balanceAfter, &entry.CreatedAt, &currency)
	if err != nil {
		return ledger.Entry{}, err
	}
	entry.Direction = ledger.Direction(direction)
	if entry.Amount, err = toMoney(amount, currency); err != nil {
		return ledger.Entry{}, err
	}
	if entry.BalanceAfter, err = toMoney(balanceAfter, currency); err != nil {
		return ledger.Entry{}, err
	}
	return entry, nil
}

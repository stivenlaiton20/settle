package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/stivenlaiton20/settle/internal/ledger"
)

const accountColumns = "id, name, kind, currency, balance, created_at"

func scanAccount(row pgx.Row) (ledger.Account, error) {
	var (
		account  ledger.Account
		kind     string
		currency string
		balance  int64
	)
	if err := row.Scan(&account.ID, &account.Name, &kind, &currency, &balance, &account.CreatedAt); err != nil {
		return ledger.Account{}, err
	}
	amount, err := toMoney(balance, currency)
	if err != nil {
		return ledger.Account{}, fmt.Errorf("account %s: %w", account.ID, err)
	}
	account.Kind = ledger.AccountKind(kind)
	account.Balance = amount
	return account, nil
}

func (s *Store) CreateAccount(ctx context.Context, account ledger.Account) (ledger.Account, error) {
	row := s.pool.QueryRow(ctx,
		`INSERT INTO accounts (id, name, kind, currency)
		 VALUES ($1, $2, $3, $4)
		 RETURNING `+accountColumns,
		account.ID, account.Name, string(account.Kind), account.Currency().Code())

	created, err := scanAccount(row)
	if err != nil {
		return ledger.Account{}, fmt.Errorf("creating account: %w", err)
	}
	return created, nil
}

func (s *Store) Account(ctx context.Context, id uuid.UUID) (ledger.Account, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+accountColumns+` FROM accounts WHERE id = $1`, id)

	account, err := scanAccount(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ledger.Account{}, fmt.Errorf("%w: %s", ledger.ErrAccountNotFound, id)
	}
	if err != nil {
		return ledger.Account{}, fmt.Errorf("reading account %s: %w", id, err)
	}
	return account, nil
}

// Accounts pages by key rather than by offset: the cost of a page does not
// grow with how deep into the list it is, and an account created while
// someone is paging cannot shift a row onto a page they have already read.
func (s *Store) Accounts(ctx context.Context, after uuid.UUID, limit int) ([]ledger.Account, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+accountColumns+` FROM accounts WHERE id > $1 ORDER BY id LIMIT $2`,
		after, limit)
	if err != nil {
		return nil, fmt.Errorf("listing accounts: %w", err)
	}
	accounts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ledger.Account, error) {
		return scanAccount(row)
	})
	if err != nil {
		return nil, fmt.Errorf("listing accounts: %w", err)
	}
	return accounts, nil
}

// lockAccounts reads the given accounts and holds a row lock on each until
// the transaction ends. The ids must already be sorted: ORDER BY makes
// PostgreSQL take the locks in that order, and a consistent order across
// every transaction is what rules out a deadlock between two transfers that
// touch the same pair of accounts from opposite ends.
func lockAccounts(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]ledger.Account, error) {
	rows, err := tx.Query(ctx,
		`SELECT `+accountColumns+` FROM accounts WHERE id = ANY($1) ORDER BY id FOR UPDATE`,
		ids)
	if err != nil {
		return nil, fmt.Errorf("locking accounts: %w", err)
	}
	accounts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ledger.Account, error) {
		return scanAccount(row)
	})
	if err != nil {
		return nil, fmt.Errorf("locking accounts: %w", err)
	}

	byID := make(map[uuid.UUID]ledger.Account, len(accounts))
	for _, account := range accounts {
		byID[account.ID] = account
	}
	return byID, nil
}

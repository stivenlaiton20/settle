package ledger

import (
	"context"

	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/money"
)

// Store is what the ledger needs from its database.
//
// Post carries the weight: it must lock the accounts the posting names in
// the order Posting.AccountIDs returns them, call Posting.Apply on the locked
// rows, and write the transfer, its entries, the new balances and the
// outgoing event in one transaction, or write nothing at all.
type Store interface {
	CreateAccount(ctx context.Context, account Account) (Account, error)
	Account(ctx context.Context, id uuid.UUID) (Account, error)
	Accounts(ctx context.Context, after uuid.UUID, limit int) ([]Account, error)
	Entries(ctx context.Context, accountID uuid.UUID, before int64, limit int) ([]Entry, error)
	Post(ctx context.Context, cmd PostCommand) (Result, error)
	Transfer(ctx context.Context, id uuid.UUID) (Transfer, error)
}

// PostCommand asks the store to record a posting once and only once for the
// given idempotency key.
type PostCommand struct {
	TransferID     uuid.UUID
	IdempotencyKey string
	Posting        Posting
}

// Result is a recorded transfer. Replayed reports that the idempotency key
// had been seen before with the same request, and that the transfer returned
// is the one recorded the first time rather than a new one.
type Result struct {
	Transfer Transfer
	Replayed bool
}

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

type Service struct {
	store Store
}

func NewService(store Store) *Service {
	return &Service{store: store}
}

func (s *Service) OpenAccount(ctx context.Context, name string, kind AccountKind, currency money.Currency) (Account, error) {
	account, err := NewAccount(name, kind, currency)
	if err != nil {
		return Account{}, err
	}
	return s.store.CreateAccount(ctx, account)
}

func (s *Service) Account(ctx context.Context, id uuid.UUID) (Account, error) {
	return s.store.Account(ctx, id)
}

// Page is one page of a list. More reports whether another page follows, so
// a client knows when to stop without requesting an empty one.
type Page[T any] struct {
	Items []T
	More  bool
}

// Accounts lists accounts in creation order, starting after the given
// identifier. Pass uuid.Nil for the first page.
func (s *Service) Accounts(ctx context.Context, after uuid.UUID, limit int) (Page[Account], error) {
	size := pageSize(limit)
	accounts, err := s.store.Accounts(ctx, after, size+1)
	if err != nil {
		return Page[Account]{}, err
	}
	return paginate(accounts, size), nil
}

// Statement lists the entries of an account, newest first, starting below
// the given sequence number. Pass zero for the first page.
func (s *Service) Statement(ctx context.Context, accountID uuid.UUID, before int64, limit int) (Page[Entry], error) {
	// An unknown account and an account with no entries both produce an
	// empty page, and only one of them is an error.
	if _, err := s.store.Account(ctx, accountID); err != nil {
		return Page[Entry]{}, err
	}
	size := pageSize(limit)
	entries, err := s.store.Entries(ctx, accountID, before, size+1)
	if err != nil {
		return Page[Entry]{}, err
	}
	return paginate(entries, size), nil
}

func (s *Service) TransferByID(ctx context.Context, id uuid.UUID) (Transfer, error) {
	return s.store.Transfer(ctx, id)
}

type TransferCommand struct {
	IdempotencyKey string
	Source         uuid.UUID
	Destination    uuid.UUID
	Amount         money.Money
	Reference      string
}

// Transfer moves an amount from one account to another.
func (s *Service) Transfer(ctx context.Context, cmd TransferCommand) (Result, error) {
	posting, err := NewPosting(KindTransfer, cmd.Reference, []Leg{
		{AccountID: cmd.Source, Direction: Debit, Amount: cmd.Amount},
		{AccountID: cmd.Destination, Direction: Credit, Amount: cmd.Amount},
	})
	if err != nil {
		return Result{}, err
	}
	return s.post(ctx, cmd.IdempotencyKey, posting)
}

type SettleCommand struct {
	IdempotencyKey string
	Source         uuid.UUID
	Amount         money.Money
	Splits         []Split
	Reference      string
}

// Settle pays an amount out of one account and divides it between several
// others according to their weights.
func (s *Service) Settle(ctx context.Context, cmd SettleCommand) (Result, error) {
	posting, err := NewSettlement(cmd.Source, cmd.Amount, cmd.Splits, cmd.Reference)
	if err != nil {
		return Result{}, err
	}
	return s.post(ctx, cmd.IdempotencyKey, posting)
}

type ReverseCommand struct {
	IdempotencyKey string
	TransferID     uuid.UUID
}

// Reverse records the mirror image of an earlier transfer. A transfer can be
// reversed once; the store enforces that with a unique index, so two
// concurrent attempts cannot both succeed.
func (s *Service) Reverse(ctx context.Context, cmd ReverseCommand) (Result, error) {
	if err := validateIdempotencyKey(cmd.IdempotencyKey); err != nil {
		return Result{}, err
	}
	original, err := s.store.Transfer(ctx, cmd.TransferID)
	if err != nil {
		return Result{}, err
	}
	posting, err := original.Reversal()
	if err != nil {
		return Result{}, err
	}
	return s.post(ctx, cmd.IdempotencyKey, posting)
}

func (s *Service) post(ctx context.Context, key string, posting Posting) (Result, error) {
	if err := validateIdempotencyKey(key); err != nil {
		return Result{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Result{}, err
	}
	return s.store.Post(ctx, PostCommand{TransferID: id, IdempotencyKey: key, Posting: posting})
}

const maxIdempotencyKeyLength = 255

func validateIdempotencyKey(key string) error {
	const field = "Idempotency-Key"
	if key == "" {
		return invalid(field, "header is required")
	}
	if len(key) > maxIdempotencyKeyLength {
		return invalid(field, "must be at most %d characters", maxIdempotencyKeyLength)
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return invalid(field, "must contain only visible ASCII characters")
		}
	}
	return nil
}

func pageSize(limit int) int {
	switch {
	case limit <= 0:
		return DefaultPageSize
	case limit > MaxPageSize:
		return MaxPageSize
	default:
		return limit
	}
}

// paginate expects one row more than the page size. The extra row is never
// returned; its presence is how the caller learns there is a next page.
func paginate[T any](rows []T, size int) Page[T] {
	if len(rows) > size {
		return Page[T]{Items: rows[:size], More: true}
	}
	return Page[T]{Items: rows}
}

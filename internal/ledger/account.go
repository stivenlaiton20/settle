package ledger

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/money"
)

// AccountKind decides whether an account may hold a negative balance.
type AccountKind string

const (
	// KindCustomer accounts hold money the platform owes to someone: the
	// proceeds of a seller, the wallet of a buyer. They can never be
	// overdrawn.
	KindCustomer AccountKind = "customer"

	// KindSystem accounts stand for the world outside the ledger: the bank
	// account money arrives from, the fees the platform keeps. Money entering
	// the ledger is a debit against one of them, so their balance is allowed
	// to go below zero.
	KindSystem AccountKind = "system"
)

func ParseAccountKind(s string) (AccountKind, error) {
	switch AccountKind(s) {
	case KindCustomer, KindSystem:
		return AccountKind(s), nil
	default:
		return "", invalid("kind", "must be %q or %q", KindCustomer, KindSystem)
	}
}

const maxAccountNameLength = 120

type Account struct {
	ID        uuid.UUID
	Name      string
	Kind      AccountKind
	Balance   money.Money
	CreatedAt time.Time
}

func (a Account) Currency() money.Currency { return a.Balance.Currency() }

// NewAccount opens an empty account. The identifier is a version 7 UUID, so
// accounts sort by creation time and the primary key index grows at one end
// instead of splitting pages at random.
func NewAccount(name string, kind AccountKind, currency money.Currency) (Account, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Account{}, invalid("name", "is required")
	}
	if utf8.RuneCountInString(name) > maxAccountNameLength {
		return Account{}, invalid("name", "must be at most %d characters", maxAccountNameLength)
	}
	if _, err := ParseAccountKind(string(kind)); err != nil {
		return Account{}, err
	}
	balance, err := money.Zero(currency)
	if err != nil {
		return Account{}, invalid("currency", "is required")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Account{}, err
	}
	return Account{ID: id, Name: name, Kind: kind, Balance: balance}, nil
}

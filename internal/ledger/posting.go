package ledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/money"
)

// Direction is the side of the ledger an entry sits on. Every account here
// carries a credit-normal balance: a credit raises it and a debit lowers it.
type Direction string

const (
	Debit  Direction = "debit"
	Credit Direction = "credit"
)

func (d Direction) opposite() Direction {
	if d == Debit {
		return Credit
	}
	return Debit
}

type TransferKind string

const (
	KindTransfer   TransferKind = "transfer"
	KindSettlement TransferKind = "settlement"
	KindReversal   TransferKind = "reversal"
)

// Leg is one side of a posting: an amount entering or leaving one account.
type Leg struct {
	AccountID uuid.UUID
	Direction Direction
	Amount    money.Money
}

const (
	maxReferenceLength = 200
	maxLegs            = 32
)

// Posting is a set of legs that has already been proven to balance. It can
// only be built through NewPosting, so code that receives one does not need
// to check it again, and the store never has to decide whether what it is
// about to write is a legal ledger entry.
type Posting struct {
	kind      TransferKind
	reference string
	reverses  uuid.UUID
	currency  money.Currency
	legs      []Leg
}

// NewPosting validates the legs and returns them as a posting. The rules:
// at least one debit and one credit, strictly positive amounts in a single
// currency, each account named once, and debits equal to credits.
func NewPosting(kind TransferKind, reference string, legs []Leg) (Posting, error) {
	if utf8.RuneCountInString(reference) > maxReferenceLength {
		return Posting{}, invalid("reference", "must be at most %d characters", maxReferenceLength)
	}
	if len(legs) < 2 {
		return Posting{}, invalid("legs", "a posting needs at least two legs")
	}
	if len(legs) > maxLegs {
		return Posting{}, invalid("legs", "a posting can have at most %d legs", maxLegs)
	}

	currency := legs[0].Amount.Currency()
	net, err := money.Zero(currency)
	if err != nil {
		return Posting{}, invalid("amount", "is missing a currency")
	}

	seen := make(map[uuid.UUID]struct{}, len(legs))
	var debits, credits int
	for _, leg := range legs {
		if leg.AccountID == uuid.Nil {
			return Posting{}, invalid("account_id", "is required")
		}
		if _, dup := seen[leg.AccountID]; dup {
			return Posting{}, invalid("account_id", "account %s appears more than once", leg.AccountID)
		}
		seen[leg.AccountID] = struct{}{}

		if leg.Amount.Currency() != currency {
			return Posting{}, invalid("currency", "all legs must share one currency")
		}
		if !leg.Amount.IsPositive() {
			return Posting{}, invalid("amount", "must be greater than zero")
		}

		signed := leg.Amount
		switch leg.Direction {
		case Credit:
			credits++
		case Debit:
			debits++
			if signed, err = leg.Amount.Neg(); err != nil {
				return Posting{}, invalid("amount", "is out of range")
			}
		default:
			return Posting{}, invalid("direction", "must be %q or %q", Debit, Credit)
		}
		if net, err = net.Add(signed); err != nil {
			return Posting{}, invalid("amount", "is out of range")
		}
	}

	if debits == 0 || credits == 0 {
		return Posting{}, invalid("legs", "a posting needs at least one debit and one credit")
	}
	if !net.IsZero() {
		return Posting{}, invalid("legs", "debits and credits differ by %s", net)
	}

	return Posting{
		kind:      kind,
		reference: reference,
		currency:  currency,
		legs:      slices.Clone(legs),
	}, nil
}

func (p Posting) Kind() TransferKind       { return p.kind }
func (p Posting) Reference() string        { return p.reference }
func (p Posting) Currency() money.Currency { return p.currency }
func (p Posting) Legs() []Leg              { return slices.Clone(p.legs) }

// Reverses is the transfer this posting undoes, or uuid.Nil.
func (p Posting) Reverses() uuid.UUID { return p.reverses }

// AccountIDs returns the accounts the posting touches in ascending order.
// The store locks them in exactly this order, so two postings that share
// accounts always queue behind each other instead of each holding one lock
// while waiting for the lock the other holds.
func (p Posting) AccountIDs() []uuid.UUID {
	ids := make([]uuid.UUID, len(p.legs))
	for i, leg := range p.legs {
		ids[i] = leg.AccountID
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return ids
}

// Fingerprint identifies the content of the posting independently of the
// order its legs were given in. It is stored next to the idempotency key so
// that a retry can be told apart from a different request reusing the key.
func (p Posting) Fingerprint() [sha256.Size]byte {
	legs := slices.Clone(p.legs)
	slices.SortFunc(legs, func(a, b Leg) int { return bytes.Compare(a.AccountID[:], b.AccountID[:]) })

	h := sha256.New()
	writeField := func(b []byte) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(b)))
		h.Write(size[:])
		h.Write(b)
	}
	writeField([]byte(p.kind))
	writeField([]byte(p.reference))
	writeField(p.reverses[:])
	writeField([]byte(p.currency.Code()))
	for _, leg := range legs {
		writeField(leg.AccountID[:])
		writeField([]byte(leg.Direction))
		var amount [8]byte
		binary.BigEndian.PutUint64(amount[:], uint64(leg.Amount.Minor()))
		writeField(amount[:])
	}

	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// Movement is a leg together with the balance it leaves behind.
type Movement struct {
	Leg
	BalanceAfter money.Money
}

// Apply works out what the posting does to the given accounts and refuses it
// if any rule would be broken. The accounts must be the current, locked rows
// for every account the posting names; Apply reads their balances as the
// truth and has no way to notice a stale one.
func (p Posting) Apply(accounts map[uuid.UUID]Account) ([]Movement, error) {
	movements := make([]Movement, 0, len(p.legs))
	for _, leg := range p.legs {
		account, ok := accounts[leg.AccountID]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrAccountNotFound, leg.AccountID)
		}
		if account.Currency() != p.currency {
			return nil, fmt.Errorf("%w: account %s holds %s, posting is in %s",
				ErrCurrencyMismatch, account.ID, account.Currency(), p.currency)
		}

		var (
			after money.Money
			err   error
		)
		if leg.Direction == Credit {
			after, err = account.Balance.Add(leg.Amount)
		} else {
			after, err = account.Balance.Sub(leg.Amount)
		}
		if err != nil {
			return nil, fmt.Errorf("applying %s to account %s: %w", leg.Direction, account.ID, err)
		}
		if account.Kind == KindCustomer && after.IsNegative() {
			return nil, fmt.Errorf("%w: account %s", ErrInsufficientFunds, account.ID)
		}
		movements = append(movements, Movement{Leg: leg, BalanceAfter: after})
	}
	return movements, nil
}

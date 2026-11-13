package ledger

import (
	"time"

	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/money"
)

// Entry is a leg as it was recorded: immutable, numbered, and carrying the
// balance of its account immediately after it was applied.
type Entry struct {
	Seq          int64
	TransferID   uuid.UUID
	AccountID    uuid.UUID
	Direction    Direction
	Amount       money.Money
	BalanceAfter money.Money
	CreatedAt    time.Time
}

// Transfer is a posting that has been written to the ledger.
type Transfer struct {
	ID        uuid.UUID
	Kind      TransferKind
	Reference string
	Reverses  uuid.UUID
	Currency  money.Currency
	Entries   []Entry
	CreatedAt time.Time
}

// Reversal builds the posting that undoes this transfer: the same legs with
// their directions swapped. A ledger never edits or deletes what it has
// recorded, so a mistake is corrected by adding its mirror image.
func (t Transfer) Reversal() (Posting, error) {
	if t.Kind == KindReversal {
		return Posting{}, ErrNotReversible
	}
	legs := make([]Leg, len(t.Entries))
	for i, entry := range t.Entries {
		legs[i] = Leg{
			AccountID: entry.AccountID,
			Direction: entry.Direction.opposite(),
			Amount:    entry.Amount,
		}
	}
	posting, err := NewPosting(KindReversal, t.Reference, legs)
	if err != nil {
		return Posting{}, err
	}
	posting.reverses = t.ID
	return posting, nil
}

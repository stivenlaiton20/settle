package ledger

import (
	"errors"

	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/money"
)

// Split is the share of a settlement owed to one party, as a weight relative
// to the other splits. Weights of 97 and 3 pay out 97% and 3%; so do 970
// and 30.
type Split struct {
	AccountID uuid.UUID
	Weight    int64
}

// NewSettlement builds the posting that pays an amount out of one account
// and divides it between several others.
//
// The division uses money.Allocate, so the shares always add up to the
// amount taken from the source. Paying 100.00 out in thirds credits 33.34,
// 33.33 and 33.33: the leftover cent goes to the first party instead of
// disappearing from the books.
func NewSettlement(source uuid.UUID, amount money.Money, splits []Split, reference string) (Posting, error) {
	if !amount.IsPositive() {
		return Posting{}, invalid("amount", "must be greater than zero")
	}
	if len(splits) == 0 {
		return Posting{}, invalid("splits", "at least one split is required")
	}

	weights := make([]int64, len(splits))
	for i, split := range splits {
		if split.Weight <= 0 {
			return Posting{}, invalid("splits", "every weight must be greater than zero")
		}
		weights[i] = split.Weight
	}

	shares, err := amount.Allocate(weights)
	if err != nil {
		if errors.Is(err, money.ErrOverflow) {
			return Posting{}, invalid("splits", "amount and weights are too large to divide exactly")
		}
		return Posting{}, err
	}

	legs := make([]Leg, 0, len(splits)+1)
	legs = append(legs, Leg{AccountID: source, Direction: Debit, Amount: amount})
	for i, share := range shares {
		// A share rounds down to nothing when the amount is smaller than
		// the number of parties. There is no entry to record for it.
		if share.IsZero() {
			continue
		}
		legs = append(legs, Leg{AccountID: splits[i].AccountID, Direction: Credit, Amount: share})
	}
	return NewPosting(KindSettlement, reference, legs)
}

package ledger

import (
	"time"

	"github.com/google/uuid"
)

// Event is what the ledger announces to the outside world when a transfer is
// posted. It is written in the same transaction as the transfer and relayed
// afterwards, so a consumer hears about every transfer that committed and
// about none that did not.
type Event struct {
	ID      uuid.UUID
	Type    string
	Payload EventPayload
}

type EventPayload struct {
	TransferID string       `json:"transfer_id"`
	Kind       TransferKind `json:"kind"`
	Reference  string       `json:"reference"`
	Reverses   *string      `json:"reverses"`
	Currency   string       `json:"currency"`
	Entries    []EventEntry `json:"entries"`
	PostedAt   time.Time    `json:"posted_at"`
}

type EventEntry struct {
	AccountID    string    `json:"account_id"`
	Direction    Direction `json:"direction"`
	Amount       int64     `json:"amount"`
	BalanceAfter int64     `json:"balance_after"`
}

const (
	EventTransferPosted   = "transfer.posted"
	EventSettlementPosted = "settlement.posted"
	EventTransferReversed = "transfer.reversed"
)

func eventType(kind TransferKind) string {
	switch kind {
	case KindSettlement:
		return EventSettlementPosted
	case KindReversal:
		return EventTransferReversed
	default:
		return EventTransferPosted
	}
}

// Event describes the transfer for consumers outside the ledger.
func (t Transfer) Event() (Event, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Event{}, err
	}
	payload := EventPayload{
		TransferID: t.ID.String(),
		Kind:       t.Kind,
		Reference:  t.Reference,
		Currency:   t.Currency.Code(),
		Entries:    make([]EventEntry, len(t.Entries)),
		PostedAt:   t.CreatedAt,
	}
	if t.Reverses != uuid.Nil {
		reverses := t.Reverses.String()
		payload.Reverses = &reverses
	}
	for i, entry := range t.Entries {
		payload.Entries[i] = EventEntry{
			AccountID:    entry.AccountID.String(),
			Direction:    entry.Direction,
			Amount:       entry.Amount.Minor(),
			BalanceAfter: entry.BalanceAfter.Minor(),
		}
	}
	return Event{ID: id, Type: eventType(t.Kind), Payload: payload}, nil
}

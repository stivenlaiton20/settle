package httpapi

import (
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/money"
)

// The request and response shapes of the API. They are separate from the
// ledger types on purpose: renaming a Go field must never be able to change
// what a client receives.
//
// Amounts cross the wire as integers in the minor unit of their currency
// (15000 with "USD" is 150.00 dollars). A decimal would have to pass through
// a float in most JSON parsers, and that is where cents go missing.

type moneyBody struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

func toMoneyBody(m money.Money) moneyBody {
	return moneyBody{Amount: m.Minor(), Currency: m.Currency().Code()}
}

type createAccountRequest struct {
	Name     string `json:"name" binding:"required,max=120"`
	Kind     string `json:"kind" binding:"required,oneof=customer system"`
	Currency string `json:"currency" binding:"required,iso4217"`
}

type createTransferRequest struct {
	SourceAccountID      string `json:"source_account_id" binding:"required,uuid"`
	DestinationAccountID string `json:"destination_account_id" binding:"required,uuid"`
	Amount               int64  `json:"amount" binding:"required,gt=0"`
	Currency             string `json:"currency" binding:"required,iso4217"`
	Reference            string `json:"reference" binding:"max=200"`
}

type createSettlementRequest struct {
	SourceAccountID string      `json:"source_account_id" binding:"required,uuid"`
	Amount          int64       `json:"amount" binding:"required,gt=0"`
	Currency        string      `json:"currency" binding:"required,iso4217"`
	Splits          []splitBody `json:"splits" binding:"required,min=1,max=31,dive"`
	Reference       string      `json:"reference" binding:"max=200"`
}

type splitBody struct {
	AccountID string `json:"account_id" binding:"required,uuid"`
	Weight    int64  `json:"weight" binding:"required,gt=0"`
}

type accountBody struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Balance   moneyBody `json:"balance"`
	CreatedAt time.Time `json:"created_at"`
}

func toAccountBody(a ledger.Account) accountBody {
	return accountBody{
		ID:        a.ID.String(),
		Name:      a.Name,
		Kind:      string(a.Kind),
		Balance:   toMoneyBody(a.Balance),
		CreatedAt: a.CreatedAt,
	}
}

type entryBody struct {
	Seq          int64     `json:"seq"`
	TransferID   string    `json:"transfer_id"`
	AccountID    string    `json:"account_id"`
	Direction    string    `json:"direction"`
	Amount       moneyBody `json:"amount"`
	BalanceAfter moneyBody `json:"balance_after"`
	CreatedAt    time.Time `json:"created_at"`
}

func toEntryBody(e ledger.Entry) entryBody {
	return entryBody{
		Seq:          e.Seq,
		TransferID:   e.TransferID.String(),
		AccountID:    e.AccountID.String(),
		Direction:    string(e.Direction),
		Amount:       toMoneyBody(e.Amount),
		BalanceAfter: toMoneyBody(e.BalanceAfter),
		CreatedAt:    e.CreatedAt,
	}
}

type transferBody struct {
	ID        string      `json:"id"`
	Kind      string      `json:"kind"`
	Reference string      `json:"reference"`
	Reverses  *string     `json:"reverses"`
	Currency  string      `json:"currency"`
	Entries   []entryBody `json:"entries"`
	CreatedAt time.Time   `json:"created_at"`
}

func toTransferBody(t ledger.Transfer) transferBody {
	body := transferBody{
		ID:        t.ID.String(),
		Kind:      string(t.Kind),
		Reference: t.Reference,
		Currency:  t.Currency.Code(),
		Entries:   mapSlice(t.Entries, toEntryBody),
		CreatedAt: t.CreatedAt,
	}
	if t.Reverses != uuid.Nil {
		reverses := t.Reverses.String()
		body.Reverses = &reverses
	}
	return body
}

// listBody is one page of a collection. NextCursor is null on the last page;
// otherwise passing it back as ?cursor= returns the page that follows.
type listBody[T any] struct {
	Data       []T     `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

func toAccountList(page ledger.Page[ledger.Account]) listBody[accountBody] {
	list := listBody[accountBody]{Data: mapSlice(page.Items, toAccountBody)}
	if page.More {
		cursor := page.Items[len(page.Items)-1].ID.String()
		list.NextCursor = &cursor
	}
	return list
}

func toEntryList(page ledger.Page[ledger.Entry]) listBody[entryBody] {
	list := listBody[entryBody]{Data: mapSlice(page.Items, toEntryBody)}
	if page.More {
		cursor := strconv.FormatInt(page.Items[len(page.Items)-1].Seq, 10)
		list.NextCursor = &cursor
	}
	return list
}

// mapSlice always returns a non-nil slice, so an empty list is encoded as []
// and not as null.
func mapSlice[T, U any](items []T, convert func(T) U) []U {
	out := make([]U, len(items))
	for i, item := range items {
		out[i] = convert(item)
	}
	return out
}

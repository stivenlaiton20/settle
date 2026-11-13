package ledger

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/money"
)

func cop(t *testing.T, minor int64) money.Money {
	t.Helper()
	m, err := money.New(minor, money.COP)
	if err != nil {
		t.Fatalf("money.New: %v", err)
	}
	return m
}

func account(t *testing.T, kind AccountKind, balance int64) Account {
	t.Helper()
	a, err := NewAccount("test", kind, money.COP)
	if err != nil {
		t.Fatalf("NewAccount: %v", err)
	}
	a.Balance = cop(t, balance)
	return a
}

func accountsByID(accounts ...Account) map[uuid.UUID]Account {
	byID := make(map[uuid.UUID]Account, len(accounts))
	for _, a := range accounts {
		byID[a.ID] = a
	}
	return byID
}

func TestNewAccountValidates(t *testing.T) {
	cases := map[string]struct {
		name     string
		kind     AccountKind
		currency money.Currency
	}{
		"blank name":       {"   ", KindCustomer, money.COP},
		"unknown kind":     {"Seller", "escrow", money.COP},
		"missing currency": {"Seller", KindCustomer, money.Currency{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewAccount(tc.name, tc.kind, tc.currency)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestNewPostingRejectsWhatDoesNotBalance(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	usd, _ := money.New(500, money.USD)

	cases := map[string][]Leg{
		"single leg": {
			{a, Debit, cop(t, 500)},
		},
		"debits exceed credits": {
			{a, Debit, cop(t, 500)},
			{b, Credit, cop(t, 499)},
		},
		"two debits and no credit": {
			{a, Debit, cop(t, 500)},
			{b, Debit, cop(t, 500)},
		},
		"zero amount": {
			{a, Debit, cop(t, 0)},
			{b, Credit, cop(t, 0)},
		},
		"negative amount": {
			{a, Debit, cop(t, -500)},
			{b, Credit, cop(t, -500)},
		},
		"mixed currencies": {
			{a, Debit, cop(t, 500)},
			{b, Credit, usd},
		},
		"same account on both sides": {
			{a, Debit, cop(t, 500)},
			{a, Credit, cop(t, 500)},
		},
		"unknown direction": {
			{a, Debit, cop(t, 500)},
			{b, "sideways", cop(t, 500)},
		},
		"missing account": {
			{uuid.Nil, Debit, cop(t, 500)},
			{c, Credit, cop(t, 500)},
		},
	}
	for name, legs := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewPosting(KindTransfer, "", legs)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestNewPostingAcceptsSeveralLegsThatBalance(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	posting, err := NewPosting(KindSettlement, "order-1", []Leg{
		{a, Debit, cop(t, 10000)},
		{b, Credit, cop(t, 9700)},
		{c, Credit, cop(t, 300)},
	})
	if err != nil {
		t.Fatalf("NewPosting: %v", err)
	}
	if got := len(posting.Legs()); got != 3 {
		t.Fatalf("got %d legs, want 3", got)
	}
}

func TestAccountIDsAreSorted(t *testing.T) {
	for range 50 {
		a, b, c := uuid.New(), uuid.New(), uuid.New()
		posting, err := NewPosting(KindSettlement, "", []Leg{
			{a, Debit, cop(t, 2)},
			{b, Credit, cop(t, 1)},
			{c, Credit, cop(t, 1)},
		})
		if err != nil {
			t.Fatalf("NewPosting: %v", err)
		}
		ids := posting.AccountIDs()
		for i := 1; i < len(ids); i++ {
			if ids[i-1].String() >= ids[i].String() {
				t.Fatalf("ids out of order: %v", ids)
			}
		}
	}
}

func TestFingerprint(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	build := func(reference string, legs ...Leg) Posting {
		t.Helper()
		p, err := NewPosting(KindTransfer, reference, legs)
		if err != nil {
			t.Fatalf("NewPosting: %v", err)
		}
		return p
	}

	base := build("order-1", Leg{a, Debit, cop(t, 500)}, Leg{b, Credit, cop(t, 500)})
	reordered := build("order-1", Leg{b, Credit, cop(t, 500)}, Leg{a, Debit, cop(t, 500)})
	if base.Fingerprint() != reordered.Fingerprint() {
		t.Error("leg order changed the fingerprint")
	}

	different := map[string]Posting{
		"amount":    build("order-1", Leg{a, Debit, cop(t, 501)}, Leg{b, Credit, cop(t, 501)}),
		"reference": build("order-2", Leg{a, Debit, cop(t, 500)}, Leg{b, Credit, cop(t, 500)}),
		"direction": build("order-1", Leg{a, Credit, cop(t, 500)}, Leg{b, Debit, cop(t, 500)}),
	}
	for name, posting := range different {
		if posting.Fingerprint() == base.Fingerprint() {
			t.Errorf("changing the %s left the fingerprint unchanged", name)
		}
	}
}

func TestApplyMovesBalances(t *testing.T) {
	source := account(t, KindCustomer, 10000)
	destination := account(t, KindCustomer, 2500)
	posting, err := NewPosting(KindTransfer, "", []Leg{
		{source.ID, Debit, cop(t, 4000)},
		{destination.ID, Credit, cop(t, 4000)},
	})
	if err != nil {
		t.Fatalf("NewPosting: %v", err)
	}

	movements, err := posting.Apply(accountsByID(source, destination))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := movements[0].BalanceAfter.Minor(); got != 6000 {
		t.Errorf("source balance = %d, want 6000", got)
	}
	if got := movements[1].BalanceAfter.Minor(); got != 6500 {
		t.Errorf("destination balance = %d, want 6500", got)
	}
}

func TestApplyRefusesToOverdrawACustomer(t *testing.T) {
	source := account(t, KindCustomer, 3999)
	destination := account(t, KindCustomer, 0)
	posting, _ := NewPosting(KindTransfer, "", []Leg{
		{source.ID, Debit, cop(t, 4000)},
		{destination.ID, Credit, cop(t, 4000)},
	})

	_, err := posting.Apply(accountsByID(source, destination))
	if !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("got %v, want ErrInsufficientFunds", err)
	}
}

func TestApplyLetsASystemAccountGoNegative(t *testing.T) {
	bank := account(t, KindSystem, 0)
	wallet := account(t, KindCustomer, 0)
	posting, _ := NewPosting(KindTransfer, "", []Leg{
		{bank.ID, Debit, cop(t, 4000)},
		{wallet.ID, Credit, cop(t, 4000)},
	})

	movements, err := posting.Apply(accountsByID(bank, wallet))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := movements[0].BalanceAfter.Minor(); got != -4000 {
		t.Errorf("bank balance = %d, want -4000", got)
	}
}

func TestApplyRefusesAnAccountInAnotherCurrency(t *testing.T) {
	source := account(t, KindSystem, 0)
	destination := account(t, KindCustomer, 0)
	destination.Balance, _ = money.Zero(money.USD)
	posting, _ := NewPosting(KindTransfer, "", []Leg{
		{source.ID, Debit, cop(t, 4000)},
		{destination.ID, Credit, cop(t, 4000)},
	})

	_, err := posting.Apply(accountsByID(source, destination))
	if !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("got %v, want ErrCurrencyMismatch", err)
	}
}

func TestApplyRefusesAMissingAccount(t *testing.T) {
	source := account(t, KindSystem, 0)
	posting, _ := NewPosting(KindTransfer, "", []Leg{
		{source.ID, Debit, cop(t, 4000)},
		{uuid.New(), Credit, cop(t, 4000)},
	})

	_, err := posting.Apply(accountsByID(source))
	if !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("got %v, want ErrAccountNotFound", err)
	}
}

func TestSettlementGivesTheRemainderToTheFirstParty(t *testing.T) {
	source := uuid.New()
	parties := []Split{{uuid.New(), 1}, {uuid.New(), 1}, {uuid.New(), 1}}

	posting, err := NewSettlement(source, cop(t, 10000), parties, "order-1")
	if err != nil {
		t.Fatalf("NewSettlement: %v", err)
	}

	want := map[uuid.UUID]int64{
		source:               10000,
		parties[0].AccountID: 3334,
		parties[1].AccountID: 3333,
		parties[2].AccountID: 3333,
	}
	for _, leg := range posting.Legs() {
		if got := leg.Amount.Minor(); got != want[leg.AccountID] {
			t.Errorf("account %s: got %d, want %d", leg.AccountID, got, want[leg.AccountID])
		}
	}
}

func TestSettlementDropsSharesThatRoundToNothing(t *testing.T) {
	source := uuid.New()
	parties := []Split{{uuid.New(), 1}, {uuid.New(), 1}, {uuid.New(), 1}}

	posting, err := NewSettlement(source, cop(t, 2), parties, "")
	if err != nil {
		t.Fatalf("NewSettlement: %v", err)
	}
	if got := len(posting.Legs()); got != 3 {
		t.Fatalf("got %d legs, want the debit and two credits of one unit", got)
	}
}

func TestSettlementValidates(t *testing.T) {
	source, party := uuid.New(), uuid.New()
	const large = int64(1) << 40

	cases := map[string]struct {
		amount int64
		splits []Split
	}{
		"no splits":             {1000, nil},
		"zero weight":           {1000, []Split{{party, 0}}},
		"negative weight":       {1000, []Split{{party, -1}}},
		"zero amount":           {0, []Split{{party, 1}}},
		"party listed twice":    {1000, []Split{{party, 1}, {party, 1}}},
		"source pays itself":    {1000, []Split{{source, 1}}},
		"weights that overflow": {large, []Split{{party, large}, {uuid.New(), 1}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewSettlement(source, cop(t, tc.amount), tc.splits, "")
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestReversalSwapsEveryLeg(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	original := Transfer{
		ID:        uuid.New(),
		Kind:      KindTransfer,
		Reference: "order-1",
		Currency:  money.COP,
		Entries: []Entry{
			{AccountID: a, Direction: Debit, Amount: cop(t, 700)},
			{AccountID: b, Direction: Credit, Amount: cop(t, 700)},
		},
	}

	posting, err := original.Reversal()
	if err != nil {
		t.Fatalf("Reversal: %v", err)
	}
	if posting.Reverses() != original.ID {
		t.Errorf("Reverses = %s, want %s", posting.Reverses(), original.ID)
	}
	legs := posting.Legs()
	if legs[0].Direction != Credit || legs[1].Direction != Debit {
		t.Errorf("directions were not swapped: %+v", legs)
	}
}

func TestAReversalCannotBeReversed(t *testing.T) {
	_, err := Transfer{Kind: KindReversal}.Reversal()
	if !errors.Is(err, ErrNotReversible) {
		t.Fatalf("got %v, want ErrNotReversible", err)
	}
}

func TestIdempotencyKeyValidation(t *testing.T) {
	rejected := map[string]string{
		"empty":       "",
		"too long":    strings.Repeat("k", maxIdempotencyKeyLength+1),
		"has a space": "order 1",
		"non ASCII":   "pedido-ñ",
	}
	for name, key := range rejected {
		t.Run(name, func(t *testing.T) {
			if err := validateIdempotencyKey(key); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
	if err := validateIdempotencyKey("order-1:capture"); err != nil {
		t.Fatalf("valid key rejected: %v", err)
	}
}

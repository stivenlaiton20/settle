package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/money"
	"github.com/stivenlaiton20/settle/internal/pgtest"
	"github.com/stivenlaiton20/settle/internal/postgres"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	store *postgres.Store
	svc   *ledger.Service
	bank  ledger.Account
}

// newFixture returns a ledger on an empty database with one system account,
// the bank, which is where money enters from.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := pgtest.NewPool(t)
	store := postgres.NewStore(pool)
	f := &fixture{t: t, pool: pool, store: store, svc: ledger.NewService(store)}
	f.bank = f.open("Bank", ledger.KindSystem)
	return f
}

func (f *fixture) open(name string, kind ledger.AccountKind) ledger.Account {
	f.t.Helper()
	account, err := f.svc.OpenAccount(context.Background(), name, kind, money.COP)
	if err != nil {
		f.t.Fatalf("opening account %q: %v", name, err)
	}
	return account
}

// customer opens a customer account and funds it from the bank.
func (f *fixture) customer(name string, balance int64) ledger.Account {
	f.t.Helper()
	account := f.open(name, ledger.KindCustomer)
	if balance > 0 {
		f.transfer(uuid.NewString(), f.bank, account, balance)
	}
	return account
}

func (f *fixture) transfer(key string, from, to ledger.Account, amount int64) ledger.Result {
	f.t.Helper()
	result, err := f.tryTransfer(key, from, to, amount)
	if err != nil {
		f.t.Fatalf("transfer of %d: %v", amount, err)
	}
	return result
}

func (f *fixture) tryTransfer(key string, from, to ledger.Account, amount int64) (ledger.Result, error) {
	return f.svc.Transfer(context.Background(), ledger.TransferCommand{
		IdempotencyKey: key,
		Source:         from.ID,
		Destination:    to.ID,
		Amount:         cop(amount),
		Reference:      "test",
	})
}

func (f *fixture) balance(account ledger.Account) int64 {
	f.t.Helper()
	current, err := f.svc.Account(context.Background(), account.ID)
	if err != nil {
		f.t.Fatalf("reading account: %v", err)
	}
	return current.Balance.Minor()
}

func (f *fixture) count(query string, args ...any) int64 {
	f.t.Helper()
	var n int64
	if err := f.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func cop(minor int64) money.Money {
	m, err := money.New(minor, money.COP)
	if err != nil {
		panic(err)
	}
	return m
}

func TestTransferMovesMoneyAndRecordsBothSides(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)

	result := f.transfer("order-1", alice, bruno, 4_000)

	if got := f.balance(alice); got != 6_000 {
		t.Errorf("source balance = %d, want 6000", got)
	}
	if got := f.balance(bruno); got != 4_000 {
		t.Errorf("destination balance = %d, want 4000", got)
	}

	entries := result.Transfer.Entries
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	debit, credit := entries[0], entries[1]
	if debit.Direction != ledger.Debit || debit.AccountID != alice.ID || debit.BalanceAfter.Minor() != 6_000 {
		t.Errorf("unexpected debit entry: %+v", debit)
	}
	if credit.Direction != ledger.Credit || credit.AccountID != bruno.ID || credit.BalanceAfter.Minor() != 4_000 {
		t.Errorf("unexpected credit entry: %+v", credit)
	}
}

func TestRepeatingARequestReplaysTheFirstResult(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)

	first := f.transfer("order-1", alice, bruno, 4_000)
	second := f.transfer("order-1", alice, bruno, 4_000)

	if first.Replayed {
		t.Error("the first request was reported as a replay")
	}
	if !second.Replayed {
		t.Error("the second request was not reported as a replay")
	}
	if first.Transfer.ID != second.Transfer.ID {
		t.Errorf("replay returned transfer %s, want %s", second.Transfer.ID, first.Transfer.ID)
	}
	if got := f.balance(alice); got != 6_000 {
		t.Errorf("money moved twice: source balance = %d, want 6000", got)
	}
}

func TestReusingAKeyForADifferentRequestIsRefused(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)
	f.transfer("order-1", alice, bruno, 4_000)

	_, err := f.tryTransfer("order-1", alice, bruno, 4_001)

	if !errors.Is(err, ledger.ErrIdempotencyKeyReused) {
		t.Fatalf("got %v, want ErrIdempotencyKeyReused", err)
	}
	if got := f.balance(alice); got != 6_000 {
		t.Errorf("source balance = %d, want 6000", got)
	}
}

func TestARefusedTransferLeavesNoTraceAndItsKeyStaysUsable(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 1_000)
	bruno := f.customer("Bruno", 0)
	transfersBefore := f.count("SELECT count(*) FROM transfers")
	eventsBefore := f.count("SELECT count(*) FROM outbox")

	_, err := f.tryTransfer("order-1", alice, bruno, 4_000)
	if !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("got %v, want ErrInsufficientFunds", err)
	}
	if got := f.count("SELECT count(*) FROM transfers"); got != transfersBefore {
		t.Errorf("a refused transfer was recorded: %d transfers, want %d", got, transfersBefore)
	}
	if got := f.count("SELECT count(*) FROM outbox"); got != eventsBefore {
		t.Errorf("a refused transfer announced an event: %d events, want %d", got, eventsBefore)
	}

	f.transfer(uuid.NewString(), f.bank, alice, 3_000)
	result := f.transfer("order-1", alice, bruno, 4_000)
	if result.Replayed {
		t.Error("the retry was treated as a replay of the refused attempt")
	}
	if got := f.balance(bruno); got != 4_000 {
		t.Errorf("destination balance = %d, want 4000", got)
	}
}

func TestTransferToAnUnknownAccountIsRefused(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 1_000)

	_, err := f.tryTransfer("order-1", alice, ledger.Account{ID: uuid.New()}, 500)

	if !errors.Is(err, ledger.ErrAccountNotFound) {
		t.Fatalf("got %v, want ErrAccountNotFound", err)
	}
}

func TestConcurrentDuplicatesPostOnce(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)

	const attempts = 16
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		fresh   int
		replays int
	)
	for range attempts {
		wg.Go(func() {
			result, err := f.tryTransfer("order-1", alice, bruno, 4_000)
			if err != nil {
				t.Errorf("duplicate request failed: %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if result.Replayed {
				replays++
			} else {
				fresh++
			}
		})
	}
	wg.Wait()

	if fresh != 1 || replays != attempts-1 {
		t.Errorf("got %d fresh and %d replays, want 1 and %d", fresh, replays, attempts-1)
	}
	if got := f.balance(alice); got != 6_000 {
		t.Errorf("source balance = %d, want 6000", got)
	}
}

// Workers move random amounts between a handful of accounts in both
// directions at once, which is the pattern that deadlocks a ledger that
// locks accounts in request order and loses updates in one that does not
// lock at all.
func TestConcurrentTransfersConserveMoney(t *testing.T) {
	f := newFixture(t)

	const (
		accountCount = 6
		opening      = 50_000
		workers      = 12
		perWorker    = 40
	)
	accounts := make([]ledger.Account, accountCount)
	for i := range accounts {
		accounts[i] = f.customer(fmt.Sprintf("Account %d", i), opening)
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range perWorker {
				from := rand.IntN(accountCount)
				to := (from + 1 + rand.IntN(accountCount-1)) % accountCount
				amount := int64(1 + rand.IntN(30_000))

				_, err := f.tryTransfer(uuid.NewString(), accounts[from], accounts[to], amount)
				if err != nil && !errors.Is(err, ledger.ErrInsufficientFunds) {
					t.Errorf("transfer failed: %v", err)
				}
			}
		})
	}
	wg.Wait()

	var total int64
	for _, account := range accounts {
		balance := f.balance(account)
		if balance < 0 {
			t.Errorf("account %s was overdrawn: %d", account.Name, balance)
		}
		total += balance
	}
	if want := int64(accountCount * opening); total != want {
		t.Errorf("customer balances sum to %d, want %d", total, want)
	}

	if got := f.count("SELECT COALESCE(sum(balance), 0)::bigint FROM accounts"); got != 0 {
		t.Errorf("the ledger sums to %d, want 0", got)
	}

	drifted := f.count(`
		SELECT count(*)
		  FROM accounts a
		 WHERE a.balance <> COALESCE((
		           SELECT e.balance_after FROM entries e
		            WHERE e.account_id = a.id ORDER BY e.seq DESC LIMIT 1), 0)`)
	if drifted != 0 {
		t.Errorf("%d accounts disagree with their last entry", drifted)
	}
}

func TestSettlementDividesWithoutLosingAUnit(t *testing.T) {
	f := newFixture(t)
	buyer := f.customer("Buyer", 10_000)
	seller := f.open("Seller", ledger.KindCustomer)
	courier := f.open("Courier", ledger.KindCustomer)
	fees := f.open("Platform fees", ledger.KindSystem)

	result, err := f.svc.Settle(context.Background(), ledger.SettleCommand{
		IdempotencyKey: "order-1:settle",
		Source:         buyer.ID,
		Amount:         cop(10_000),
		Splits: []ledger.Split{
			{AccountID: seller.ID, Weight: 1},
			{AccountID: courier.ID, Weight: 1},
			{AccountID: fees.ID, Weight: 1},
		},
		Reference: "order-1",
	})
	if err != nil {
		t.Fatalf("Settle: %v", err)
	}

	if result.Transfer.Kind != ledger.KindSettlement {
		t.Errorf("kind = %s, want settlement", result.Transfer.Kind)
	}
	got := [...]int64{f.balance(buyer), f.balance(seller), f.balance(courier), f.balance(fees)}
	want := [...]int64{0, 3_334, 3_333, 3_333}
	if got != want {
		t.Errorf("balances = %v, want %v", got, want)
	}
}

func TestReversalRestoresBalancesAndHappensOnce(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)
	original := f.transfer("order-1", alice, bruno, 4_000)
	ctx := context.Background()

	reversal, err := f.svc.Reverse(ctx, ledger.ReverseCommand{
		IdempotencyKey: "order-1:refund",
		TransferID:     original.Transfer.ID,
	})
	if err != nil {
		t.Fatalf("Reverse: %v", err)
	}
	if reversal.Transfer.Reverses != original.Transfer.ID {
		t.Errorf("Reverses = %s, want %s", reversal.Transfer.Reverses, original.Transfer.ID)
	}
	if a, b := f.balance(alice), f.balance(bruno); a != 10_000 || b != 0 {
		t.Errorf("balances after reversal = %d and %d, want 10000 and 0", a, b)
	}

	replay, err := f.svc.Reverse(ctx, ledger.ReverseCommand{
		IdempotencyKey: "order-1:refund",
		TransferID:     original.Transfer.ID,
	})
	if err != nil || !replay.Replayed || replay.Transfer.ID != reversal.Transfer.ID {
		t.Errorf("repeating the reversal: replayed=%v id=%s err=%v", replay.Replayed, replay.Transfer.ID, err)
	}

	_, err = f.svc.Reverse(ctx, ledger.ReverseCommand{
		IdempotencyKey: "order-1:refund-again",
		TransferID:     original.Transfer.ID,
	})
	if !errors.Is(err, ledger.ErrAlreadyReversed) {
		t.Errorf("second reversal: got %v, want ErrAlreadyReversed", err)
	}

	_, err = f.svc.Reverse(ctx, ledger.ReverseCommand{
		IdempotencyKey: "order-1:undo-refund",
		TransferID:     reversal.Transfer.ID,
	})
	if !errors.Is(err, ledger.ErrNotReversible) {
		t.Errorf("reversing a reversal: got %v, want ErrNotReversible", err)
	}
}

func TestReversalIsRefusedWhenTheMoneyHasBeenSpent(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)
	carla := f.customer("Carla", 0)
	original := f.transfer("order-1", alice, bruno, 4_000)
	f.transfer("order-2", bruno, carla, 3_500)

	_, err := f.svc.Reverse(context.Background(), ledger.ReverseCommand{
		IdempotencyKey: "order-1:refund",
		TransferID:     original.Transfer.ID,
	})

	if !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("got %v, want ErrInsufficientFunds", err)
	}
}

func TestConcurrentReversalsOnlyOneWins(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 10_000)
	bruno := f.customer("Bruno", 0)
	original := f.transfer("order-1", alice, bruno, 4_000)

	const attempts = 8
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for i := range attempts {
		wg.Go(func() {
			_, err := f.svc.Reverse(context.Background(), ledger.ReverseCommand{
				IdempotencyKey: fmt.Sprintf("refund-%d", i),
				TransferID:     original.Transfer.ID,
			})
			switch {
			case err == nil:
				mu.Lock()
				wins++
				mu.Unlock()
			case !errors.Is(err, ledger.ErrAlreadyReversed):
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
	wg.Wait()

	if wins != 1 {
		t.Errorf("%d reversals succeeded, want 1", wins)
	}
	if got := f.balance(alice); got != 10_000 {
		t.Errorf("source balance = %d, want 10000", got)
	}
}

func TestStatementPagesNewestFirst(t *testing.T) {
	f := newFixture(t)
	alice := f.customer("Alice", 0)
	for i := range 5 {
		f.transfer(fmt.Sprintf("deposit-%d", i), f.bank, alice, int64(100*(i+1)))
	}
	ctx := context.Background()

	var (
		amounts []int64
		before  int64
		pages   int
	)
	for {
		page, err := f.svc.Statement(ctx, alice.ID, before, 2)
		if err != nil {
			t.Fatalf("Statement: %v", err)
		}
		pages++
		for _, entry := range page.Items {
			amounts = append(amounts, entry.Amount.Minor())
			before = entry.Seq
		}
		if !page.More {
			break
		}
	}
	if pages != 3 {
		t.Errorf("read %d pages, want 3", pages)
	}
	want := []int64{500, 400, 300, 200, 100}
	if fmt.Sprint(amounts) != fmt.Sprint(want) {
		t.Errorf("statement amounts = %v, want %v", amounts, want)
	}

	if _, err := f.svc.Statement(ctx, uuid.New(), 0, 2); !errors.Is(err, ledger.ErrAccountNotFound) {
		t.Errorf("statement of an unknown account: got %v, want ErrAccountNotFound", err)
	}
}

func TestAccountsPageInCreationOrder(t *testing.T) {
	f := newFixture(t)
	names := []string{"Bank"}
	for i := range 4 {
		name := fmt.Sprintf("Account %d", i)
		f.open(name, ledger.KindCustomer)
		names = append(names, name)
	}
	ctx := context.Background()

	var (
		listed []string
		after  uuid.UUID
	)
	for {
		page, err := f.svc.Accounts(ctx, after, 2)
		if err != nil {
			t.Fatalf("Accounts: %v", err)
		}
		for _, account := range page.Items {
			listed = append(listed, account.Name)
			after = account.ID
		}
		if !page.More {
			break
		}
	}

	if fmt.Sprint(listed) != fmt.Sprint(names) {
		t.Errorf("accounts = %v, want %v", listed, names)
	}
}

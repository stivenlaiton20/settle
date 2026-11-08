package money

import (
	"errors"
	"math"
	"math/rand"
	"testing"
)

func mustNew(t *testing.T, minor int64, c Currency) Money {
	t.Helper()
	m, err := New(minor, c)
	if err != nil {
		t.Fatalf("New(%d, %s): %v", minor, c, err)
	}
	return m
}

func TestNewRejectsMissingCurrency(t *testing.T) {
	if _, err := New(100, Currency{}); !errors.Is(err, ErrNoCurrency) {
		t.Fatalf("got %v, want ErrNoCurrency", err)
	}
}

func TestArithmetic(t *testing.T) {
	tests := []struct {
		name string
		op   func() (Money, error)
		want int64
		err  error
	}{
		{
			name: "add same currency",
			op:   func() (Money, error) { return mustNew(t, 150000, COP).Add(mustNew(t, 2550, COP)) },
			want: 152550,
		},
		{
			name: "add across currencies",
			op:   func() (Money, error) { return mustNew(t, 100, COP).Add(mustNew(t, 100, USD)) },
			err:  ErrCurrencyMismatch,
		},
		{
			name: "sub into negative",
			op:   func() (Money, error) { return mustNew(t, 1000, USD).Sub(mustNew(t, 2500, USD)) },
			want: -1500,
		},
		{
			name: "add overflows",
			op:   func() (Money, error) { return mustNew(t, math.MaxInt64, COP).Add(mustNew(t, 1, COP)) },
			err:  ErrOverflow,
		},
		{
			name: "add underflows",
			op:   func() (Money, error) { return mustNew(t, math.MinInt64, COP).Add(mustNew(t, -1, COP)) },
			err:  ErrOverflow,
		},
		{
			name: "mul scales",
			op:   func() (Money, error) { return mustNew(t, 2500, USD).Mul(4) },
			want: 10000,
		},
		{
			name: "mul overflows",
			op:   func() (Money, error) { return mustNew(t, math.MaxInt64/2+1, COP).Mul(2) },
			err:  ErrOverflow,
		},
		{
			name: "negating MinInt64 overflows",
			op:   func() (Money, error) { return mustNew(t, math.MinInt64, COP).Neg() },
			err:  ErrOverflow,
		},
		{
			name: "abs of negative",
			op:   func() (Money, error) { return mustNew(t, -4200, EUR).Abs() },
			want: 4200,
		},
		{
			name: "operand without currency",
			op:   func() (Money, error) { return mustNew(t, 100, COP).Add(Money{}) },
			err:  ErrNoCurrency,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.op()
			if tt.err != nil {
				if !errors.Is(err, tt.err) {
					t.Fatalf("got error %v, want %v", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Minor() != tt.want {
				t.Fatalf("got %d minor units, want %d", got.Minor(), tt.want)
			}
		})
	}
}

func TestCompareRefusesMixedCurrencies(t *testing.T) {
	if _, err := mustNew(t, 1, COP).Compare(mustNew(t, 1, USD)); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("got %v, want ErrCurrencyMismatch", err)
	}
}

func TestCompareOrders(t *testing.T) {
	low, high := mustNew(t, 100, USD), mustNew(t, 900, USD)
	for _, tt := range []struct {
		a, b Money
		want int
	}{
		{low, high, -1},
		{high, low, 1},
		{low, low, 0},
	} {
		got, err := tt.a.Compare(tt.b)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != tt.want {
			t.Fatalf("Compare(%s, %s) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestAllocate(t *testing.T) {
	tests := []struct {
		name   string
		minor  int64
		ratios []int64
		want   []int64
	}{
		{
			name:   "indivisible amount keeps every minor unit",
			minor:  1000,
			ratios: []int64{1, 1, 1},
			want:   []int64{334, 333, 333},
		},
		{
			name:   "uneven ratios",
			minor:  10000,
			ratios: []int64{70, 30},
			want:   []int64{7000, 3000},
		},
		{
			name:   "merchant fee split with a stubborn remainder",
			minor:  10001,
			ratios: []int64{1, 1, 1},
			want:   []int64{3334, 3334, 3333},
		},
		{
			name:   "negative amount distributes the remainder downwards",
			minor:  -1000,
			ratios: []int64{1, 1, 1},
			want:   []int64{-334, -333, -333},
		},
		{
			name:   "zero ratio receives nothing",
			minor:  500,
			ratios: []int64{1, 0, 1},
			want:   []int64{250, 0, 250},
		},
		{
			name:   "single part takes everything",
			minor:  777,
			ratios: []int64{5},
			want:   []int64{777},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parts, err := mustNew(t, tt.minor, COP).Allocate(tt.ratios)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(parts) != len(tt.want) {
				t.Fatalf("got %d parts, want %d", len(parts), len(tt.want))
			}
			var sum int64
			for i, p := range parts {
				if p.Minor() != tt.want[i] {
					t.Errorf("part %d = %d, want %d", i, p.Minor(), tt.want[i])
				}
				if p.Currency() != COP {
					t.Errorf("part %d lost its currency", i)
				}
				sum += p.Minor()
			}
			if sum != tt.minor {
				t.Fatalf("parts sum to %d, want %d: money was created or destroyed", sum, tt.minor)
			}
		})
	}
}

func TestAllocateRejectsBadRatios(t *testing.T) {
	for _, ratios := range [][]int64{nil, {}, {0, 0}, {2, -1}} {
		if _, err := mustNew(t, 100, COP).Allocate(ratios); !errors.Is(err, ErrBadRatios) {
			t.Errorf("Allocate(%v): got %v, want ErrBadRatios", ratios, err)
		}
	}
}

// The invariant that matters in a ledger: whatever the split, the parts add
// back up to the original. A rounding rule that quietly drops a minor unit
// shows up here long before it shows up in a reconciliation report.
func TestAllocateConservesTotal(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 2000; i++ {
		amount := rng.Int63n(2_000_000) - 1_000_000
		ratios := make([]int64, 1+rng.Intn(8))
		for j := range ratios {
			ratios[j] = rng.Int63n(100)
		}
		parts, err := mustNew(t, amount, COP).Allocate(ratios)
		if errors.Is(err, ErrBadRatios) {
			continue
		}
		if err != nil {
			t.Fatalf("amount=%d ratios=%v: %v", amount, ratios, err)
		}
		var sum int64
		for _, p := range parts {
			sum += p.Minor()
		}
		if sum != amount {
			t.Fatalf("amount=%d ratios=%v: parts sum to %d", amount, ratios, sum)
		}
	}
}

func TestString(t *testing.T) {
	tests := []struct {
		minor    int64
		currency Currency
		want     string
	}{
		{150000, COP, "1500.00 COP"},
		{-4200, USD, "-42.00 USD"},
		{5, EUR, "0.05 EUR"},
		{0, COP, "0.00 COP"},
		{42, CLP, "42 CLP"},
		{-42, CLP, "-42 CLP"},
		{math.MinInt64, USD, "-92233720368547758.08 USD"},
	}
	for _, tt := range tests {
		got := Money{minor: tt.minor, currency: tt.currency}.String()
		if got != tt.want {
			t.Errorf("got %q, want %q", got, tt.want)
		}
	}
	if got := (Money{}).String(); got != "<invalid money>" {
		t.Errorf("got %q for the zero value", got)
	}
}

func TestParseCurrency(t *testing.T) {
	c, err := ParseCurrency("COP")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Exponent() != 2 {
		t.Errorf("COP exponent = %d, want 2", c.Exponent())
	}
	if _, err := ParseCurrency("XYZ"); !errors.Is(err, ErrUnknownCurrency) {
		t.Errorf("got %v, want ErrUnknownCurrency", err)
	}
}

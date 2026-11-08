// Package money provides an exact monetary amount for use across the ledger.
//
// Three rules shape the design:
//
//   - Amounts are integer counts of the currency's minor unit. Binary floats
//     cannot represent 0.10 exactly, and a ledger that drifts by a cent per
//     thousand entries is a ledger nobody trusts.
//   - The currency travels inside the value. Adding COP to USD is a bug, and
//     the type refuses it rather than producing a number that looks plausible.
//   - Every operation that can lose or fabricate money returns an error.
//     Overflow is not theoretical: a Colombian marketplace settling in COP
//     reaches 10^15 minor units with ordinary volume.
package money

import (
	"errors"
	"fmt"
	"math"
	"strconv"
)

var (
	ErrUnknownCurrency  = errors.New("unknown currency")
	ErrNoCurrency       = errors.New("amount has no currency")
	ErrCurrencyMismatch = errors.New("currency mismatch")
	ErrOverflow         = errors.New("amount overflows int64")
	ErrBadRatios        = errors.New("ratios must be non-negative and not all zero")
)

// Money is an exact amount in a single currency, held as a count of minor
// units. The zero value carries no currency and is rejected by every
// operation; build amounts with New or Zero.
type Money struct {
	minor    int64
	currency Currency
}

// New builds an amount from a count of minor units: New(150000, COP) is
// 1500.00 COP, not 150000 COP.
func New(minor int64, c Currency) (Money, error) {
	if c.IsZero() {
		return Money{}, ErrNoCurrency
	}
	return Money{minor: minor, currency: c}, nil
}

// Zero is the additive identity for a currency, and the correct starting
// point when accumulating a total.
func Zero(c Currency) (Money, error) { return New(0, c) }

func (m Money) Minor() int64       { return m.minor }
func (m Money) Currency() Currency { return m.currency }
func (m Money) IsZero() bool       { return m.minor == 0 }
func (m Money) IsNegative() bool   { return m.minor < 0 }
func (m Money) IsPositive() bool   { return m.minor > 0 }

func (m Money) Add(other Money) (Money, error) {
	if err := m.compatible(other); err != nil {
		return Money{}, err
	}
	sum := m.minor + other.minor
	if addOverflows(m.minor, other.minor, sum) {
		return Money{}, fmt.Errorf("%w: %d + %d", ErrOverflow, m.minor, other.minor)
	}
	return Money{minor: sum, currency: m.currency}, nil
}

func (m Money) Sub(other Money) (Money, error) {
	neg, err := other.Neg()
	if err != nil {
		return Money{}, err
	}
	return m.Add(neg)
}

// Mul scales the amount by a whole factor. There is no division and no
// multiplication by a fraction on purpose: splitting money is Allocate's job,
// because only Allocate accounts for the remainder.
func (m Money) Mul(factor int64) (Money, error) {
	if m.currency.IsZero() {
		return Money{}, ErrNoCurrency
	}
	if mulOverflows(m.minor, factor) {
		return Money{}, fmt.Errorf("%w: %d * %d", ErrOverflow, m.minor, factor)
	}
	return Money{minor: m.minor * factor, currency: m.currency}, nil
}

func (m Money) Neg() (Money, error) {
	if m.currency.IsZero() {
		return Money{}, ErrNoCurrency
	}
	if m.minor == math.MinInt64 {
		return Money{}, fmt.Errorf("%w: negating %d", ErrOverflow, m.minor)
	}
	return Money{minor: -m.minor, currency: m.currency}, nil
}

func (m Money) Abs() (Money, error) {
	if m.minor < 0 {
		return m.Neg()
	}
	if m.currency.IsZero() {
		return Money{}, ErrNoCurrency
	}
	return m, nil
}

// Compare returns -1, 0 or 1. It errors rather than ordering amounts in
// different currencies, which would require an exchange rate the ledger
// does not have.
func (m Money) Compare(other Money) (int, error) {
	if err := m.compatible(other); err != nil {
		return 0, err
	}
	switch {
	case m.minor < other.minor:
		return -1, nil
	case m.minor > other.minor:
		return 1, nil
	default:
		return 0, nil
	}
}

func (m Money) Equal(other Money) bool {
	return m.currency == other.currency && m.minor == other.minor
}

// Allocate splits the amount across the given ratios so that the parts sum
// back to exactly the original. Integer division leaves a remainder of up to
// len(ratios)-1 minor units; those units are handed out one at a time from
// the first part onwards rather than being rounded away.
//
// Splitting 10.00 COP three ways yields 3.34, 3.33, 3.33 and not three
// amounts of 3.33 with a cent unaccounted for.
func (m Money) Allocate(ratios []int64) ([]Money, error) {
	if m.currency.IsZero() {
		return nil, ErrNoCurrency
	}
	if len(ratios) == 0 {
		return nil, ErrBadRatios
	}

	var total int64
	for _, r := range ratios {
		if r < 0 {
			return nil, fmt.Errorf("%w: found %d", ErrBadRatios, r)
		}
		sum := total + r
		if addOverflows(total, r, sum) {
			return nil, fmt.Errorf("%w: ratios sum past int64", ErrOverflow)
		}
		total = sum
	}
	if total == 0 {
		return nil, ErrBadRatios
	}

	parts := make([]Money, len(ratios))
	remainder := m.minor
	for i, r := range ratios {
		if mulOverflows(m.minor, r) {
			return nil, fmt.Errorf("%w: %d * %d", ErrOverflow, m.minor, r)
		}
		// Go truncates toward zero, so share keeps the sign of m.minor and
		// the remainder below never flips sign mid-loop.
		share := m.minor * r / total
		parts[i] = Money{minor: share, currency: m.currency}
		remainder -= share
	}

	step := int64(1)
	if remainder < 0 {
		step = -1
	}
	for i := 0; remainder != 0; i = (i + 1) % len(parts) {
		parts[i].minor += step
		remainder -= step
	}
	return parts, nil
}

// String renders the amount in major units with the currency's full
// precision: "1500.00 COP", "-42 CLP". It is for logs and debugging, not for
// display to an end user, which needs their locale.
func (m Money) String() string {
	if m.currency.IsZero() {
		return "<invalid money>"
	}
	exp := int(m.currency.Exponent())
	if exp == 0 {
		return strconv.FormatInt(m.minor, 10) + " " + m.currency.code
	}

	sign := ""
	n := m.minor
	if n < 0 {
		sign = "-"
		// Negating MinInt64 overflows, so work in unsigned space.
		digits := strconv.FormatUint(uint64(-(n+1))+1, 10)
		return sign + withPoint(digits, exp) + " " + m.currency.code
	}
	return withPoint(strconv.FormatInt(n, 10), exp) + " " + m.currency.code
}

func withPoint(digits string, exp int) string {
	for len(digits) <= exp {
		digits = "0" + digits
	}
	return digits[:len(digits)-exp] + "." + digits[len(digits)-exp:]
}

func (m Money) compatible(other Money) error {
	if m.currency.IsZero() || other.currency.IsZero() {
		return ErrNoCurrency
	}
	if m.currency != other.currency {
		return fmt.Errorf("%w: %s and %s", ErrCurrencyMismatch, m.currency, other.currency)
	}
	return nil
}

func addOverflows(a, b, sum int64) bool {
	return (a > 0 && b > 0 && sum < 0) || (a < 0 && b < 0 && sum > 0)
}

func mulOverflows(a, b int64) bool {
	if a == 0 || b == 0 {
		return false
	}
	if (a == -1 && b == math.MinInt64) || (b == -1 && a == math.MinInt64) {
		return true
	}
	return a*b/b != a
}

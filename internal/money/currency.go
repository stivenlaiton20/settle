package money

import "fmt"

// Currency is an ISO 4217 code together with the exponent that relates its
// minor unit to its major unit. The exponent is what makes 100 COP and
// 100 USD different quantities of minor units, so it travels with the code
// rather than living in a lookup at the call site.
type Currency struct {
	code     string
	exponent uint8
}

func (c Currency) Code() string { return c.code }

// Exponent is the number of decimal places the currency subdivides into:
// 2 for USD (cents), 0 for CLP (no subunit in practice).
func (c Currency) Exponent() uint8 { return c.exponent }

func (c Currency) IsZero() bool { return c.code == "" }

func (c Currency) String() string {
	if c.IsZero() {
		return "<no currency>"
	}
	return c.code
}

var (
	BRL = Currency{"BRL", 2}
	CLP = Currency{"CLP", 0}
	COP = Currency{"COP", 2}
	EUR = Currency{"EUR", 2}
	MXN = Currency{"MXN", 2}
	PEN = Currency{"PEN", 2}
	USD = Currency{"USD", 2}
)

var registry = map[string]Currency{
	BRL.code: BRL,
	CLP.code: CLP,
	COP.code: COP,
	EUR.code: EUR,
	MXN.code: MXN,
	PEN.code: PEN,
	USD.code: USD,
}

// ParseCurrency resolves an ISO 4217 code. It deliberately fails on unknown
// codes instead of defaulting to two decimals: a wrong exponent silently
// misstates every amount in that currency by a factor of 100.
func ParseCurrency(code string) (Currency, error) {
	c, ok := registry[code]
	if !ok {
		return Currency{}, fmt.Errorf("%w: %q", ErrUnknownCurrency, code)
	}
	return c, nil
}

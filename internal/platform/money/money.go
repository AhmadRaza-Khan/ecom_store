// Package money implements amounts as int64 minor units plus an ISO 4217 code.
// Floats are never used. Rounding is banker's rounding (half to even).
package money

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
)

var (
	ErrUnknownCurrency  = errors.New("money: unknown currency")
	ErrCurrencyMismatch = errors.New("money: currency mismatch")
	ErrOverflow         = errors.New("money: overflow")
	ErrInvalidAmount    = errors.New("money: invalid amount")
)

// exponents is the mandatory minor-unit table. Unknown currencies are rejected
// rather than guessed.
var exponents = map[Currency]int{
	// Gulf & region
	"QAR": 2, "AED": 2, "SAR": 2, "EGP": 2, "MAD": 2,
	"KWD": 3, "BHD": 3, "OMR": 3, "JOD": 3, "IQD": 3, "LYD": 3, "TND": 3,
	// Common
	"USD": 2, "EUR": 2, "GBP": 2, "INR": 2, "PKR": 2, "TRY": 2, "CAD": 2, "AUD": 2, "CHF": 2, "CNY": 2,
	"JPY": 0, "KRW": 0,
}

// Currency is an ISO 4217 alphabetic code.
type Currency string

func (c Currency) Exponent() (int, error) {
	e, ok := exponents[c]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrUnknownCurrency, string(c))
	}
	return e, nil
}

func (c Currency) Valid() bool {
	_, ok := exponents[c]
	return ok
}

// Money is an amount in minor units of Currency.
type Money struct {
	Amount   int64    `json:"amount"`
	Currency Currency `json:"currency"`
}

func New(amount int64, currency string) (Money, error) {
	c := Currency(currency)
	if !c.Valid() {
		return Money{}, fmt.Errorf("%w: %q", ErrUnknownCurrency, currency)
	}
	return Money{Amount: amount, Currency: c}, nil
}

func Zero(c Currency) Money { return Money{Currency: c} }

func (m Money) IsZero() bool     { return m.Amount == 0 }
func (m Money) IsNegative() bool { return m.Amount < 0 }

func (m Money) sameCurrency(o Money) error {
	if m.Currency != o.Currency {
		return fmt.Errorf("%w: %s vs %s", ErrCurrencyMismatch, m.Currency, o.Currency)
	}
	return nil
}

func (m Money) Add(o Money) (Money, error) {
	if err := m.sameCurrency(o); err != nil {
		return Money{}, err
	}
	s := m.Amount + o.Amount
	if (o.Amount > 0 && s < m.Amount) || (o.Amount < 0 && s > m.Amount) {
		return Money{}, ErrOverflow
	}
	return Money{Amount: s, Currency: m.Currency}, nil
}

func (m Money) Sub(o Money) (Money, error) {
	if o.Amount == math.MinInt64 {
		return Money{}, ErrOverflow
	}
	return m.Add(Money{Amount: -o.Amount, Currency: o.Currency})
}

func (m Money) Neg() (Money, error) {
	if m.Amount == math.MinInt64 {
		return Money{}, ErrOverflow
	}
	return Money{Amount: -m.Amount, Currency: m.Currency}, nil
}

// Cmp returns -1, 0 or +1. Currencies must match.
func (m Money) Cmp(o Money) (int, error) {
	if err := m.sameCurrency(o); err != nil {
		return 0, err
	}
	switch {
	case m.Amount < o.Amount:
		return -1, nil
	case m.Amount > o.Amount:
		return 1, nil
	}
	return 0, nil
}

// MulRatio returns m * num / den rounded half to even. Used for percentages
// (e.g. 15% = MulRatio(15, 100)) and tax rates (e.g. 5% VAT = MulRatio(500, 10000)).
func (m Money) MulRatio(num, den int64) (Money, error) {
	if den == 0 {
		return Money{}, fmt.Errorf("%w: zero denominator", ErrInvalidAmount)
	}
	n := new(big.Int).Mul(big.NewInt(m.Amount), big.NewInt(num))
	q, err := divRoundHalfEven(n, big.NewInt(den))
	if err != nil {
		return Money{}, err
	}
	return Money{Amount: q, Currency: m.Currency}, nil
}

func divRoundHalfEven(n, d *big.Int) (int64, error) {
	neg := (n.Sign() < 0) != (d.Sign() < 0)
	an := new(big.Int).Abs(n)
	ad := new(big.Int).Abs(d)
	q, r := new(big.Int).QuoRem(an, ad, new(big.Int))
	twice := new(big.Int).Lsh(r, 1)
	switch twice.Cmp(ad) {
	case 1:
		q.Add(q, big.NewInt(1))
	case 0:
		if q.Bit(0) == 1 {
			q.Add(q, big.NewInt(1))
		}
	}
	if neg {
		q.Neg(q)
	}
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// Allocate splits m across weights without losing minor units. Each share is the
// floor of its exact proportion; the leftover units go one at a time to the shares
// with the largest fractional remainder (earlier index wins ties). Negative amounts
// are allocated symmetrically.
func (m Money) Allocate(weights ...int64) ([]Money, error) {
	if len(weights) == 0 {
		return nil, fmt.Errorf("%w: no weights", ErrInvalidAmount)
	}
	total := new(big.Int)
	for _, w := range weights {
		if w < 0 {
			return nil, fmt.Errorf("%w: negative weight", ErrInvalidAmount)
		}
		total.Add(total, big.NewInt(w))
	}
	if total.Sign() == 0 {
		return nil, fmt.Errorf("%w: weights sum to zero", ErrInvalidAmount)
	}

	amount := new(big.Int).Abs(big.NewInt(m.Amount))
	type rem struct {
		idx int
		r   *big.Int
	}
	shares := make([]*big.Int, len(weights))
	rems := make([]rem, len(weights))
	allocated := new(big.Int)
	for i, w := range weights {
		q, r := new(big.Int).QuoRem(new(big.Int).Mul(amount, big.NewInt(w)), total, new(big.Int))
		shares[i] = q
		rems[i] = rem{idx: i, r: r}
		allocated.Add(allocated, q)
	}
	left := new(big.Int).Sub(amount, allocated).Int64() // < len(weights)
	sort.SliceStable(rems, func(a, b int) bool { return rems[a].r.Cmp(rems[b].r) > 0 })
	for i := int64(0); i < left; i++ {
		shares[rems[i].idx].Add(shares[rems[i].idx], big.NewInt(1))
	}

	out := make([]Money, len(weights))
	for i, s := range shares {
		v := s.Int64()
		if m.Amount < 0 {
			v = -v
		}
		out[i] = Money{Amount: v, Currency: m.Currency}
	}
	return out, nil
}

// Parse converts a decimal string such as "12.5" or "-0.125" into minor units.
// More fractional digits than the currency exponent is an error, never rounded.
func Parse(s string, currency string) (Money, error) {
	c := Currency(currency)
	exp, err := c.Exponent()
	if err != nil {
		return Money{}, err
	}
	s = strings.TrimSpace(s)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	intPart, frac, hasDot := strings.Cut(s, ".")
	if intPart == "" || (hasDot && frac == "") || len(frac) > exp || !allDigits(intPart) || !allDigits(frac) {
		return Money{}, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
	}
	frac += strings.Repeat("0", exp-len(frac))
	v, ok := new(big.Int).SetString(intPart+frac, 10)
	if !ok {
		return Money{}, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
	}
	if neg {
		v.Neg(v)
	}
	if !v.IsInt64() {
		return Money{}, ErrOverflow
	}
	return Money{Amount: v.Int64(), Currency: c}, nil
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Decimal renders the amount as a plain decimal string, e.g. "12.50", "-1.250", "1000".
func (m Money) Decimal() string {
	return m.format(FormatOptions{})
}

type FormatOptions struct {
	Grouping     bool // thousands separators
	ArabicDigits bool // Arabic-Indic digits with Arabic separators (٬ and ٫)
	WithCode     bool // append the ISO code, e.g. "12.50 QAR"
}

// Format renders the amount for display. Full locale-aware formatting
// (symbols, placement) lives in platform/i18n; this is the building block.
func (m Money) Format(o FormatOptions) string { return m.format(o) }

func (m Money) format(o FormatOptions) string {
	exp := exponents[m.Currency]
	abs := new(big.Int).Abs(big.NewInt(m.Amount)).String()
	if len(abs) <= exp {
		abs = strings.Repeat("0", exp-len(abs)+1) + abs
	}
	intPart, frac := abs[:len(abs)-exp], abs[len(abs)-exp:]

	groupSep, decSep := ",", "."
	if o.ArabicDigits {
		groupSep, decSep = "٬", "٫"
	}
	if o.Grouping && len(intPart) > 3 {
		var b strings.Builder
		pre := len(intPart) % 3
		if pre > 0 {
			b.WriteString(intPart[:pre])
		}
		for i := pre; i < len(intPart); i += 3 {
			if b.Len() > 0 {
				b.WriteString(groupSep)
			}
			b.WriteString(intPart[i : i+3])
		}
		intPart = b.String()
	}
	out := intPart
	if exp > 0 {
		out += decSep + frac
	}
	if m.Amount < 0 {
		out = "-" + out
	}
	if o.ArabicDigits {
		out = toArabicDigits(out)
	}
	if o.WithCode {
		out += " " + string(m.Currency)
	}
	return out
}

func toArabicDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune('٠' + (r - '0'))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (m Money) String() string { return m.Format(FormatOptions{WithCode: true}) }

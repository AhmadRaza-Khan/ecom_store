package money

import (
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

func qar(a int64) Money { return Money{Amount: a, Currency: "QAR"} }

func TestNew(t *testing.T) {
	_, err := New(100, "XXX")
	require.ErrorIs(t, err, ErrUnknownCurrency)
	m, err := New(100, "KWD")
	require.NoError(t, err)
	assert.Equal(t, Currency("KWD"), m.Currency)
}

func TestAddSub(t *testing.T) {
	s, err := qar(150).Add(qar(250))
	require.NoError(t, err)
	assert.Equal(t, qar(400), s)

	d, err := qar(150).Sub(qar(250))
	require.NoError(t, err)
	assert.Equal(t, qar(-100), d)

	_, err = qar(1).Add(Money{Amount: 1, Currency: "SAR"})
	require.ErrorIs(t, err, ErrCurrencyMismatch)

	_, err = qar(math.MaxInt64).Add(qar(1))
	require.ErrorIs(t, err, ErrOverflow)
	_, err = qar(math.MinInt64).Sub(qar(1))
	require.ErrorIs(t, err, ErrOverflow)
}

func TestMulRatioBankersRounding(t *testing.T) {
	tests := []struct {
		amount, num, den, want int64
	}{
		{1000, 15, 100, 150},    // 15%
		{25, 1, 10, 2},          // 2.5  -> 2 (even)
		{35, 1, 10, 4},          // 3.5  -> 4 (even)
		{-25, 1, 10, -2},        // -2.5 -> -2
		{-35, 1, 10, -4},        // -3.5 -> -4
		{26, 1, 10, 3},          // 2.6  -> 3
		{24, 1, 10, 2},          // 2.4  -> 2
		{1999, 500, 10000, 100}, // 5% VAT of 19.99 = 0.9995 -> 1.00
		{math.MaxInt64, 2, 2, math.MaxInt64},
	}
	for _, tt := range tests {
		got, err := qar(tt.amount).MulRatio(tt.num, tt.den)
		require.NoError(t, err)
		assert.Equal(t, tt.want, got.Amount, "%d*%d/%d", tt.amount, tt.num, tt.den)
	}
	_, err := qar(math.MaxInt64).MulRatio(2, 1)
	require.ErrorIs(t, err, ErrOverflow)
	_, err = qar(1).MulRatio(1, 0)
	require.ErrorIs(t, err, ErrInvalidAmount)
}

func TestAllocate(t *testing.T) {
	got, err := qar(100).Allocate(1, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []Money{qar(34), qar(33), qar(33)}, got)

	got, err = qar(-100).Allocate(1, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []Money{qar(-34), qar(-33), qar(-33)}, got)

	// Largest remainder wins: 10 * (1/6, 5/6) = 1.67, 8.33 -> 2, 8
	got, err = qar(10).Allocate(1, 5)
	require.NoError(t, err)
	assert.Equal(t, []Money{qar(2), qar(8)}, got)

	got, err = qar(5).Allocate(0, 1)
	require.NoError(t, err)
	assert.Equal(t, []Money{qar(0), qar(5)}, got)

	_, err = qar(5).Allocate(0, 0)
	require.ErrorIs(t, err, ErrInvalidAmount)
	_, err = qar(5).Allocate(-1, 2)
	require.ErrorIs(t, err, ErrInvalidAmount)
}

func TestAllocateProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		amount := rapid.Int64Range(-1e15, 1e15).Draw(t, "amount")
		weights := rapid.SliceOfN(rapid.Int64Range(0, 1e9), 1, 50).Draw(t, "weights")
		var total int64
		for _, w := range weights {
			total += w
		}
		if total == 0 {
			t.Skip("zero weights")
		}
		shares, err := qar(amount).Allocate(weights...)
		if err != nil {
			t.Fatal(err)
		}
		var sum int64
		for i, s := range shares {
			sum += s.Amount
			// each share within one minor unit of its exact proportion
			exact := new(big.Rat).SetFrac(
				new(big.Int).Mul(big.NewInt(amount), big.NewInt(weights[i])), big.NewInt(total))
			diff := new(big.Rat).Sub(new(big.Rat).SetInt64(s.Amount), exact)
			if diff.Abs(diff).Cmp(big.NewRat(1, 1)) >= 0 {
				t.Fatalf("share %d = %d too far from %s", i, s.Amount, exact.FloatString(4))
			}
		}
		if sum != amount {
			t.Fatalf("sum %d != amount %d", sum, amount)
		}
	})
}

func TestParse(t *testing.T) {
	tests := []struct {
		in, cur string
		want    int64
		err     error
	}{
		{"12.5", "QAR", 1250, nil},
		{"12", "QAR", 1200, nil},
		{"-0.125", "KWD", -125, nil},
		{"1000", "JPY", 1000, nil},
		{"12.345", "QAR", 0, ErrInvalidAmount},
		{"1.5", "JPY", 0, ErrInvalidAmount},
		{"abc", "QAR", 0, ErrInvalidAmount},
		{"1.", "QAR", 0, ErrInvalidAmount},
		{".5", "QAR", 0, ErrInvalidAmount},
		{"1e3", "QAR", 0, ErrInvalidAmount},
		{"1", "ZZZ", 0, ErrUnknownCurrency},
		{"99999999999999999999", "QAR", 0, ErrOverflow},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in, tt.cur)
		if tt.err != nil {
			assert.True(t, errors.Is(err, tt.err), "%q: got %v", tt.in, err)
			continue
		}
		require.NoError(t, err, tt.in)
		assert.Equal(t, tt.want, got.Amount, tt.in)
	}
}

func TestFormat(t *testing.T) {
	assert.Equal(t, "12.50", qar(1250).Decimal())
	assert.Equal(t, "0.05", qar(5).Decimal())
	assert.Equal(t, "-0.05", qar(-5).Decimal())
	assert.Equal(t, "1.250", Money{Amount: 1250, Currency: "KWD"}.Decimal())
	assert.Equal(t, "1250", Money{Amount: 1250, Currency: "JPY"}.Decimal())
	assert.Equal(t, "1,234,567.89 QAR", qar(123456789).Format(FormatOptions{Grouping: true, WithCode: true}))
	assert.Equal(t, "١٬٢٣٤٫٥٠", qar(123450).Format(FormatOptions{Grouping: true, ArabicDigits: true}))
	assert.Equal(t, "123.00", qar(12300).Format(FormatOptions{Grouping: true}))
}

func TestParseFormatRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		cur := rapid.SampledFrom([]string{"QAR", "KWD", "JPY"}).Draw(t, "cur")
		amount := rapid.Int64Range(-1e17, 1e17).Draw(t, "amount")
		m := Money{Amount: amount, Currency: Currency(cur)}
		back, err := Parse(m.Decimal(), cur)
		if err != nil {
			t.Fatal(err)
		}
		if back != m {
			t.Fatalf("round trip %v -> %q -> %v", m, m.Decimal(), back)
		}
	})
}

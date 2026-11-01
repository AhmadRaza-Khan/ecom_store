package billing

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"pgregory.net/rapid"
)

func day(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }

func TestQuoteNewSubscription(t *testing.T) {
	q := BuildQuote(QuoteInput{Now: day(1), PlanName: "Grow", PriceMinor: 17000, Currency: "QAR"})
	assert.Equal(t, int64(17000), q.TotalMinor)
	assert.Equal(t, int64(17000), q.RecurringMinor)
	assert.Len(t, q.Lines, 1)
}

func TestQuoteUpgradeIsProrated(t *testing.T) {
	// Basic (65) paid 1–31 Nov (30 days); upgrade to Advanced on day 16: 15 days unused.
	q := BuildQuote(QuoteInput{Now: day(16), PlanName: "Advanced", PriceMinor: 95000, Currency: "QAR",
		OldPlanName: "Basic", OldPriceMinor: 6500, OldPeriodStart: day(1), OldPeriodEnd: day(31), OldPaid: true})
	assert.Equal(t, int64(3250), q.ProrationMinor, "half of 65.00")
	assert.Equal(t, int64(95000-3250), q.TotalMinor)
	assert.Equal(t, int64(95000), q.RecurringMinor, "then the full price every month")
	assert.Zero(t, q.CreditLeftMinor)
}

func TestQuoteDowngradeKeepsLeftoverCredit(t *testing.T) {
	// Advanced (950) paid 1–31 Nov, moving to Basic (65) on day 2: 29/30 unused = 918.33.
	q := BuildQuote(QuoteInput{Now: day(2), PlanName: "Basic", PriceMinor: 6500, Currency: "QAR",
		OldPlanName: "Advanced", OldPriceMinor: 95000, OldPeriodStart: day(1), OldPeriodEnd: day(31), OldPaid: true})
	assert.Equal(t, int64(91833), q.ProrationMinor)
	assert.Equal(t, int64(MinChargeMinor), q.TotalMinor, "the gateway's minimum first payment")
	assert.Equal(t, int64(91833-(6500-MinChargeMinor)), q.CreditLeftMinor, "the rest stays as account credit")
}

func TestQuotePromoAndCredits(t *testing.T) {
	q := BuildQuote(QuoteInput{Now: day(1), PlanName: "Grow", PriceMinor: 17000, Currency: "QAR",
		PromoCode: "LAUNCH50", Promo: &PromoRules{PercentOff: 50}, CreditsMinor: 2000})
	assert.Equal(t, int64(8500), q.DiscountMinor)
	assert.Equal(t, int64(2000), q.CreditUsedMinor)
	assert.Equal(t, int64(17000-8500-2000), q.TotalMinor)
	assert.Equal(t, int64(17000), q.RecurringMinor, "a promo only lowers the first payment")
}

func TestQuoteTax(t *testing.T) {
	q := BuildQuote(QuoteInput{Now: day(1), PlanName: "Grow", PriceMinor: 17000, Currency: "QAR", TaxRateBP: 500})
	assert.Equal(t, int64(850), q.TaxMinor)
	assert.Equal(t, int64(17850), q.TotalMinor)
	assert.Equal(t, int64(17850), q.RecurringMinor)
}

// Whatever the inputs, a quote adds up, never charges below the minimum or
// above the plan (plus tax), and loses no unused time.
func TestQuoteProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		start := day(1)
		in := QuoteInput{Now: start.Add(time.Duration(rapid.Int64Range(0, 40*24).Draw(t, "hours")) * time.Hour), PlanName: "P",
			PriceMinor: rapid.Int64Range(MinChargeMinor, 2_000_000).Draw(t, "price"), Currency: "QAR",
			TaxRateBP: rapid.Int64Range(0, 2000).Draw(t, "tax"), CreditsMinor: rapid.Int64Range(0, 500_000).Draw(t, "credits"),
			OldPlanName: "O", OldPriceMinor: rapid.Int64Range(0, 2_000_000).Draw(t, "old"), OldPeriodStart: start, OldPeriodEnd: day(31),
			OldPaid: rapid.Bool().Draw(t, "paid")}
		if rapid.Bool().Draw(t, "promo") {
			in.PromoCode, in.Promo = "X", &PromoRules{PercentOff: rapid.IntRange(1, 100).Draw(t, "pct")}
		}
		q := BuildQuote(in)
		var sum int64
		for _, l := range q.Lines {
			sum += l.AmountMinor
		}
		if sum != q.TotalMinor {
			t.Fatalf("lines add to %d, total %d", sum, q.TotalMinor)
		}
		if q.TotalMinor != q.SubtotalMinor-q.DiscountMinor-q.CreditMinor+q.TaxMinor {
			t.Fatalf("total %d doesn't follow from its parts", q.TotalMinor)
		}
		if q.TotalMinor < min(MinChargeMinor, in.PriceMinor-q.DiscountMinor) || q.TotalMinor > q.RecurringMinor {
			t.Fatalf("total %d outside [min, recurring %d]", q.TotalMinor, q.RecurringMinor)
		}
		if q.CreditMinor-q.CreditUsedMinor+q.CreditLeftMinor != q.ProrationMinor {
			t.Fatalf("unused time lost: applied %d, left %d, of %d", q.CreditMinor-q.CreditUsedMinor, q.CreditLeftMinor, q.ProrationMinor)
		}
		if q.CreditUsedMinor > in.CreditsMinor {
			t.Fatalf("used %d credits of %d", q.CreditUsedMinor, in.CreditsMinor)
		}
	})
}

func TestMoneyConversions(t *testing.T) {
	assert.Equal(t, "65.00", MinorToDecimal(6500))
	assert.Equal(t, "0.05", MinorToDecimal(5))
	for in, want := range map[string]int64{"65": 6500, "65.5": 6550, "65.00": 6500, "65.000": 6500, "0.01": 1} {
		got, err := DecimalToMinor(in)
		assert.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := DecimalToMinor("1.005")
	assert.Error(t, err)
	assert.Equal(t, "1111", Last4("4111********1111"))
	assert.Equal(t, "Visa", CardBrand("Credit Card", "4111********1111"))
}

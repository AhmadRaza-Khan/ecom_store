package billing

import (
	"time"
)

// MinChargeMinor: the smallest first payment SkipCash takes (1.00). A first
// payment covered entirely by credit is charged this, and the rest of the
// credit stays on the account.
const MinChargeMinor = 100

// Line is one row of a platform invoice.
type Line struct {
	Description string `json:"description"`
	Kind        string `json:"kind"` // plan | discount | proration | credit | tax | manual
	Quantity    int64  `json:"quantity"`
	UnitMinor   int64  `json:"unit_minor"`
	AmountMinor int64  `json:"amount_minor"` // negative for discounts and credits
	// Ref: what the line is for, where the kind needs it (app: the partner app).
	Ref string `json:"ref,omitempty"`
}

// PromoRules mirror promo_codes.rules (managed in the ops console).
type PromoRules struct {
	PercentOff            int      `json:"percent_off,omitempty"`
	AmountOffMinor        int64    `json:"amount_off_minor,omitempty"`
	Currency              string   `json:"currency,omitempty"`
	Months                int      `json:"months,omitempty"`
	Plans                 []string `json:"plans,omitempty"`
	FirstSubscriptionOnly bool     `json:"first_subscription_only,omitempty"`
}

// QuoteInput is everything a plan checkout's price depends on.
type QuoteInput struct {
	Now          time.Time
	PlanName     string
	PriceMinor   int64
	Currency     string
	TaxRateBP    int64 // basis points (0 in Qatar today)
	PromoCode    string
	Promo        *PromoRules
	CreditsMinor int64 // account credits available
	// The plan being replaced, when it's paid for until OldPeriodEnd.
	OldPlanName    string
	OldPriceMinor  int64
	OldPeriodStart time.Time
	OldPeriodEnd   time.Time
	OldPaid        bool
}

// Quote is what a checkout charges now and every period after.
type Quote struct {
	Lines           []Line `json:"lines"`
	SubtotalMinor   int64  `json:"subtotal_minor"`
	DiscountMinor   int64  `json:"discount_minor"`
	CreditMinor     int64  `json:"credit_minor"` // proration and account credits applied now
	TaxMinor        int64  `json:"tax_minor"`
	TotalMinor      int64  `json:"total_minor"`       // charged now
	RecurringMinor  int64  `json:"recurring_minor"`   // charged every period after
	ProrationMinor  int64  `json:"proration_minor"`   // unused time of the old plan
	CreditUsedMinor int64  `json:"credit_used_minor"` // account credits used
	CreditLeftMinor int64  `json:"credit_left_minor"` // unused time that didn't fit: becomes account credit
	Currency        string `json:"currency"`
}

// Unused returns the value of the old plan's remaining time, rounded down
// to the minor unit: price × remaining / period.
func Unused(price int64, start, end, now time.Time) int64 {
	total, left := end.Sub(start), end.Sub(now)
	if price <= 0 || total <= 0 || left <= 0 {
		return 0
	}
	if left >= total {
		return price
	}
	return price * int64(left/time.Second) / int64(total/time.Second)
}

// tax rounds half up.
func tax(amount, bp int64) int64 {
	if bp <= 0 || amount <= 0 {
		return 0
	}
	return (amount*bp + 5000) / 10000
}

// BuildQuote prices a plan checkout: the plan, less a promo (first payment
// only: SkipCash charges a fixed amount every period after), less the
// unused time of the plan it replaces and account credits, plus tax.
func BuildQuote(in QuoteInput) Quote {
	q := Quote{Currency: in.Currency, SubtotalMinor: in.PriceMinor}
	q.Lines = append(q.Lines, Line{Description: in.PlanName + " plan", Kind: "plan", Quantity: 1, UnitMinor: in.PriceMinor, AmountMinor: in.PriceMinor})
	if p := in.Promo; p != nil {
		d := int64(0)
		switch {
		case p.PercentOff > 0:
			d = in.PriceMinor * int64(min(p.PercentOff, 100)) / 100
		case p.AmountOffMinor > 0 && (p.Currency == "" || p.Currency == in.Currency):
			d = p.AmountOffMinor
		}
		d = min(d, in.PriceMinor)
		if d > 0 {
			q.DiscountMinor = d
			q.Lines = append(q.Lines, Line{Description: "Promo code " + in.PromoCode, Kind: "discount", Quantity: 1, UnitMinor: -d, AmountMinor: -d})
		}
	}
	due := in.PriceMinor - q.DiscountMinor
	// Room for credit: the first payment can't go below the gateway's minimum.
	room := max(due-MinChargeMinor, 0)
	if in.OldPaid {
		q.ProrationMinor = Unused(in.OldPriceMinor, in.OldPeriodStart, in.OldPeriodEnd, in.Now)
	}
	if use := min(q.ProrationMinor, room); use > 0 {
		q.CreditMinor += use
		room -= use
		q.Lines = append(q.Lines, Line{Description: "Unused time on " + in.OldPlanName, Kind: "proration", Quantity: 1, UnitMinor: -use, AmountMinor: -use})
	}
	q.CreditLeftMinor = q.ProrationMinor - min(q.ProrationMinor, q.CreditMinor)
	if use := min(in.CreditsMinor, room); use > 0 {
		q.CreditMinor += use
		q.CreditUsedMinor = use
		q.Lines = append(q.Lines, Line{Description: "Account credit", Kind: "credit", Quantity: 1, UnitMinor: -use, AmountMinor: -use})
	}
	net := max(due-q.CreditMinor, 0)
	q.TaxMinor = tax(net, in.TaxRateBP)
	if q.TaxMinor > 0 {
		q.Lines = append(q.Lines, Line{Description: "Tax", Kind: "tax", Quantity: 1, UnitMinor: q.TaxMinor, AmountMinor: q.TaxMinor})
	}
	q.TotalMinor = net + q.TaxMinor
	q.RecurringMinor = in.PriceMinor + tax(in.PriceMinor, in.TaxRateBP)
	return q
}

// RenewalLines are a renewal invoice's rows (the plan at full price).
func RenewalLines(planName string, price, taxRateBP int64) ([]Line, int64, int64) {
	lines := []Line{{Description: planName + " plan", Kind: "plan", Quantity: 1, UnitMinor: price, AmountMinor: price}}
	t := tax(price, taxRateBP)
	if t > 0 {
		lines = append(lines, Line{Description: "Tax", Kind: "tax", Quantity: 1, UnitMinor: t, AmountMinor: t})
	}
	return lines, price, t
}

// NextPeriod is one billing interval after t.
func NextPeriod(t time.Time, interval string) time.Time {
	if interval == "year" {
		return t.AddDate(1, 0, 0)
	}
	return t.AddDate(0, 1, 0)
}

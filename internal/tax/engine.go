// Package tax calculates taxes on carts, checkouts and orders (specs 15 §1).
// The engine in this file is pure: the service loads the store's settings,
// registrations, overrides and the default rates, and the engine turns lines
// into tax lines. Modules 11 (checkout) and 13 (orders) store the results.
package tax

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/money"
)

// Rate is a tax rate in hundredths of a percent: 500 = 5%, 1500 = 15%.
type Rate int64

// ParseRate reads "0.05" / "0.0500" (a fraction, as stored in numeric(6,4)).
func ParseRate(s string) (Rate, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok || r.Sign() < 0 || r.Cmp(big.NewRat(1, 1)) >= 0 {
		return 0, fmt.Errorf("tax: rate must be a fraction from 0 to under 1, got %q", s)
	}
	r.Mul(r, big.NewRat(10000, 1))
	if !r.IsInt() {
		return 0, fmt.Errorf("tax: rate %q has more than 4 decimals", s)
	}
	return Rate(r.Num().Int64()), nil
}

// ParsePercent reads "5" / "15" / "2.5" (percent, as merchants type it).
func ParsePercent(s string) (Rate, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok || r.Sign() < 0 || r.Cmp(big.NewRat(100, 1)) >= 0 {
		return 0, fmt.Errorf("tax: percent must be from 0 to under 100, got %q", s)
	}
	r.Mul(r, big.NewRat(100, 1))
	if !r.IsInt() {
		return 0, fmt.Errorf("tax: percent %q has more than 2 decimals", s)
	}
	return Rate(r.Num().Int64()), nil
}

// Fraction renders the rate as stored: "0.0500".
func (r Rate) Fraction() string { return fmt.Sprintf("%d.%04d", r/10000, r%10000) }

// Percent renders the rate for people: "5", "2.5", "15".
func (r Rate) Percent() string {
	s := strconv.FormatInt(int64(r/100), 10)
	if f := r % 100; f != 0 {
		s += strings.TrimRight(fmt.Sprintf(".%02d", f), "0")
	}
	return s
}

// ---------- configuration (loaded by the service) ----------

type Settings struct {
	PricesIncludeTax    bool
	ChargeTaxOnShipping bool
	Rounding            string // per_line | per_invoice
}

// DefaultRate is the platform's rate for a country (or region) on the
// calculation date.
type DefaultRate struct {
	Country, Region string
	Rate            Rate
	Name            string            // English
	Names           map[string]string // translations, by language
}

// Override is a store rule (store_tax_overrides).
type Override struct {
	Scope           string // country | product | collection | shipping
	ScopeID         uuid.UUID
	Country, Region string
	Rate            Rate
	Name            string
}

// Config is everything the engine needs about a store.
type Config struct {
	Settings   Settings
	Collecting map[string]bool // country -> an active registration covers the date
	Defaults   []DefaultRate
	Overrides  []Override
}

// ---------- input and output ----------

// Line is one cart/order line. Amounts are minor units of Input.Currency, as
// listed (tax-inclusive when Settings.PricesIncludeTax).
type Line struct {
	Key           string      `json:"key"`
	ProductID     uuid.UUID   `json:"product_id"`
	CollectionIDs []uuid.UUID `json:"collection_ids,omitempty"`
	Quantity      int64       `json:"quantity"`
	UnitPrice     int64       `json:"unit_price"`
	Discount      int64       `json:"discount"` // line-level discounts, for the whole line
	Taxable       bool        `json:"taxable"`
	TaxCode       string      `json:"tax_code"` // "" | standard | zero_rated | exempt | reduced
}

type ShippingLine struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Amount   int64  `json:"amount"`
	Discount int64  `json:"discount"`
}

type Input struct {
	Currency       string         `json:"currency"`
	Country        string         `json:"country"` // destination (shipping address, or pickup location)
	Region         string         `json:"region"`
	Lines          []Line         `json:"lines"`
	Shipping       []ShippingLine `json:"shipping"`
	OrderDiscount  int64          `json:"order_discount"` // order-level discounts, spread over lines before tax
	CustomerExempt bool           `json:"customer_exempt"`
}

// TaxLine is one tax on one line (specs 15: stored on order and shipping lines).
type TaxLine struct {
	Title        string `json:"title"`
	Rate         string `json:"rate"`         // fraction, "0.0500"
	RatePercent  string `json:"rate_percent"` // "5"
	Amount       int64  `json:"amount"`
	Jurisdiction string `json:"jurisdiction"` // "AE", "SA-01"
	Source       string `json:"source"`       // default | override:<scope> | zero_rated
}

// Sources for lines that carry no tax.
const (
	NotCollecting  = "not_collecting"
	NotTaxable     = "not_taxable"
	Exempt         = "exempt"
	CustomerExempt = "customer_exempt"
	ShippingNotTax = "shipping_not_taxed"
)

type LineResult struct {
	Key      string    `json:"key"`
	Gross    int64     `json:"gross"`    // quantity × unit price
	Discount int64     `json:"discount"` // line + share of order discounts
	Net      int64     `json:"net"`      // what the customer pays for the line (excl. tax when prices exclude it)
	Tax      int64     `json:"tax"`
	TaxLines []TaxLine `json:"tax_lines"`
	NoTax    string    `json:"no_tax_reason,omitempty"`
}

type Result struct {
	Currency         string       `json:"currency"`
	PricesIncludeTax bool         `json:"prices_include_tax"`
	Collecting       bool         `json:"collecting"`
	Lines            []LineResult `json:"lines"`
	Shipping         []LineResult `json:"shipping"`
	Subtotal         int64        `json:"subtotal"` // lines after discounts
	ShippingTotal    int64        `json:"shipping_total"`
	Tax              int64        `json:"tax"`
	Total            int64        `json:"total"`
	Summary          []TaxLine    `json:"summary"` // per tax title and rate
}

// ---------- calculation ----------

type resolved struct {
	rate   Rate
	title  string
	source string
	region string
	none   string // a reason when no tax applies
}

func matchRegion(ruleRegion, region string) int {
	switch {
	case ruleRegion == "":
		return 1
	case strings.EqualFold(ruleRegion, region):
		return 2
	}
	return 0
}

// best picks the most specific override (region beats country) among those
// that match; ties go to the lower rate, then the earlier rule.
func (c Config) best(scope string, ids []uuid.UUID, country, region string) (Override, bool) {
	var out Override
	score := 0
	for _, o := range c.Overrides {
		if o.Scope != scope || o.Country != country {
			continue
		}
		if scope == "product" || scope == "collection" {
			if !slices.Contains(ids, o.ScopeID) {
				continue
			}
		}
		s := matchRegion(o.Region, region)
		if s == 0 {
			continue
		}
		if s > score || s == score && o.Rate < out.Rate {
			out, score = o, s
		}
	}
	return out, score > 0
}

// countryRate is the store's rate for the destination: its own country
// override, else the platform default.
func (c Config) countryRate(country, region string) (resolved, bool) {
	if o, ok := c.best("country", nil, country, region); ok {
		return resolved{rate: o.Rate, title: orVAT(o.Name), source: "override:country", region: o.Region}, true
	}
	score := 0
	var out DefaultRate
	for _, d := range c.Defaults {
		if d.Country != country {
			continue
		}
		if s := matchRegion(d.Region, region); s > score {
			out, score = d, s
		}
	}
	if score == 0 {
		return resolved{}, false
	}
	return resolved{rate: out.Rate, title: out.Name, source: "default", region: out.Region}, true
}

// orVAT names a tax "VAT" unless the store gave it a name.
func orVAT(name string) string {
	if name != "" {
		return name
	}
	return "VAT"
}

func (c Config) resolveLine(l Line, in Input) resolved {
	switch {
	case !c.Collecting[in.Country]:
		return resolved{none: NotCollecting}
	case in.CustomerExempt:
		return resolved{none: CustomerExempt}
	case !l.Taxable:
		return resolved{none: NotTaxable}
	}
	switch strings.ToLower(l.TaxCode) {
	case "exempt":
		return resolved{none: Exempt}
	case "zero_rated":
		base, _ := c.countryRate(in.Country, in.Region)
		return resolved{rate: 0, title: orVAT(base.title), source: "zero_rated"}
	}
	if o, ok := c.best("product", []uuid.UUID{l.ProductID}, in.Country, in.Region); ok {
		return resolved{rate: o.Rate, title: orVAT(o.Name), source: "override:product", region: o.Region}
	}
	if o, ok := c.best("collection", l.CollectionIDs, in.Country, in.Region); ok {
		return resolved{rate: o.Rate, title: orVAT(o.Name), source: "override:collection", region: o.Region}
	}
	if r, ok := c.countryRate(in.Country, in.Region); ok {
		return r
	}
	return resolved{none: NotCollecting} // no rate known for the country
}

func (c Config) resolveShipping(in Input) resolved {
	switch {
	case !c.Collecting[in.Country]:
		return resolved{none: NotCollecting}
	case in.CustomerExempt:
		return resolved{none: CustomerExempt}
	case !c.Settings.ChargeTaxOnShipping:
		return resolved{none: ShippingNotTax}
	}
	if o, ok := c.best("shipping", nil, in.Country, in.Region); ok {
		return resolved{rate: o.Rate, title: orVAT(o.Name), source: "override:shipping", region: o.Region}
	}
	if r, ok := c.countryRate(in.Country, in.Region); ok {
		return r
	}
	return resolved{none: NotCollecting}
}

// exactTax is the unrounded tax on base at rate r.
func exactTax(base int64, r Rate, inclusive bool) *big.Rat {
	if inclusive { // tax = base × r / (1 + r)
		return big.NewRat(base*int64(r), 10000+int64(r))
	}
	return big.NewRat(base*int64(r), 10000) // tax = base × r
}

// roundHalfUp rounds to whole minor units, halves away from zero (how GCC
// tax authorities round VAT to the fils/halala).
func roundHalfUp(x *big.Rat) int64 {
	num, den := new(big.Int).Set(x.Num()), x.Denom()
	neg := num.Sign() < 0
	num.Abs(num)
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	if r.Lsh(r, 1).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	return q.Int64()
}

type taxed struct {
	res   *LineResult
	r     resolved
	base  int64
	exact *big.Rat
}

// Calculate computes taxes for one cart/order. It never fails on business
// conditions (unknown country = no tax); errors are for invalid input.
func (c Config) Calculate(in Input) (Result, error) {
	in.Country = strings.ToUpper(in.Country)
	if _, err := money.Currency(in.Currency).Exponent(); err != nil {
		return Result{}, err
	}
	out := Result{Currency: in.Currency, PricesIncludeTax: c.Settings.PricesIncludeTax, Collecting: c.Collecting[in.Country],
		Lines: make([]LineResult, len(in.Lines)), Shipping: make([]LineResult, len(in.Shipping)), Summary: []TaxLine{}}

	// 1. Line amounts after line discounts; order discounts spread pro rata
	//    (largest remainder, no lost minor units) BEFORE tax.
	weights := make([]int64, len(in.Lines))
	var linesTotal int64
	for i, l := range in.Lines {
		if l.Quantity < 0 || l.UnitPrice < 0 || l.Discount < 0 {
			return Result{}, fmt.Errorf("tax: line %d: negative amounts", i)
		}
		gross := l.Quantity * l.UnitPrice
		after := max(gross-l.Discount, 0)
		out.Lines[i] = LineResult{Key: l.Key, Gross: gross, Discount: gross - after, TaxLines: []TaxLine{}}
		weights[i] = after
		linesTotal += after
	}
	if in.OrderDiscount < 0 {
		return Result{}, fmt.Errorf("tax: negative order discount")
	}
	if d := min(in.OrderDiscount, linesTotal); d > 0 {
		shares, err := money.Money{Amount: d, Currency: money.Currency(in.Currency)}.Allocate(weights...)
		if err != nil {
			return Result{}, err
		}
		for i := range out.Lines {
			out.Lines[i].Discount += shares[i].Amount
		}
	}

	// 2. Resolve rates and exact (unrounded) taxes.
	inclusive := c.Settings.PricesIncludeTax
	var all []taxed
	for i, l := range in.Lines {
		res := &out.Lines[i]
		res.Net = res.Gross - res.Discount
		all = append(all, taxed{res: res, r: c.resolveLine(l, in), base: res.Net})
	}
	for i, s := range in.Shipping {
		if s.Amount < 0 || s.Discount < 0 {
			return Result{}, fmt.Errorf("tax: shipping %d: negative amounts", i)
		}
		net := max(s.Amount-s.Discount, 0)
		out.Shipping[i] = LineResult{Key: s.Key, Gross: s.Amount, Discount: s.Amount - net, Net: net, TaxLines: []TaxLine{}}
		all = append(all, taxed{res: &out.Shipping[i], r: c.resolveShipping(in), base: net})
	}
	for i := range all {
		if all[i].r.none == "" {
			all[i].exact = exactTax(all[i].base, all[i].r.rate, inclusive)
		}
	}

	// 3. Round: per line, or once per tax (title + rate) with the rounding
	//    difference spread over lines so lines always add up to the total.
	amounts := make([]int64, len(all))
	if c.Settings.Rounding == "per_invoice" {
		groups := map[string][]int{}
		var order []string
		for i, t := range all {
			if t.exact == nil {
				continue
			}
			k := t.r.title + "|" + t.r.rate.Fraction()
			if _, ok := groups[k]; !ok {
				order = append(order, k)
			}
			groups[k] = append(groups[k], i)
		}
		for _, k := range order {
			idx := groups[k]
			sum := new(big.Rat)
			for _, i := range idx {
				sum.Add(sum, all[i].exact)
			}
			total := roundHalfUp(sum)
			// floor each line, then hand out the remaining units by largest fraction
			type frac struct {
				i int
				f *big.Rat
			}
			var fr []frac
			var floored int64
			for _, i := range idx {
				fl := new(big.Int).Quo(all[i].exact.Num(), all[i].exact.Denom())
				amounts[i] = fl.Int64()
				floored += amounts[i]
				fr = append(fr, frac{i, new(big.Rat).Sub(all[i].exact, new(big.Rat).SetInt(fl))})
			}
			slices.SortStableFunc(fr, func(a, b frac) int { return b.f.Cmp(a.f) })
			for j := int64(0); j < total-floored && int(j) < len(fr); j++ {
				amounts[fr[j].i]++
			}
		}
	} else {
		for i, t := range all {
			if t.exact != nil {
				amounts[i] = roundHalfUp(t.exact)
			}
		}
	}

	// 4. Tax lines, totals and the summary per tax.
	summary := map[string]*TaxLine{}
	var keys []string
	for i, t := range all {
		if t.r.none != "" {
			t.res.NoTax = t.r.none
			continue
		}
		jur := in.Country
		if t.r.region != "" {
			jur += "-" + strings.ToUpper(t.r.region)
		}
		tl := TaxLine{Title: t.r.title, Rate: t.r.rate.Fraction(), RatePercent: t.r.rate.Percent(), Amount: amounts[i],
			Jurisdiction: jur, Source: t.r.source}
		t.res.TaxLines = append(t.res.TaxLines, tl)
		t.res.Tax = amounts[i]
		out.Tax += amounts[i]
		k := tl.Title + "|" + tl.Rate + "|" + jur
		if s, ok := summary[k]; ok {
			s.Amount += tl.Amount
		} else {
			cp := tl
			cp.Source = ""
			summary[k] = &cp
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		out.Summary = append(out.Summary, *summary[k])
	}
	for _, l := range out.Lines {
		out.Subtotal += l.Net
	}
	for _, s := range out.Shipping {
		out.ShippingTotal += s.Net
	}
	out.Total = out.Subtotal + out.ShippingTotal
	if !inclusive {
		out.Total += out.Tax
	}
	return out, nil
}

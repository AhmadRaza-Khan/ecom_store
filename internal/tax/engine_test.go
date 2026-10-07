package tax

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var gcc = []DefaultRate{
	{Country: "AE", Rate: 500, Name: "VAT"}, {Country: "SA", Rate: 1500, Name: "VAT"}, {Country: "BH", Rate: 1000, Name: "VAT"},
	{Country: "QA", Rate: 0, Name: "VAT"}, {Country: "KW", Rate: 0, Name: "VAT"},
}

func cfg(inclusive bool, rounding string, collecting ...string) Config {
	c := Config{Settings: Settings{PricesIncludeTax: inclusive, ChargeTaxOnShipping: true, Rounding: rounding},
		Collecting: map[string]bool{}, Defaults: gcc}
	for _, k := range collecting {
		c.Collecting[k] = true
	}
	return c
}

func line(price, qty int64) Line {
	return Line{Quantity: qty, UnitPrice: price, Taxable: true, ProductID: uuid.New()}
}

func taxes(r Result) []int64 {
	out := []int64{}
	for _, l := range r.Lines {
		out = append(out, l.Tax)
	}
	return out
}

func TestRates(t *testing.T) {
	r, err := ParseRate("0.0500")
	require.NoError(t, err)
	assert.Equal(t, Rate(500), r)
	assert.Equal(t, "5", r.Percent())
	p, err := ParsePercent("2.5")
	require.NoError(t, err)
	assert.Equal(t, "0.0250", p.Fraction())
	assert.Equal(t, "2.5", p.Percent())
	for _, bad := range []string{"1", "-0.1", "0.00001", "x"} {
		_, err := ParseRate(bad)
		assert.Error(t, err, bad)
	}
	_, err = ParsePercent("100")
	assert.Error(t, err)
}

func TestTaxMath(t *testing.T) {
	for _, c := range []struct {
		name  string
		cfg   Config
		in    Input
		taxes []int64
		total int64
		tax   int64
	}{
		{"UAE inclusive 5%", cfg(true, "per_line", "AE"),
			Input{Currency: "AED", Country: "AE", Lines: []Line{line(10500, 1)}}, []int64{500}, 10500, 500},
		{"KSA inclusive 15%", cfg(true, "per_line", "SA"),
			Input{Currency: "SAR", Country: "SA", Lines: []Line{line(5750, 2)}}, []int64{1500}, 11500, 1500},
		{"exclusive adds tax on top", cfg(false, "per_line", "SA"),
			Input{Currency: "SAR", Country: "SA", Lines: []Line{line(3333, 3)}}, []int64{1500}, 9999 + 1500, 1500},
		{"half rounds up (half-even would give 0)", cfg(false, "per_line", "AE"),
			Input{Currency: "AED", Country: "AE", Lines: []Line{line(10, 1)}}, []int64{1}, 11, 1},
		{"order discount spread before tax", cfg(true, "per_line", "AE"),
			Input{Currency: "AED", Country: "AE", Lines: []Line{line(10000, 1), line(5000, 1)}, OrderDiscount: 3000},
			[]int64{381, 190}, 12000, 571},
		{"per-line rounding: three 1.00 lines", cfg(true, "per_line", "AE"),
			Input{Currency: "AED", Country: "AE", Lines: []Line{line(100, 1), line(100, 1), line(100, 1)}}, []int64{5, 5, 5}, 300, 15},
		{"per-invoice rounding rounds once", cfg(true, "per_invoice", "AE"),
			Input{Currency: "AED", Country: "AE", Lines: []Line{line(100, 1), line(100, 1), line(100, 1)}}, []int64{5, 5, 4}, 300, 14},
		{"line discount", cfg(true, "per_line", "AE"),
			Input{Currency: "AED", Country: "AE", Lines: []Line{{Quantity: 2, UnitPrice: 5250, Discount: 5250, Taxable: true}}}, []int64{250}, 5250, 250},
		{"discount larger than the line is capped", cfg(true, "per_line", "AE"),
			Input{Currency: "AED", Country: "AE", Lines: []Line{line(1000, 1)}, OrderDiscount: 5000}, []int64{0}, 0, 0},
		{"not registered in the destination: no tax", cfg(true, "per_line", "AE"),
			Input{Currency: "AED", Country: "SA", Lines: []Line{line(10000, 1)}}, []int64{0}, 10000, 0},
		{"Kuwait dinar has 3 decimals", cfg(false, "per_line", "BH"),
			Input{Currency: "KWD", Country: "BH", Lines: []Line{line(1235, 1)}}, []int64{124}, 1359, 124},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := c.cfg.Calculate(c.in)
			require.NoError(t, err)
			assert.Equal(t, c.taxes, taxes(r), "line taxes")
			assert.Equal(t, c.tax, r.Tax, "total tax")
			assert.Equal(t, c.total, r.Total, "total")
			var sum int64
			for _, s := range r.Summary {
				sum += s.Amount
			}
			assert.Equal(t, r.Tax, sum, "summary adds up")
		})
	}
}

func TestShipping(t *testing.T) {
	c := cfg(true, "per_line", "AE")
	in := Input{Currency: "AED", Country: "AE", Lines: []Line{line(10500, 1)}, Shipping: []ShippingLine{{Key: "std", Amount: 1500}}}
	r, err := c.Calculate(in)
	require.NoError(t, err)
	assert.Equal(t, int64(71), r.Shipping[0].Tax, "15.00 incl. 5%")
	assert.Equal(t, int64(571), r.Tax)
	assert.Equal(t, int64(12000), r.Total)

	c.Settings.ChargeTaxOnShipping = false
	r, _ = c.Calculate(in)
	assert.Zero(t, r.Shipping[0].Tax)
	assert.Equal(t, ShippingNotTax, r.Shipping[0].NoTax)

	c.Settings.ChargeTaxOnShipping = true
	c.Overrides = []Override{{Scope: "shipping", Country: "AE", Rate: 0, Name: "VAT"}}
	r, _ = c.Calculate(in)
	assert.Zero(t, r.Shipping[0].Tax)
	assert.Equal(t, "override:shipping", r.Shipping[0].TaxLines[0].Source)

	in.Shipping[0].Discount = 1500 // free shipping discount
	r, _ = c.Calculate(in)
	assert.Zero(t, r.ShippingTotal)
}

func TestOverridesAndExemptions(t *testing.T) {
	coll := uuid.New()
	c := cfg(false, "per_line", "SA")
	p1, p2, p3 := line(10000, 1), line(10000, 1), line(10000, 1)
	p2.CollectionIDs = []uuid.UUID{coll}
	c.Overrides = []Override{
		{Scope: "product", ScopeID: p1.ProductID, Country: "SA", Rate: 500, Name: "Reduced VAT"},
		{Scope: "collection", ScopeID: coll, Country: "SA", Rate: 0},
		{Scope: "product", ScopeID: p3.ProductID, Country: "AE", Rate: 0}, // other country: ignored
	}
	r, err := c.Calculate(Input{Currency: "SAR", Country: "SA", Lines: []Line{p1, p2, p3}})
	require.NoError(t, err)
	assert.Equal(t, []int64{500, 0, 1500}, taxes(r))
	assert.Equal(t, "override:product", r.Lines[0].TaxLines[0].Source)
	assert.Equal(t, "Reduced VAT", r.Lines[0].TaxLines[0].Title)
	assert.Equal(t, "override:collection", r.Lines[1].TaxLines[0].Source)
	assert.Equal(t, "default", r.Lines[2].TaxLines[0].Source)
	require.Len(t, r.Summary, 3, "one summary row per rate")

	// Product codes and flags.
	zero, exempt, untaxed := line(10000, 1), line(10000, 1), line(10000, 1)
	zero.TaxCode, exempt.TaxCode, untaxed.Taxable = "zero_rated", "exempt", false
	r, _ = c.Calculate(Input{Currency: "SAR", Country: "SA", Lines: []Line{zero, exempt, untaxed}})
	assert.Equal(t, []int64{0, 0, 0}, taxes(r))
	require.Len(t, r.Lines[0].TaxLines, 1, "zero-rated still shows a 0% line")
	assert.Equal(t, "0", r.Lines[0].TaxLines[0].RatePercent)
	assert.Equal(t, Exempt, r.Lines[1].NoTax)
	assert.Equal(t, NotTaxable, r.Lines[2].NoTax)

	r, _ = c.Calculate(Input{Currency: "SAR", Country: "SA", Lines: []Line{line(10000, 1)}, CustomerExempt: true})
	assert.Zero(t, r.Tax)
	assert.Equal(t, CustomerExempt, r.Lines[0].NoTax)

	// A store's own country rate and a regional rule.
	c.Overrides = []Override{{Scope: "country", Country: "SA", Rate: 1000}, {Scope: "country", Country: "SA", Region: "01", Rate: 700}}
	r, _ = c.Calculate(Input{Currency: "SAR", Country: "SA", Region: "01", Lines: []Line{line(10000, 1)}})
	assert.Equal(t, int64(700), r.Tax)
	assert.Equal(t, "SA-01", r.Lines[0].TaxLines[0].Jurisdiction)
	r, _ = c.Calculate(Input{Currency: "SAR", Country: "SA", Region: "02", Lines: []Line{line(10000, 1)}})
	assert.Equal(t, int64(1000), r.Tax)
}

func TestInvalidInput(t *testing.T) {
	c := cfg(true, "per_line", "AE")
	_, err := c.Calculate(Input{Currency: "XXX", Country: "AE"})
	assert.Error(t, err)
	_, err = c.Calculate(Input{Currency: "AED", Country: "AE", Lines: []Line{{Quantity: 1, UnitPrice: -1}}})
	assert.Error(t, err)
}

package tax

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

// Properties of the tax engine (specs 37 §1): whatever the cart, rates and
// settings, tax is never negative, every minor unit is accounted for, and a
// country the store doesn't collect in is never charged.
func TestTaxProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inclusive := rapid.Bool().Draw(t, "inclusive")
		rounding := rapid.SampledFrom([]string{"per_line", "per_invoice"}).Draw(t, "rounding")
		country := rapid.SampledFrom([]string{"AE", "SA", "BH", "QA", "KW", "OM"}).Draw(t, "country")
		collecting := rapid.Bool().Draw(t, "collecting")
		c := cfg(inclusive, rounding)
		c.Settings.ChargeTaxOnShipping = rapid.Bool().Draw(t, "tax_shipping")
		if collecting {
			c.Collecting[country] = true
		}
		in := Input{Currency: "QAR", Country: country, CustomerExempt: rapid.Bool().Draw(t, "exempt")}
		var gross int64
		for i := range rapid.IntRange(1, 6).Draw(t, "lines") {
			l := Line{ProductID: uuid.New(), Quantity: rapid.Int64Range(1, 20).Draw(t, "qty"),
				UnitPrice: rapid.Int64Range(0, 500000).Draw(t, "price"), Taxable: rapid.Bool().Draw(t, "taxable"),
				TaxCode: rapid.SampledFrom([]string{"", "standard", "zero_rated", "exempt"}).Draw(t, "code")}
			l.Discount = rapid.Int64Range(0, l.Quantity*l.UnitPrice).Draw(t, "discount")
			l.Key = string(rune('a' + i))
			gross += l.Quantity*l.UnitPrice - l.Discount
			in.Lines = append(in.Lines, l)
		}
		in.OrderDiscount = rapid.Int64Range(0, gross).Draw(t, "order_discount")
		ship := rapid.Int64Range(0, 10000).Draw(t, "shipping")
		in.Shipping = []ShippingLine{{Key: "s", Title: "Standard", Amount: ship, Discount: rapid.Int64Range(0, ship).Draw(t, "ship_discount")}}

		r, err := c.Calculate(in)
		require.NoError(t, err)

		var lineTax, net int64
		for _, l := range append(append([]LineResult{}, r.Lines...), r.Shipping...) {
			require.GreaterOrEqual(t, l.Tax, int64(0), "negative tax on %s", l.Key)
			require.GreaterOrEqual(t, l.Net, int64(0), "negative net on %s", l.Key)
			require.LessOrEqual(t, l.Discount, l.Gross, "discount over the line on %s", l.Key)
			var tl int64
			for _, x := range l.TaxLines {
				tl += x.Amount
			}
			require.Equal(t, l.Tax, tl, "tax lines add up on %s", l.Key)
			lineTax += l.Tax
			net += l.Net
		}
		require.Equal(t, r.Tax, lineTax, "line taxes add up to the total tax")
		var summary int64
		for _, s := range r.Summary {
			summary += s.Amount
		}
		require.Equal(t, r.Tax, summary, "the summary accounts for all tax")
		if !collecting || in.CustomerExempt {
			require.Zero(t, r.Tax, "no tax where the store doesn't collect, or for exempt customers")
		}
		if inclusive {
			require.LessOrEqual(t, r.Tax, r.Total, "inclusive tax is part of the total")
		} else {
			require.Equal(t, r.Subtotal+r.ShippingTotal+r.Tax, r.Total, "exclusive tax is added on top")
		}
	})
}

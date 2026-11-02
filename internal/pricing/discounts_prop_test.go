package pricing

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

// genCart and genDiscounts draw random carts and candidate discounts.
func genCart(t *rapid.T) Cart {
	c := Cart{Currency: "QAR"}
	for range rapid.IntRange(1, 5).Draw(t, "lines") {
		c.Lines = append(c.Lines, ln(rapid.Int64Range(1, 50000).Draw(t, "price"), rapid.Int64Range(1, 5).Draw(t, "qty")))
	}
	c.Shipping = []ShippingLine{{Key: "s", Amount: rapid.Int64Range(0, 3000).Draw(t, "shipping"), Country: "QA"}}
	return c
}

func genDiscounts(t *rapid.T) []Discount {
	var ds []Discount
	for i := range rapid.IntRange(1, 8).Draw(t, "discounts") {
		d := Discount{ID: uuid.New(), Type: rapid.SampledFrom([]string{"product", "order", "bxgy", "shipping"}).Draw(t, "type"),
			AppliesTo: Selection{All: true, OncePerOrder: rapid.Bool().Draw(t, "once")},
			CreatedAt: t0.Add(time.Duration(i) * time.Hour)}
		d.Title = d.Type
		if rapid.Bool().Draw(t, "percent") {
			d.Value = pct(rapid.Int64Range(1, 100).Draw(t, "pct"))
		} else {
			d.Value = fixed(rapid.Int64Range(1, 60000).Draw(t, "fixed"))
		}
		if d.Type == "bxgy" {
			d.BXGY = &BXGY{}
			d.BXGY.Buy.Type, d.BXGY.Buy.Quantity, d.BXGY.Buy.Items = "quantity", rapid.Int64Range(1, 3).Draw(t, "buy"), Selection{All: true}
			d.BXGY.Get.Quantity, d.BXGY.Get.Items, d.BXGY.Get.Value = rapid.Int64Range(1, 2).Draw(t, "get"), Selection{All: true}, Value{Type: "free"}
		}
		d.CombinesWith = CombinesWith{Product: rapid.Bool().Draw(t, "cp"), Order: rapid.Bool().Draw(t, "co"), Shipping: rapid.Bool().Draw(t, "cs")}
		ds = append(ds, d)
	}
	return ds
}

func applied(r Result) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(r.Applications))
	for _, a := range r.Applications {
		ids = append(ids, a.DiscountID)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return ids
}

// Properties of the discount engine (specs 16 §8, 37 §1): no line or
// shipping charge is over-discounted, allocations add up exactly, the
// result is the same whatever order the candidates come in, and a discount
// never takes off more than the cart is worth.
func TestDiscountProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		cart := genCart(t)
		ds := genDiscounts(t)
		r := Evaluate(cart, ds)

		var sum, worth int64
		for i, as := range r.Lines {
			var line int64
			for _, a := range as {
				require.Positive(t, a.Amount)
				line += a.Amount
			}
			require.LessOrEqual(t, line, cart.Lines[i].total(), "line over-discounted")
			sum += line
			worth += cart.Lines[i].total()
		}
		for i, as := range r.Shipping {
			var sh int64
			for _, a := range as {
				sh += a.Amount
			}
			require.LessOrEqual(t, sh, cart.Shipping[i].Amount, "shipping over-discounted")
			sum += sh
			worth += cart.Shipping[i].Amount
		}
		require.Equal(t, r.Total, sum, "allocations add up to the total")
		require.LessOrEqual(t, r.Total, worth, "never more than the cart is worth")
		var apps int64
		for _, a := range r.Applications {
			require.Positive(t, a.Amount, "an applied discount saves something")
			apps += a.Amount
		}
		require.Equal(t, r.Total, apps, "applications add up to the total")

		// Same cart, candidates in another order: same discounts, same savings.
		shuffled := slices.Clone(ds)
		perm := rapid.Permutation(shuffled).Draw(t, "order")
		again := Evaluate(cart, perm)
		require.Equal(t, r.Total, again.Total, "candidate order changes the savings")
		require.Equal(t, applied(r), applied(again), "candidate order changes which discounts apply")
		// And it's deterministic.
		require.Equal(t, r.Total, Evaluate(cart, ds).Total)
	})
}

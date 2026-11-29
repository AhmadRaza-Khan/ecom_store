package pricing

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func disc(typ string, v Value, at int) Discount {
	return Discount{ID: uuid.New(), Title: typ, Type: typ, Value: v, AppliesTo: Selection{All: true}, CreatedAt: t0.Add(time.Duration(at) * time.Hour)}
}

func pct(p int64) Value   { return Value{Type: "percentage", Value: p * 100} }
func fixed(a int64) Value { return Value{Type: "fixed_amount", Value: a} }
func ln(price, qty int64) Line {
	return Line{Key: uuid.NewString(), ProductID: uuid.New(), VariantID: uuid.New(), Quantity: qty, UnitPrice: price}
}

func lineTotals(r Result) []int64 {
	out := make([]int64, len(r.Lines))
	for i, as := range r.Lines {
		for _, a := range as {
			out[i] += a.Amount
		}
	}
	return out
}

func TestProductAndOrderDiscounts(t *testing.T) {
	cart := Cart{Currency: "QAR", Lines: []Line{ln(10000, 2), ln(5000, 1)}}

	r := Evaluate(cart, []Discount{disc("product", pct(10), 0)})
	assert.Equal(t, int64(2500), r.Total)
	assert.Equal(t, []int64{2000, 500}, lineTotals(r))

	each := disc("product", fixed(1500), 0)
	r = Evaluate(cart, []Discount{each})
	assert.Equal(t, []int64{3000, 1500}, lineTotals(r), "fixed amount off each item")

	once := disc("product", fixed(1500), 0)
	once.AppliesTo.OncePerOrder = true
	r = Evaluate(cart, []Discount{once})
	assert.Equal(t, int64(1500), r.Total)
	assert.Equal(t, []int64{1200, 300}, lineTotals(r), "spread by line amount")

	r = Evaluate(cart, []Discount{disc("order", fixed(10000), 0)})
	assert.Equal(t, []int64{8000, 2000}, lineTotals(r), "order discount spread over lines")

	r = Evaluate(cart, []Discount{disc("order", fixed(99999999), 0)})
	assert.Equal(t, int64(25000), r.Total, "never more than the cart")

	// Specific products / sale items.
	only := disc("product", pct(50), 0)
	only.AppliesTo = Selection{ProductIDs: []uuid.UUID{cart.Lines[1].ProductID}}
	r = Evaluate(cart, []Discount{only})
	assert.Equal(t, []int64{0, 2500}, lineTotals(r))
	sale := cart
	sale.Lines = []Line{ln(10000, 1), ln(5000, 1)}
	sale.Lines[0].CompareAtPrice = 12000
	noSale := disc("product", pct(10), 0)
	noSale.AppliesTo.ExcludeSaleItems = true
	r = Evaluate(sale, []Discount{noSale})
	assert.Equal(t, []int64{0, 500}, lineTotals(r))
}

func TestMinimumsAndCodes(t *testing.T) {
	cart := Cart{Currency: "QAR", Lines: []Line{ln(10000, 1)}}
	min := disc("order", pct(10), 0)
	min.Code = "SAVE10"
	min.Requirement = Requirement{Type: "amount", Amount: 20000}
	r := Evaluate(cart, []Discount{min})
	assert.Zero(t, r.Total)
	require.Len(t, r.Rejected, 1)
	assert.Equal(t, ReasonMinimumNotMet, r.Rejected[0].Reason)

	qty := disc("order", pct(10), 0)
	qty.Requirement = Requirement{Type: "quantity", Quantity: 2}
	r = Evaluate(Cart{Currency: "QAR", Lines: []Line{ln(10000, 2)}}, []Discount{qty})
	assert.Equal(t, int64(2000), r.Total)

	ship := disc("shipping", Value{Type: "free"}, 0)
	ship.Code = "FREESHIP"
	r = Evaluate(cart, []Discount{ship})
	assert.Equal(t, ReasonNotApplicable, r.Rejected[0].Reason, "no shipping lines")
}

func TestFreeShipping(t *testing.T) {
	cart := Cart{Currency: "QAR", Lines: []Line{ln(10000, 1)}, Shipping: []ShippingLine{{Key: "s", Amount: 2500, Country: "QA"}}}
	d := disc("shipping", Value{Type: "free"}, 0)
	r := Evaluate(cart, []Discount{d})
	assert.Equal(t, int64(2500), r.Total)
	assert.Equal(t, int64(2500), r.Shipping[0][0].Amount)

	d.Shipping.Countries = []string{"AE"}
	assert.Zero(t, Evaluate(cart, []Discount{d}).Total)
	d.Shipping.Countries = []string{"qa"}
	max := int64(2000)
	d.Shipping.MaxRate = &max
	assert.Zero(t, Evaluate(cart, []Discount{d}).Total, "rate above the cap")
}

func TestBuyXGetY(t *testing.T) {
	tee, cap := ln(5000, 3), ln(2000, 2)
	coll := uuid.New()
	tee.CollectionIDs = []uuid.UUID{coll}
	cart := Cart{Currency: "QAR", Lines: []Line{tee, cap}}

	// Buy 2 tees, get a cap free.
	d := disc("bxgy", Value{}, 0)
	d.BXGY = &BXGY{}
	d.BXGY.Buy.Type, d.BXGY.Buy.Quantity, d.BXGY.Buy.Items = "quantity", 2, Selection{CollectionIDs: []uuid.UUID{coll}}
	d.BXGY.Get.Quantity, d.BXGY.Get.Items, d.BXGY.Get.Value = 1, Selection{ProductIDs: []uuid.UUID{cap.ProductID}}, Value{Type: "free"}
	r := Evaluate(cart, []Discount{d})
	assert.Equal(t, []int64{0, 2000}, lineTotals(r), "3 tees qualify once (need 2 per use)")

	d.BXGY.Buy.Quantity = 1
	r = Evaluate(cart, []Discount{d})
	assert.Equal(t, []int64{0, 4000}, lineTotals(r), "two uses, limited by caps in the cart")
	d.BXGY.MaxUsesPerOrder = 1
	assert.Equal(t, int64(2000), Evaluate(cart, []Discount{d}).Total)

	// Buy 2 get 1 at 50% from the same collection: the cheapest unit is discounted.
	same := Cart{Currency: "QAR", Lines: []Line{ln(6000, 1), ln(4000, 2)}}
	c2 := uuid.New()
	same.Lines[0].CollectionIDs, same.Lines[1].CollectionIDs = []uuid.UUID{c2}, []uuid.UUID{c2}
	b := disc("bxgy", Value{}, 0)
	b.BXGY = &BXGY{}
	b.BXGY.Buy.Type, b.BXGY.Buy.Quantity, b.BXGY.Buy.Items = "quantity", 2, Selection{CollectionIDs: []uuid.UUID{c2}}
	b.BXGY.Get.Quantity, b.BXGY.Get.Items, b.BXGY.Get.Value = 1, Selection{CollectionIDs: []uuid.UUID{c2}}, pct(50)
	r = Evaluate(same, []Discount{b})
	assert.Equal(t, int64(2000), r.Total, "half of the cheapest unit")
	assert.Equal(t, []int64{0, 2000}, lineTotals(r))

	// Spend 100 on tees, get a cap free.
	a := disc("bxgy", Value{}, 0)
	a.BXGY = &BXGY{}
	a.BXGY.Buy.Type, a.BXGY.Buy.Amount, a.BXGY.Buy.Items = "amount", 10000, Selection{CollectionIDs: []uuid.UUID{coll}}
	a.BXGY.Get.Quantity, a.BXGY.Get.Items, a.BXGY.Get.Value = 1, Selection{ProductIDs: []uuid.UUID{cap.ProductID}}, Value{Type: "free"}
	assert.Equal(t, int64(2000), Evaluate(cart, []Discount{a}).Total, "15000 spent: one threshold of 10000")
}

func TestCombinations(t *testing.T) {
	cart := Cart{Currency: "QAR", Lines: []Line{ln(10000, 1)}, Shipping: []ShippingLine{{Key: "s", Amount: 1500, Country: "QA"}}}
	prod := disc("product", pct(10), 0)
	order := disc("order", pct(20), 1)
	order.Code = "TWENTY"
	ship := disc("shipping", Value{Type: "free"}, 2)

	// Nothing combines: the single best one wins; the code is reported.
	r := Evaluate(cart, []Discount{prod, order, ship})
	require.Len(t, r.Applications, 1)
	assert.Equal(t, order.ID, r.Applications[0].DiscountID)
	assert.Equal(t, int64(2000), r.Total)

	// Order and shipping combine both ways; product doesn't.
	order.CombinesWith = CombinesWith{Shipping: true}
	ship.CombinesWith = CombinesWith{Order: true}
	r = Evaluate(cart, []Discount{prod, order, ship})
	assert.Equal(t, int64(3500), r.Total)
	assert.Len(t, r.Applications, 2)

	// One-sided permission is not enough.
	ship.CombinesWith = CombinesWith{}
	r = Evaluate(cart, []Discount{order, ship})
	assert.Equal(t, int64(2000), r.Total)

	// Product + order: the order discount applies to the discounted subtotal.
	prod.CombinesWith = CombinesWith{Order: true}
	order.CombinesWith = CombinesWith{Product: true}
	r = Evaluate(cart, []Discount{prod, order})
	assert.Equal(t, int64(1000+1800), r.Total)
	assert.Equal(t, ClassProduct, r.Applications[0].Class, "products first")

	// A code that loses to a better non-combinable automatic discount.
	big := disc("order", pct(50), 3)
	code := disc("order", pct(10), 4)
	code.Code = "TEN"
	r = Evaluate(cart, []Discount{big, code})
	assert.Equal(t, int64(5000), r.Total)
	require.Len(t, r.Rejected, 1)
	assert.Equal(t, ReasonNotCombinable, r.Rejected[0].Reason)

	// Ties go to the earliest created.
	a, b := disc("order", fixed(1000), 1), disc("order", fixed(1000), 0)
	r = Evaluate(cart, []Discount{a, b})
	assert.Equal(t, b.ID, r.Applications[0].DiscountID)
}

// Properties (specs 16 §8): allocations never exceed a line, add up exactly.
func TestAllocationProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	types := []string{"product", "order", "bxgy", "shipping"}
	for range 3000 {
		var cart Cart
		cart.Currency = "QAR"
		for range 1 + rng.IntN(5) {
			cart.Lines = append(cart.Lines, ln(int64(1+rng.IntN(50000)), int64(1+rng.IntN(5))))
		}
		cart.Shipping = []ShippingLine{{Key: "s", Amount: int64(rng.IntN(3000)), Country: "QA"}}
		var ds []Discount
		for i := range 1 + rng.IntN(6) {
			d := disc(types[rng.IntN(4)], Value{}, i)
			switch rng.IntN(2) {
			case 0:
				d.Value = pct(int64(1 + rng.IntN(100)))
			default:
				d.Value = fixed(int64(1 + rng.IntN(60000)))
			}
			d.AppliesTo.OncePerOrder = rng.IntN(2) == 0
			if d.Type == "bxgy" {
				d.BXGY = &BXGY{}
				d.BXGY.Buy.Type, d.BXGY.Buy.Quantity, d.BXGY.Buy.Items = "quantity", int64(1+rng.IntN(3)), Selection{All: true}
				d.BXGY.Get.Quantity, d.BXGY.Get.Items, d.BXGY.Get.Value = int64(1+rng.IntN(2)), Selection{All: true}, Value{Type: "free"}
			}
			d.CombinesWith = CombinesWith{Product: rng.IntN(2) == 0, Order: rng.IntN(2) == 0, Shipping: rng.IntN(2) == 0}
			ds = append(ds, d)
		}
		r := Evaluate(cart, ds)
		var sum int64
		for i, as := range r.Lines {
			var line int64
			for _, a := range as {
				require.Positive(t, a.Amount)
				line += a.Amount
			}
			require.LessOrEqual(t, line, cart.Lines[i].Quantity*cart.Lines[i].UnitPrice, "line over-discounted")
			sum += line
		}
		for i, as := range r.Shipping {
			var sh int64
			for _, a := range as {
				sh += a.Amount
			}
			require.LessOrEqual(t, sh, cart.Shipping[i].Amount)
			sum += sh
		}
		require.Equal(t, r.Total, sum, "allocations add up to the total")
		var apps int64
		for _, a := range r.Applications {
			apps += a.Amount
		}
		require.Equal(t, r.Total, apps)
	}
}

// Combining is decided by class; a bundle's rounding isn't a discount and
// never combines.
func TestCombinesWithAllows(t *testing.T) {
	all := CombinesWith{Product: true, Order: true, Shipping: true}
	for _, cl := range []Class{ClassProduct, ClassOrder, ClassShipping} {
		assert.True(t, all.allows(cl), cl)
		assert.False(t, CombinesWith{}.allows(cl), cl)
	}
	assert.False(t, all.allows(ClassBundle))
	assert.False(t, all.allows(Class("unknown")))
}

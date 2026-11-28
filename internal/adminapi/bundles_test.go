package adminapi

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *env) productOfVariant(variant string) string {
	e.t.Helper()
	var p string
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT product_id FROM variants WHERE id = $1`, variant).Scan(&p))
	return p
}

// A gift box of 1 oud + 2 bakhoor: available as the scarcest item allows,
// sold as one line, ordered as its items (stock, tax, fulfilment and refunds
// per item), and never oversold against the items sold alone.
func TestBundles(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	e.storeWithStock() // shipping set up
	owner := plain(e.ownerID)
	oud := e.stocked("Oud", "60.00", 5)
	bakhoor := e.stocked("Bakhoor", "20.00", 4)
	box := e.stocked("Gift Box", "90.00", 0)
	boxProduct := e.productOfVariant(box.variant)

	// Validation: its own variant, and a bundle in a bundle, are refused.
	status, out := e.do(owner, http.MethodPut, e.store("/products/"+boxProduct+"/bundle"), map[string]any{"kind": "bundle",
		"variants": []any{map[string]any{"variant_id": box.variant, "components": []any{map[string]any{"variant_id": box.variant, "quantity": 1}}}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	status, out = e.do(owner, http.MethodPut, e.store("/products/"+boxProduct+"/bundle"), map[string]any{"kind": "bundle",
		"variants": []any{map[string]any{"variant_id": box.variant, "components": []any{
			map[string]any{"variant_id": oud.variant, "quantity": 1}, map[string]any{"variant_id": bakhoor.variant, "quantity": 2}}}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	bv := out["variants"].([]any)[0].(map[string]any)
	assert.Equal(t, float64(2), bv["available"], "min(5/1, 4/2)")
	assert.Equal(t, "100.00", bv["value"], "60 + 2 × 20")

	// Drafts don't expand bundles: refused there.
	status, out = e.do(owner, http.MethodPost, e.store("/draft-orders"), map[string]any{"email": "buyer@example.com",
		"lines": []any{map[string]any{"variant_id": box.variant, "quantity": 1}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// Order one (cash on delivery): a grouping line and a line per item.
	o := e.codOrder(box.variant, 1)
	lines := o["lines"].([]any)
	require.Len(t, lines, 3)
	parent := lines[0].(map[string]any)
	assert.Equal(t, "Gift Box", parent["title"])
	assert.Equal(t, "0.00", parent["price"])
	var total float64
	var oudLine, bakhoorLine map[string]any
	for _, x := range lines[1:] {
		l := x.(map[string]any)
		assert.Equal(t, parent["id"], l["parent_line_id"])
		total += num(l["total"])
		switch l["title"] {
		case "Oud":
			oudLine = l
		case "Bakhoor":
			bakhoorLine = l
		}
	}
	require.NotNil(t, oudLine)
	require.NotNil(t, bakhoorLine)
	assert.InDelta(t, 90.0, total, 0.001, "the items add up to the bundle's price")
	assert.InDelta(t, 54.0, num(oudLine["total"]), 0.001, "90 × 60/100")
	assert.Equal(t, float64(2), bakhoorLine["quantity"])
	shipping := 0
	for _, f := range o["fulfillment_orders"].([]any) {
		shipping += len(f.(map[string]any)["lines"].([]any))
	}
	assert.Equal(t, 2, shipping, "the items ship (from where each is stocked); the bundle line doesn't")
	avail, committed := e.levels(oud.item, oud.location)
	assert.Equal(t, []int{4, 1}, []int{avail, committed})
	avail, committed = e.levels(bakhoor.item, bakhoor.location)
	assert.Equal(t, []int{2, 2}, []int{avail, committed})

	status, out = e.do(owner, http.MethodGet, e.store("/products/"+boxProduct+"/bundle"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(1), out["variants"].([]any)[0].(map[string]any)["available"])

	// Bundle items aren't edited one by one.
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/edits/calculate"), map[string]any{
		"set_quantity": []any{map[string]any{"line_id": bakhoorLine["id"], "quantity": 1}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// A refund of one item refunds its share.
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/mark-paid"), map[string]any{})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/refunds"), map[string]any{
		"lines": []any{map[string]any{"line_id": oudLine["id"], "quantity": 1}}, "restock": false, "idempotency_key": "b1"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	refunds := out["refunds"].([]any)
	require.Len(t, refunds, 1)
	assert.InDelta(t, 54.0, num(refunds[0].(map[string]any)["amount"]), 0.001)

	// Selling the bakhoor alone leaves no stock for another box.
	e.codOrder(bakhoor.variant, 2)
	s := e.shopper()
	status, out = s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": box.variant, "quantity": 1})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "sold out: the bakhoor went alone: %v", out)

	// Reports.
	status, rep := e.do(owner, http.MethodGet, e.store("/analytics/reports/bundle_sales"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
}

// A mix-and-match box: priced by size, filled with eligible items only.
func TestMixMatchBox(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	e.storeWithStock()
	owner := plain(e.ownerID)
	a := e.stocked("Date A", "10.00", 10)
	b := e.stocked("Date B", "12.00", 10)
	other := e.stocked("Other", "5.00", 10)
	box := e.stocked("Date Box", "1.00", 0)
	boxProduct := e.productOfVariant(box.variant)
	status, out := e.do(owner, http.MethodPut, e.store("/products/"+boxProduct+"/bundle"), map[string]any{"kind": "mix_match",
		"mix_match": map[string]any{"variant_ids": []string{a.variant, b.variant}, "sizes": []any{map[string]any{"count": 3, "price": "25.00"}},
			"allow_duplicates": true}})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// The cart prices through the same pipeline as checkout.
	price := func(items string) float64 {
		s := e.shopper()
		st, added := s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": box.variant, "quantity": 1, "properties": map[string]any{"_items": items}})
		require.Equal(t, http.StatusOK, st, "%v", added)
		st, cart := s.json(http.MethodGet, "/cart.js", nil)
		require.Equal(t, http.StatusOK, st, "%v", cart)
		return num(cart["total_price"])
	}
	assert.Equal(t, float64(2500), price(a.variant+","+a.variant+","+b.variant), "the size's price")
	assert.Equal(t, float64(0), price(a.variant+","+b.variant), "2 isn't a box size: not sold")
	assert.Equal(t, float64(0), price(a.variant+","+b.variant+","+other.variant), "not eligible: not sold")
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}

package adminapi

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storeSettings adds the row provisioning creates (the order number sequence).
func (e *env) storeSettings() {
	e.t.Helper()
	_, err := e.owner.Exec(context.Background(), `INSERT INTO store_settings (store_id) VALUES ($1) ON CONFLICT DO NOTHING`, e.storeID)
	require.NoError(e.t, err)
}

// stocked is a shirt with qty in stock at a fresh Doha location.
type stocked struct {
	variant, item, location string
}

func (e *env) stocked(title, price string, qty int) stocked {
	e.t.Helper()
	e.storeSettings()
	loc := e.location("Doha " + title)
	shirt := tshirt(title)
	shirt["variants"] = []map[string]any{{"options": []string{"S", "Red"}, "price": price, "sku": "SKU-" + title,
		"inventory_quantities": []map[string]any{{"location_id": loc, "available": qty}}}}
	p := e.createProduct(shirt)
	return stocked{variant: e.variantOf(p, 0), item: e.itemOf(p, 0), location: loc}
}

func (e *env) levels(item, loc string) (available, committed int) {
	e.t.Helper()
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT available, committed FROM inventory_levels
		WHERE inventory_item_id = $1 AND location_id = $2`, item, loc).Scan(&available, &committed))
	return available, committed
}

func (e *env) order(id string) map[string]any {
	e.t.Helper()
	status, o := e.do(plain(e.ownerID), http.MethodGet, e.store("/orders/"+id), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", o)
	return o
}

// draftOrder creates and completes a draft for qty of the variant.
func (e *env) draftOrder(variant string, qty int, pending bool) map[string]any {
	e.t.Helper()
	status, d := e.do(plain(e.ownerID), http.MethodPost, e.store("/draft-orders"), map[string]any{"email": "buyer@example.com",
		"lines": []any{map[string]any{"variant_id": variant, "quantity": qty}}})
	require.Equal(e.t, http.StatusCreated, status, "%v", d)
	status, o := e.do(plain(e.ownerID), http.MethodPost, e.store("/draft-orders/"+d["id"].(string)+"/complete"), map[string]any{"payment_pending": pending})
	require.Equal(e.t, http.StatusOK, status, "%v", o)
	return o
}

func firstFO(o map[string]any) map[string]any {
	return o["fulfillment_orders"].([]any)[0].(map[string]any)
}

func TestOrderLifecycleFromCheckout(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	e.storeSettings()
	variant := e.storeWithStock()
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true})
	require.Equal(t, http.StatusOK, status, "%v", out)

	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 2})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "Noor@Example.com",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
			"address1": "Building 12, Street 950, Zone 66"}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, page := s.do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	assert.Contains(t, string(page), "#1001", "the thank-you page shows the order number")

	status, list := e.do(owner, http.MethodGet, e.store("/orders?tab=cod"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	rows := list["data"].([]any)
	require.Len(t, rows, 1)
	id := rows[0].(map[string]any)["id"].(string)
	o := e.order(id)
	assert.Equal(t, "#1001", o["name"])
	assert.Equal(t, "pending", o["financial_status"])
	assert.Equal(t, "unfulfilled", o["fulfillment_status"])
	assert.Equal(t, "115.00", o["total"], "2 × 50 + 15 shipping")
	assert.Equal(t, "115.00", o["total_outstanding"])
	assert.Equal(t, "shipping", o["delivery_method"])
	assert.Equal(t, "Standard", o["delivery_title"])
	require.NotNil(t, o["customer"], "the buyer became a customer")
	assert.Equal(t, "Noor Hassan", o["customer"].(map[string]any)["name"])
	assert.Equal(t, float64(1), o["customer"].(map[string]any)["orders_count"])
	line := o["lines"].([]any)[0].(map[string]any)
	assert.Equal(t, "Checkout Tee", line["title"])
	assert.Equal(t, "100.00", line["total"])
	fo := firstFO(o)
	assert.Equal(t, "open", fo["status"])
	loc := fo["location"].(map[string]any)["id"].(string)
	var item string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT inventory_item_id FROM variants WHERE id = $1`, variant).Scan(&item))
	avail, committed := e.levels(item, loc)
	assert.Equal(t, [2]int{1, 2}, [2]int{avail, committed}, "the order commits its stock")
	assert.Equal(t, 1, e.messageCount(e.storeID.String(), "order_confirmation"))
	var bell int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM admin_notifications WHERE type = 'new_order'`).Scan(&bell))
	assert.Equal(t, 1, bell, "staff get a new-order notification")

	// Cash collected on delivery.
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/mark-paid"), nil)
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "paid", o["financial_status"])
	assert.Equal(t, "0.00", o["total_outstanding"])
	assert.Len(t, o["transactions"], 2, "the pending sale and the collected one")
	status, _ = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/mark-paid"), nil)
	assert.Equal(t, http.StatusConflict, status, "nothing left to collect")

	// Ship one, then the other.
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": fo["id"],
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1}}, "tracking_company": "DHL Express", "tracking_number": "JD0001",
		"notify_customer": true})
	require.Equal(t, http.StatusCreated, status, "%v", o)
	assert.Equal(t, "partially_fulfilled", o["fulfillment_status"])
	f1 := o["fulfillments"].([]any)[0].(map[string]any)
	assert.Equal(t, "#1001-F1", f1["name"])
	assert.Contains(t, f1["tracking_url"], "JD0001", "a known carrier fills in the tracking link")
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": fo["id"],
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 2}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "only one left: %v", out)
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": fo["id"]})
	require.Equal(t, http.StatusCreated, status, "%v", o)
	assert.Equal(t, "fulfilled", o["fulfillment_status"])
	assert.Equal(t, "closed", firstFO(o)["status"])
	avail, committed = e.levels(item, loc)
	assert.Equal(t, [2]int{1, 0}, [2]int{avail, committed}, "shipped units leave the building")
	assert.Equal(t, 1, e.messageCount(e.storeID.String(), "shipping_confirmation"))

	// Return one: refund it with restock.
	status, calc := e.do(owner, http.MethodPost, e.store("/orders/"+id+"/refunds/calculate"), map[string]any{
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1}}})
	require.Equal(t, http.StatusOK, status, "%v", calc)
	assert.Equal(t, "50.00", calc["suggested"])
	assert.Equal(t, "115.00", calc["available"])
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/refunds"), map[string]any{
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1}}, "restock": true, "notify_customer": true, "idempotency_key": "r1"})
	require.Equal(t, http.StatusCreated, status, "%v", o)
	assert.Equal(t, "partially_refunded", o["financial_status"])
	assert.Equal(t, "50.00", o["total_refunded"])
	assert.Equal(t, "65.00", o["net_payment"])
	avail, _ = e.levels(item, loc)
	assert.Equal(t, 2, avail, "the returned unit is back on sale")
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/refunds"), map[string]any{
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1}}, "restock": true, "idempotency_key": "r1"})
	require.Equal(t, http.StatusCreated, status, "%v", o)
	assert.Len(t, o["refunds"], 1, "a retried refund isn't applied twice")
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/refunds"), map[string]any{"amount": "100.00"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "only 65.00 is left: %v", out)
	var spent int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT total_spent FROM customers WHERE email = 'noor@example.com'`).Scan(&spent))
	assert.Equal(t, int64(6500), spent, "refunds lower the amount spent")

	// Staff details, timeline, archive.
	status, o = e.do(owner, http.MethodPatch, e.store("/orders/"+id), map[string]any{"version": o["version"], "note": "Gift wrap", "tags": []string{"VIP", "vip", "gift"}})
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.ElementsMatch(t, []any{"VIP", "gift"}, o["tags"], "tags are case-insensitively unique")
	status, _ = e.do(owner, http.MethodPatch, e.store("/orders/"+id), map[string]any{"version": 1, "note": "stale"})
	assert.Equal(t, http.StatusConflict, status)
	status, _ = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/comments"), map[string]any{"body": "Customer called"})
	assert.Equal(t, http.StatusCreated, status)
	status, tl := e.do(owner, http.MethodGet, e.store("/orders/"+id+"/timeline"), nil)
	require.Equal(t, http.StatusOK, status)
	kinds := map[string]bool{}
	for _, ev := range tl["data"].([]any) {
		kinds[ev.(map[string]any)["kind"].(string)] = true
	}
	for _, k := range []string{"placed", "payment", "paid", "fulfilled", "refund", "comment"} {
		assert.True(t, kinds[k], "timeline has %s", k)
	}
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/close"), nil)
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "archived", o["state"])
	status, list = e.do(owner, http.MethodGet, e.store("/orders?tab=archived&q=checkout+tee"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Len(t, list["data"], 1, "search by product title")
	assert.Positive(t, e.auditCount("order.refunded"))
}

func TestCancelOrderRestocks(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Cancel Tee", "40", 5)
	o := e.draftOrder(st.variant, 3, true)
	id := o["id"].(string)
	assert.Equal(t, "pending", o["financial_status"])
	avail, committed := e.levels(st.item, st.location)
	assert.Equal(t, [2]int{2, 3}, [2]int{avail, committed})

	status, out := e.do(owner, http.MethodPost, e.store("/orders/"+id+"/cancel"), map[string]any{"reason": "nonsense"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/cancel"), map[string]any{"reason": "customer", "restock": true,
		"notify_customer": true})
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "cancelled", o["state"])
	assert.Equal(t, "voided", o["financial_status"], "nothing was paid")
	assert.Equal(t, "0.00", o["total_outstanding"])
	avail, committed = e.levels(st.item, st.location)
	assert.Equal(t, [2]int{5, 0}, [2]int{avail, committed}, "unshipped stock goes back on sale")
	assert.Equal(t, 1, e.messageCount(e.storeID.String(), "order_cancelled"))
	status, _ = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": firstFO(o)["id"]})
	assert.Equal(t, http.StatusConflict, status, "cancelled orders can't be fulfilled")

	// A paid order cancelled with a refund; a fulfilled one can't be cancelled.
	o = e.draftOrder(st.variant, 1, false)
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/cancel"), map[string]any{"reason": "inventory", "refund": true, "restock": true})
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "refunded", o["financial_status"])
	assert.Equal(t, "40.00", o["total_refunded"])
	avail, _ = e.levels(st.item, st.location)
	assert.Equal(t, 5, avail)
	o = e.draftOrder(st.variant, 1, false)
	status, _ = e.do(owner, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/fulfillments"), map[string]any{"fulfillment_order_id": firstFO(o)["id"]})
	require.Equal(t, http.StatusCreated, status)
	status, _ = e.do(owner, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/cancel"), map[string]any{"reason": "customer"})
	assert.Equal(t, http.StatusConflict, status)
}

func TestFulfilmentHoldAndCancel(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Hold Tee", "30", 4)
	o := e.draftOrder(st.variant, 2, false)
	id := o["id"].(string)
	fo := firstFO(o)["id"].(string)
	status, o := e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillment-orders/"+fo+"/hold"), map[string]any{"reason": "incorrect_address"})
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "on_hold", o["fulfillment_status"])
	status, _ = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": fo})
	assert.Equal(t, http.StatusConflict, status, "held items can't ship")
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillment-orders/"+fo+"/release-hold"), nil)
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "unfulfilled", o["fulfillment_status"])

	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": fo})
	require.Equal(t, http.StatusCreated, status, "%v", o)
	avail, committed := e.levels(st.item, st.location)
	assert.Equal(t, [2]int{2, 0}, [2]int{avail, committed})
	f := o["fulfillments"].([]any)[0].(map[string]any)["id"].(string)
	status, o = e.do(owner, http.MethodPatch, e.store("/orders/"+id+"/fulfillments/"+f), map[string]any{"shipment_status": "delivered", "notify_customer": true})
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "delivered", o["fulfillments"].([]any)[0].(map[string]any)["shipment_status"])
	assert.Equal(t, 1, e.messageCount(e.storeID.String(), "delivered"))
	status, o = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments/"+f+"/cancel"), nil)
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "unfulfilled", o["fulfillment_status"])
	assert.Equal(t, "open", firstFO(o)["status"])
	avail, committed = e.levels(st.item, st.location)
	assert.Equal(t, [2]int{2, 2}, [2]int{avail, committed}, "the units wait to ship again")
}

func TestConcurrentFulfilmentNeverOverships(t *testing.T) {
	e := newEnv(t)
	st := e.stocked("Race Tee", "10", 10)
	o := e.draftOrder(st.variant, 3, false)
	id := o["id"].(string)
	fo := firstFO(o)
	line := o["lines"].([]any)[0].(map[string]any)["id"]
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for range 12 {
		wg.Go(func() {
			status, _ := e.do(plain(e.ownerID), http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": fo["id"],
				"lines": []any{map[string]any{"line_id": line, "quantity": 1}}})
			mu.Lock()
			codes[status]++
			mu.Unlock()
		})
	}
	wg.Wait()
	assert.Equal(t, 3, codes[http.StatusCreated], "%v", codes)
	o = e.order(id)
	assert.Equal(t, "fulfilled", o["fulfillment_status"])
	assert.Equal(t, float64(3), o["lines"].([]any)[0].(map[string]any)["fulfilled_quantity"])
	_, committed := e.levels(st.item, st.location)
	assert.Equal(t, 0, committed)
}

func TestDraftOrders(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Draft Tee", "50", 10)
	body := map[string]any{"email": "Sara@Example.com", "phone": "+974 5555 1234",
		"lines": []any{
			map[string]any{"variant_id": st.variant, "quantity": 2, "discount": map[string]any{"type": "fixed_amount", "value": "5", "title": "Loyal"}},
			map[string]any{"custom": map[string]any{"title": "Gift wrapping", "price": "12.50", "taxable": true}, "quantity": 1},
		},
		"discount":         map[string]any{"type": "percentage", "value": "10", "title": "Phone order"},
		"shipping":         map[string]any{"title": "Courier", "price": "20"},
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Sara", "city": "Doha", "address1": "Zone 66"},
		"tags":             []string{"whatsapp"}}
	status, calc := e.do(owner, http.MethodPost, e.store("/draft-orders/calculate"), body)
	require.Equal(t, http.StatusOK, status, "%v", calc)
	// (2×50 − 2×5) + 12.50 = 102.50; 10% off = 10.25; + 20 shipping = 112.25
	assert.Equal(t, "102.50", calc["subtotal"])
	assert.Equal(t, "10.25", calc["order_discount"])
	assert.Equal(t, "112.25", calc["total"])

	status, d := e.do(owner, http.MethodPost, e.store("/draft-orders"), body)
	require.Equal(t, http.StatusCreated, status, "%v", d)
	assert.Equal(t, "#D1", d["name"])
	assert.Equal(t, "112.25", d["total"])
	body["version"] = d["version"]
	body["note"] = "Call before delivery"
	status, d = e.do(owner, http.MethodPut, e.store("/draft-orders/"+d["id"].(string)), body)
	require.Equal(t, http.StatusOK, status, "%v", d)
	status, _ = e.do(owner, http.MethodPut, e.store("/draft-orders/"+d["id"].(string)), body)
	assert.Equal(t, http.StatusConflict, status, "stale version")

	status, o := e.do(owner, http.MethodPost, e.store("/draft-orders/"+d["id"].(string)+"/complete"), map[string]any{"payment_pending": true})
	require.Equal(t, http.StatusOK, status, "%v", o)
	assert.Equal(t, "draft", o["source"])
	assert.Equal(t, "112.25", o["total"])
	assert.Equal(t, "pending", o["financial_status"])
	assert.Equal(t, "Call before delivery", o["note"])
	assert.Equal(t, []any{"whatsapp"}, o["tags"])
	lines := o["lines"].([]any)
	require.Len(t, lines, 2)
	var discounts float64
	for _, l := range lines {
		v, err := strconv.ParseFloat(l.(map[string]any)["total_discount"].(string), 64)
		require.NoError(t, err)
		discounts += v
	}
	assert.InDelta(t, 20.25, discounts, 0.001, "line + order discounts allocated exactly to lines")
	avail, committed := e.levels(st.item, st.location)
	assert.Equal(t, [2]int{8, 2}, [2]int{avail, committed})
	status, _ = e.do(owner, http.MethodPost, e.store("/draft-orders/"+d["id"].(string)+"/complete"), map[string]any{})
	assert.Equal(t, http.StatusConflict, status, "a draft completes once")
	status, list := e.do(owner, http.MethodGet, e.store("/draft-orders?status=completed"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, o["name"], list["data"].([]any)[0].(map[string]any)["order_name"])

	status, dup := e.do(owner, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/duplicate"), nil)
	require.Equal(t, http.StatusCreated, status, "%v", dup)
	assert.Equal(t, "#D2", dup["name"])
	assert.Len(t, dup["lines"], 2)
}

// Totals invariant (specs 13 §11): random drafts with random discounts and
// shipping always satisfy the DB check, and refunding every unit returns
// exactly what each line cost.
func TestOrderTotalsInvariant(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Prop Tee", "33.33", 1000)
	rng := rand.New(rand.NewPCG(13, 13))
	for i := range 12 {
		lines := []any{map[string]any{"variant_id": st.variant, "quantity": 1 + rng.IntN(7)}}
		if rng.IntN(2) == 0 {
			lines = append(lines, map[string]any{"quantity": 1 + rng.IntN(3), "custom": map[string]any{"title": "Extra",
				"price": fmt.Sprintf("%d.%02d", rng.IntN(90), rng.IntN(100)), "taxable": true}})
		}
		body := map[string]any{"email": fmt.Sprintf("p%d@example.com", i), "lines": lines}
		if rng.IntN(2) == 0 {
			body["discount"] = map[string]any{"type": "percentage", "value": fmt.Sprintf("%d.5", rng.IntN(60)), "title": "P"}
		} else {
			body["discount"] = map[string]any{"type": "fixed_amount", "value": fmt.Sprintf("%d.%02d", rng.IntN(30), rng.IntN(100)), "title": "F"}
		}
		if rng.IntN(2) == 0 {
			body["shipping"] = map[string]any{"title": "Ship", "price": fmt.Sprintf("%d.%02d", rng.IntN(40), rng.IntN(100))}
		}
		status, d := e.do(owner, http.MethodPost, e.store("/draft-orders"), body)
		require.Equal(t, http.StatusCreated, status, "%v", d)
		status, o := e.do(owner, http.MethodPost, e.store("/draft-orders/"+d["id"].(string)+"/complete"), map[string]any{})
		require.Equal(t, http.StatusOK, status, "%v", o)
		assert.Equal(t, d["total"], o["total"])

		// Refund every unit one at a time: the parts add up to the lines.
		id := o["id"].(string)
		for _, l := range o["lines"].([]any) {
			lm := l.(map[string]any)
			for range int(lm["quantity"].(float64)) {
				status, out := e.do(owner, http.MethodPost, e.store("/orders/"+id+"/refunds"), map[string]any{
					"lines": []any{map[string]any{"line_id": lm["id"], "quantity": 1}}, "restock": true})
				require.Equal(t, http.StatusCreated, status, "%v", out)
			}
		}
		var lineNet, refunded int64
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT (SELECT sum(price * quantity - total_discount) FROM order_lines WHERE order_id = $1),
			(SELECT sum(subtotal) FROM refund_lines rl JOIN refunds r ON r.id = rl.refund_id WHERE r.order_id = $1)`, id).Scan(&lineNet, &refunded))
		assert.Equal(t, lineNet, refunded, "order %d", i)
	}
	avail, committed := e.levels(st.item, st.location)
	assert.Equal(t, [2]int{1000, 0}, [2]int{avail, committed}, "every refunded unit was restocked")
}

func TestOrderPermissions(t *testing.T) {
	e := newEnv(t)
	st := e.stocked("Perm Tee", "20", 5)
	o := e.draftOrder(st.variant, 1, false)
	clerk := e.addStaff("clerk@example.com", map[string]any{"permissions": []string{"orders.view"}})
	status, _ := e.do(plain(clerk), http.MethodGet, e.store("/orders/"+o["id"].(string)), nil)
	assert.Equal(t, http.StatusOK, status)
	status, _ = e.do(plain(clerk), http.MethodPost, e.store("/orders/"+o["id"].(string)+"/refunds"), map[string]any{"amount": "1"})
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = e.do(plain(clerk), http.MethodPost, e.store("/orders/"+o["id"].(string)+"/fulfillments"), map[string]any{"fulfillment_order_id": firstFO(o)["id"]})
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = e.do(plain(clerk), http.MethodPost, e.store("/draft-orders"), map[string]any{})
	assert.Equal(t, http.StatusForbidden, status)
}

// An order line says whether its product still exists, so the admin links
// it only while it does (deleted products are shown, not linked).
func TestOrderLineProductExists(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	variant := e.storeWithStock()
	o := e.draftOrder(variant, 1, true)
	line := func() map[string]any { return e.order(o["id"].(string))["lines"].([]any)[0].(map[string]any) }
	l := line()
	assert.Equal(t, true, l["product_exists"])
	status, out := e.do(plain(e.ownerID), http.MethodDelete, e.store("/products/"+l["product_id"].(string)), nil)
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	l = line()
	assert.Equal(t, false, l["product_exists"], "the product is gone")
	assert.NotEmpty(t, l["product_id"], "the line still records which product it was")
}

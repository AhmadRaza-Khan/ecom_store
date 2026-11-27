package adminapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// offerProduct is a second product to offer, and its id.
func (e *env) offerProduct(title, price string, qty int) (product string, p stocked) {
	e.t.Helper()
	p = e.stocked(title, price, qty)
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT product_id FROM variants WHERE id = $1`, p.variant).Scan(&product))
	return product, p
}

func (e *env) createOffer(body map[string]any) map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/post-purchase-offers"), body)
	require.Equal(e.t, http.StatusCreated, status, "%v", out)
	return out
}

func (e *env) orderTokenOf(o map[string]any) (id, token string) {
	e.t.Helper()
	id = o["id"].(string)
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT token FROM orders WHERE id = $1`, id).Scan(&token))
	return id, token
}

var viewRe = regexp.MustCompile(`name="view" value="([0-9a-f-]{36})"`)

func TestPostPurchaseOfferAdmin(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	product, _ := e.offerProduct("Belt", "40.00", 5)

	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/post-purchase-offers"), map[string]any{"name": "", "discount": map[string]any{"type": "percentage", "value": "95"}})
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	for _, f := range []string{"name", "product_id", "discount.value"} {
		assert.Contains(t, fieldsOf(out), f)
	}

	o := e.createOffer(map[string]any{"name": "Belt 20%", "product_id": product, "discount": map[string]any{"type": "percentage", "value": "20"},
		"conditions": map[string]any{"countries": []string{"qa"}, "min_subtotal": "10.00"}})
	assert.Equal(t, "active", o["status"])
	assert.Equal(t, "Belt", o["product"].(map[string]any)["title"])
	assert.Equal(t, []any{"QA"}, o["conditions"].(map[string]any)["countries"])
	assert.Equal(t, "10.00", o["conditions"].(map[string]any)["min_subtotal"])
	id := o["id"].(string)

	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/post-purchase-offers/"+id), map[string]any{"name": "Belt", "product_id": product,
		"status": "paused", "downsell_offer_id": id, "version": o["version"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "an offer can't follow itself: %v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/post-purchase-offers/"+id), map[string]any{"name": "Belt", "product_id": product,
		"status": "paused", "version": o["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "paused", out["status"])
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/post-purchase-offers/"+id), map[string]any{"name": "Belt", "product_id": product,
		"version": o["version"]})
	assert.Equal(t, http.StatusConflict, status, "stale version: %v", out)

	status, list := e.do(plain(e.ownerID), http.MethodGet, e.store("/post-purchase-offers"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Len(t, list["data"], 1)
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/post-purchase-offers/"+id), nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(plain(e.ownerID), http.MethodGet, e.store("/post-purchase-offers/"+id), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

func fieldsOf(problem map[string]any) []string {
	var out []string
	list, _ := problem["errors"].([]any)
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m["field"].(string))
		}
	}
	return out
}

// Cash on delivery: the offer shows before the thank-you page, the
// confirmation waits for it, accepting adds the item (once, however often
// the form is sent), and the confirmation goes out with the new total.
func TestPostPurchaseOfferCOD(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	product, belt := e.offerProduct("Belt", "40.00", 5)
	e.setFeature("post_purchase_offers", ptrBool(true), nil)
	e.createOffer(map[string]any{"name": "Belt 20%", "product_id": product, "discount": map[string]any{"type": "percentage", "value": "20"}})

	o := e.codOrder(variant, 1)
	id, token := e.orderTokenOf(o)
	before := o["total"].(string)
	var held bool
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT receipt_held_until IS NOT NULL FROM orders WHERE id = $1`, id).Scan(&held))
	assert.True(t, held, "the confirmation waits for the offer")
	assert.Equal(t, 0, e.queued("order_confirmation"))

	s := e.shopper()
	res, _ := s.do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/checkouts/"+token+"/offer", res.Header.Get("Location"))
	res, page := s.do(http.MethodGet, "/checkouts/"+token+"/offer", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(page), "Add Belt for 20% off")
	assert.Contains(t, string(page), "QAR 32.00", "the price after the discount")
	assert.Contains(t, string(page), "added to what you pay on delivery")
	view := viewRe.FindStringSubmatch(string(page))
	require.Len(t, view, 2)

	answer := url.Values{"view": {view[1]}, "variant": {belt.variant}, "answer": {"accept"}}
	res = s.form("/checkouts/"+token+"/offer", answer)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/checkouts/"+token+"/thank-you", res.Header.Get("Location"))
	res = s.form("/checkouts/"+token+"/offer", answer) // a reload, a double click
	require.Equal(t, http.StatusSeeOther, res.StatusCode)

	after := e.order(id)
	require.Len(t, after["lines"], 2, "added once")
	added := after["lines"].([]any)[1].(map[string]any)
	assert.Equal(t, "Belt", added["title"])
	assert.Equal(t, "8.00", added["total_discount"])
	assert.NotEqual(t, before, after["total"])
	_, committed := e.levels(belt.item, belt.location)
	assert.Equal(t, 1, committed, "the item's stock is committed")
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT receipt_held_until IS NOT NULL FROM orders WHERE id = $1`, id).Scan(&held))
	assert.False(t, held)
	assert.Equal(t, 1, e.queued("order_confirmation"), "sent once the offer is answered")
	var total string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT args->'vars'->>'total' FROM river_job WHERE kind = 'notify.send'
		AND args->>'type' = 'order_confirmation' ORDER BY id DESC LIMIT 1`).Scan(&total))
	assert.Contains(t, total, after["total"].(string), "with the final total")

	var result string
	var amount int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT result, amount_added FROM post_purchase_offer_views WHERE order_id = $1`, id).Scan(&result, &amount))
	assert.Equal(t, "accepted", result)
	assert.Equal(t, int64(3200), amount)
	var events int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM order_events WHERE order_id = $1 AND message LIKE 'Added via post-purchase offer%'`, id).Scan(&events))
	assert.Equal(t, 1, events)

	res, page = s.do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(page), "Added to your order")

	status, rep := e.do(plain(e.ownerID), http.MethodGet, e.store("/analytics/reports/post_purchase_offers"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
	status, list := e.do(plain(e.ownerID), http.MethodGet, e.store("/post-purchase-offers"), nil)
	require.Equal(t, http.StatusOK, status)
	st := list["data"].([]any)[0].(map[string]any)["stats"].(map[string]any)
	assert.Equal(t, float64(1), st["accepted"])
	assert.Equal(t, "32.00", st["revenue"])
}

// Saying no shows the second offer once; saying no again goes on to the
// thank-you page, the order unchanged and the confirmation sent.
func TestPostPurchaseOfferDecline(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	product, _ := e.offerProduct("Belt", "40.00", 5)
	cheaper, _ := e.offerProduct("Socks", "10.00", 5)
	e.setFeature("post_purchase_offers", ptrBool(true), nil)
	second := e.createOffer(map[string]any{"name": "Socks", "product_id": cheaper, "status": "paused"})
	e.createOffer(map[string]any{"name": "Belt", "product_id": product, "downsell_offer_id": second["id"]})
	// A paused offer only shows as a second offer… so make it live.
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/post-purchase-offers/"+second["id"].(string)), map[string]any{"name": "Socks",
		"product_id": cheaper, "priority": -10, "version": second["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)

	o := e.codOrder(variant, 1)
	id, token := e.orderTokenOf(o)
	s := e.shopper()
	_, page := s.do(http.MethodGet, "/checkouts/"+token+"/offer", "", nil)
	assert.Contains(t, string(page), "Add Belt to your order")
	view := viewRe.FindStringSubmatch(string(page))
	require.Len(t, view, 2)
	res := s.form("/checkouts/"+token+"/offer", url.Values{"view": {view[1]}, "answer": {"decline"}})
	assert.Equal(t, "/checkouts/"+token+"/offer", res.Header.Get("Location"), "the second offer")
	assert.Equal(t, 0, e.queued("order_confirmation"), "still waiting")
	_, page = s.do(http.MethodGet, "/checkouts/"+token+"/offer", "", nil)
	assert.Contains(t, string(page), "Add Socks to your order")
	assert.Contains(t, string(page), "How about this instead?")
	view2 := viewRe.FindStringSubmatch(string(page))
	require.Len(t, view2, 2)
	res = s.form("/checkouts/"+token+"/offer", url.Values{"view": {view2[1]}, "answer": {"decline"}})
	assert.Equal(t, "/checkouts/"+token+"/thank-you", res.Header.Get("Location"))
	assert.Len(t, e.order(id)["lines"], 1)
	assert.Equal(t, 1, e.queued("order_confirmation"))
	var declined int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM post_purchase_offer_views WHERE order_id = $1 AND result = 'declined'`, id).Scan(&declined))
	assert.Equal(t, 2, declined)
	res, _ = s.do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)
}

// An offer nobody answers ends; the confirmation goes out then (the sweep).
func TestPostPurchaseOfferExpires(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	product, _ := e.offerProduct("Belt", "40.00", 5)
	e.setFeature("post_purchase_offers", ptrBool(true), nil)
	e.createOffer(map[string]any{"name": "Belt", "product_id": product})
	o := e.codOrder(variant, 1)
	id, token := e.orderTokenOf(o)
	_, err := e.owner.Exec(context.Background(), `UPDATE post_purchase_offer_views SET expires_at = now() - interval '1 second' WHERE order_id = $1`, id)
	require.NoError(t, err)
	_, err = e.owner.Exec(context.Background(), `UPDATE orders SET receipt_held_until = now() - interval '1 second' WHERE id = $1`, id)
	require.NoError(t, err)
	require.NoError(t, e.svc.Upsell.Expire(context.Background(), e.storeID))
	assert.Equal(t, 1, e.queued("order_confirmation"))
	var result string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT result FROM post_purchase_offer_views WHERE order_id = $1`, id).Scan(&result))
	assert.Equal(t, "expired", result)
	res, _ := e.shopper().do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode, "straight to the thank-you page")

	// Offers are off: nothing waits.
	e.setFeature("post_purchase_offers", ptrBool(false), nil)
	o2 := e.codOrder(variant, 1)
	var held bool
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT receipt_held_until IS NOT NULL FROM orders WHERE id = $1`, o2["id"]).Scan(&held))
	assert.False(t, held)
}

// chargingTap is Tap that can charge a card again (payments.PostPurchaseCharger).
type chargingTap struct {
	*payments.Tap
	mu      sync.Mutex
	charges map[string]int64 // idempotency key -> amount
	decline bool
}

func (g *chargingTap) ChargeAgain(_ context.Context, _ payments.Creds, _ bool, original string, p payments.Payment, key string) (payments.StatusResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.decline {
		return payments.StatusResult{}, errors.New("declined")
	}
	g.charges[key] += p.Amount
	return payments.StatusResult{State: "paid", Ref: "chg_again_" + original}, nil
}

// Card: accepting charges only the added amount, once; a declined charge
// leaves the order as it was.
func TestPostPurchaseOfferCard(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	shirt := e.stocked("Shirt", "100.00", 5)
	product, belt := e.offerProduct("Belt", "40.00", 5)
	g := &chargingTap{Tap: payments.NewTap(), charges: map[string]int64{}}
	e.svc.Payments.SetGateway(payments.ProviderTap, g)
	e.enable("tap", map[string]any{"enabled": true, "test_mode": true, "credentials": map[string]string{"secret_key": "sk_test_tap"}})
	assert.True(t, e.svc.Payments.CanChargeAgain(payments.ProviderTap))
	e.setFeature("post_purchase_offers", ptrBool(true), nil)
	offer := e.createOffer(map[string]any{"name": "Belt", "product_id": product, "discount": map[string]any{"type": "fixed_amount", "value": "10.00"}})
	offerID := uuid.MustParse(offer["id"].(string))

	// A card-paid order (as if paid through Tap).
	paid := func() uuid.UUID {
		o := e.draftOrder(shirt.variant, 1, false)
		id := uuid.MustParse(o["id"].(string))
		_, err := e.owner.Exec(context.Background(), `UPDATE orders SET payment_method = 'tap' WHERE id = $1`, id)
		require.NoError(t, err)
		_, err = e.owner.Exec(context.Background(), `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
			gateway_ref, test, actor, idempotency_key) VALUES ($1, $2, $3, 'sale', 'success', 'tap', 'card', 0, 'QAR', 'chg_1', true, 'checkout', $4)`,
			e.storeID, uuid.New(), id, "test:"+id.String())
		require.NoError(t, err)
		return id
	}
	ctx := e.storeContext()
	show := func(order uuid.UUID) uuid.UUID {
		require.NoError(t, e.tdb.WithStore(ctx, e.storeID, func(tx db.TenantTx) error {
			return e.svc.Upsell.Show(ctx, tx, checkout.OfferPick{OfferID: offerID, Until: timeIn(10)}, order)
		}))
		var view uuid.UUID
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT id FROM post_purchase_offer_views WHERE order_id = $1`, order).Scan(&view))
		return view
	}

	order := paid()
	view := show(order)
	var page *checkout.OfferPage
	require.NoError(t, e.tdb.WithStore(ctx, e.storeID, func(tx db.TenantTx) error {
		var err error
		page, err = e.svc.Upsell.Offer(ctx, tx, order)
		return err
	}))
	require.NotNil(t, page)
	assert.Equal(t, "card", page.Payment)
	assert.Equal(t, int64(3000), page.UnitFinal)
	vid := uuid.MustParse(belt.variant)
	for range 2 { // a reload sends it again
		out, err := e.svc.Upsell.Respond(ctx, order, checkout.OfferResponse{ViewID: view, Accept: true, VariantID: &vid})
		require.NoError(t, err)
		assert.Equal(t, "accepted", out.Result)
	}
	require.Len(t, g.charges, 1, "charged once")
	assert.Equal(t, int64(3000), g.charges["ppo_"+view.String()], "only the added amount")
	var received, total int64
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT total_received, total FROM orders WHERE id = $1`, order).Scan(&received, &total))
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM payment_transactions WHERE order_id = $1 AND actor = 'post_purchase'`, order).Scan(&n))
	assert.Equal(t, 1, n)
	assert.Equal(t, total, received, "the order is paid in full")
	var ref string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT charge_ref FROM post_purchase_offer_views WHERE id = $1`, view).Scan(&ref))
	assert.Equal(t, "chg_again_chg_1", ref)

	// Declined: nothing added, the buyer is told, the confirmation goes out.
	g.decline = true
	order2 := paid()
	view2 := show(order2)
	out, err := e.svc.Upsell.Respond(ctx, order2, checkout.OfferResponse{ViewID: view2, Accept: true})
	require.NoError(t, err)
	assert.Equal(t, "payment_failed", out.Result)
	var lines int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM order_lines WHERE order_id = $1`, order2).Scan(&lines))
	assert.Equal(t, 1, lines)
	_, committed := e.levels(belt.item, belt.location)
	assert.Equal(t, 1, committed, "the declined item's stock went back")
}

func timeIn(minutes int) time.Time { return time.Now().Add(time.Duration(minutes) * time.Minute) }

package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *shopper) app(method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	return s.json(method, path, body, sfHeader, "1", "Origin", "https://shop.sooquna.test")
}

func (e *env) queuedEmails(typ string) []map[string]any {
	e.t.Helper()
	rows, err := e.owner.Query(context.Background(), `SELECT args FROM river_job WHERE kind = 'notify.send' AND args->>'type' = $1 ORDER BY id`, typ)
	require.NoError(e.t, err)
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		require.NoError(e.t, rows.Scan(&raw))
		var m map[string]any
		require.NoError(e.t, json.Unmarshal(raw, &m))
		out = append(out, m)
	}
	return out
}

func TestWishlistAndReviews(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	var productID, handle string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT p.id::text, p.handle FROM variants v JOIN products p ON p.id = v.product_id WHERE v.id = $1`,
		variant).Scan(&productID, &handle))
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	s := e.storefront()

	// Off: nothing on the page, the API answers 404.
	_, page := s.page("/products/" + handle)
	assert.NotContains(t, page, "wishlist.js")
	assert.NotContains(t, page, "data-wishlist-toggle")
	assert.NotContains(t, page, `id="reviews"`)
	status, _ := s.app(http.MethodGet, "/apps/wishlist", nil)
	assert.Equal(t, http.StatusNotFound, status)

	e.setFeature("wishlist", ptrBool(true), nil)
	e.setFeature("reviews", ptrBool(true), nil)
	_, page = s.page("/products/" + handle)
	assert.Contains(t, page, "wishlist.js")
	assert.Contains(t, page, `data-wishlist-toggle data-product-id="`+productID+`"`)
	assert.Contains(t, page, `id="reviews"`)
	assert.Contains(t, page, "Be the first to review")

	// Guests: a browser list, shown on /wishlist?ids=.
	status, out := s.app(http.MethodGet, "/apps/wishlist", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, false, out["signed_in"])
	status, _ = s.app(http.MethodPost, "/apps/wishlist", map[string]any{"product_id": productID})
	assert.Equal(t, http.StatusUnauthorized, status, "guests keep theirs in the browser")
	_, wl := s.page("/wishlist?ids=" + productID)
	assert.Contains(t, wl, "Checkout Tee")
	res, _ := s.do(http.MethodPost, "/apps/wishlist", "application/json", strings.NewReader(`{}`))
	assert.Equal(t, http.StatusForbidden, res.StatusCode, "the storefront header is required")

	// Signed in: the guest list merges into the account.
	s.signIn(e, "wish@example.com")
	status, out = s.app(http.MethodPost, "/apps/wishlist/merge", map[string]any{"items": []any{map[string]any{"product_id": productID},
		map[string]any{"product_id": "00000000-0000-7000-8000-000000000000"}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["items"], 1, "unknown products are skipped")
	status, wl = s.page("/wishlist")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, wl, "Checkout Tee")
	assert.Contains(t, wl, `data-wishlist-item="`+productID+`"`)
	status, mw := e.do(plain(e.ownerID), http.MethodGet, e.store("/features/wishlist/insights"), nil)
	require.Equal(t, http.StatusOK, status, "%v", mw)
	assert.Equal(t, float64(1), mw["data"].([]any)[0].(map[string]any)["saves"])
	status, out = s.app(http.MethodDelete, "/apps/wishlist/"+productID, nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Empty(t, out["items"])
	status, acc := s.page("/account")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, acc, `href="/wishlist"`, "the account links the wishlist while it's on")

	// Reviews: 4-5 stars publish (the default rule); lower waits.
	guest := e.storefront()
	status, out = guest.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 5, "title": "Lovely",
		"body": "Soft and fits well.", "name": "Mariam", "email": "mariam@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "published", out["status"])
	assert.Equal(t, false, out["verified_buyer"])
	status, out = guest.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 2, "body": "Too small",
		"name": "Ali", "email": "ali@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "pending", out["status"])
	pendingID := out["id"].(string)
	status, out = guest.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 5, "name": "Ali", "email": "ali@example.com"})
	assert.Equal(t, http.StatusConflict, status, "one review per person: %v", out)
	status, out = guest.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 9, "name": "X", "email": "x@example.com"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = guest.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 5, "name": "Bot", "email": "b@example.com", "website": "http://spam"})
	assert.Equal(t, http.StatusAccepted, status, "honeypot: %v", out)
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM product_reviews WHERE store_id = $1`, e.storeID).Scan(&n))
	assert.Equal(t, 2, n, "the bot's review isn't kept")

	// The product shows the published average; search engines get it too.
	e.drainEvents()
	_, page = guest.page("/products/" + handle)
	assert.Contains(t, page, "Soft and fits well.")
	assert.NotContains(t, page, "Too small")
	assert.Contains(t, page, `"aggregateRating":{"@type":"AggregateRating"`)
	assert.Contains(t, page, `"ratingValue":5`)

	// Moderation publishes the pending one; the average follows.
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/reviews?status=pending"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(1), out["counts"].(map[string]any)["pending"])
	status, out = e.do(plain(e.ownerID), http.MethodPatch, e.store("/reviews/"+pendingID), map[string]any{"status": "published", "reply": "Sorry! We'll swap it."})
	require.Equal(t, http.StatusOK, status, "%v", out)
	var rating float64
	var count int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT rating::float8, rating_count FROM products WHERE id = $1`, productID).Scan(&rating, &count))
	assert.Equal(t, 3.5, rating)
	assert.Equal(t, 2, count)
	status, out = guest.app(http.MethodPost, "/apps/reviews/"+pendingID+"/vote", map[string]any{"helpful": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(1), out["helpful_count"])

	// A buyer's review is verified, once the order line was fulfilled (specs-v2/48).
	o := e.codOrder(variant, 1) // noor@example.com
	buyer := e.storefront()
	buyer.signIn(e, "noor@example.com")
	status, out = buyer.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 4, "body": "Good"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, false, out["verified_buyer"], "not yet: nothing was sent")
	_, err := e.owner.Exec(context.Background(), `DELETE FROM product_reviews WHERE id = $1`, out["id"])
	require.NoError(t, err)
	status, ful := e.do(plain(e.ownerID), http.MethodPost, e.store("/orders/"+o["id"].(string)+"/fulfillments"), map[string]any{"fulfillment_order_id": firstFO(o)["id"]})
	require.Equal(t, http.StatusCreated, status, "%v", ful)
	status, out = buyer.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 4, "body": "Good"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, true, out["verified_buyer"])

	// Reviews off: the section and stars go, the API closes.
	e.setFeature("reviews", ptrBool(false), nil)
	e.drainEvents()
	_, page = guest.page("/products/" + handle)
	assert.NotContains(t, page, `id="reviews"`)
	assert.NotContains(t, page, "aggregateRating")
	status, _ = guest.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 5, "name": "Late", "email": "late@example.com"})
	assert.Equal(t, http.StatusNotFound, status)
}

func TestCODConfirmationAndReturns(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	owner := plain(e.ownerID)

	// A COD order waits for the customer, on hold.
	o := e.codOrder(variant, 1)
	id := o["id"].(string)
	e.drainEvents()
	o = e.order(id)
	assert.Equal(t, "pending", o["cod_status"])
	assert.Equal(t, "on_hold", o["fulfillment_status"])
	assert.Equal(t, "awaiting_confirmation", o["fulfillment_orders"].([]any)[0].(map[string]any)["hold_reason"])
	require.Len(t, e.queuedEmails("cod_confirmation"), 1)
	var token string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT token FROM orders WHERE id = $1`, id).Scan(&token))
	s := e.storefront()
	_, page := s.page("/orders/" + token)
	assert.Contains(t, page, "Please confirm your order")
	assert.Contains(t, page, "/apps/cod/"+token+"/confirm")

	// The customer confirms: fulfilment can start.
	status, out := s.app(http.MethodPost, "/apps/cod/"+token+"/confirm", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	o = e.order(id)
	assert.Equal(t, "confirmed", o["cod_status"])
	assert.Equal(t, "unfulfilled", o["fulfillment_status"])
	_, page = s.page("/orders/" + token)
	assert.Contains(t, page, "Order confirmed")

	// Another one the customer cancels instead.
	o2 := e.codOrder(variant, 1)
	e.drainEvents()
	var token2 string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT token FROM orders WHERE id = $1`, o2["id"]).Scan(&token2))
	status, out = s.app(http.MethodPost, "/apps/cod/"+token2+"/decline", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	o2 = e.order(o2["id"].(string))
	assert.Equal(t, "cancelled", o2["state"])
	assert.Equal(t, "declined", o2["cod_status"])

	// Staff can confirm after a call.
	o3 := e.codOrder(variant, 1)
	e.drainEvents()
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+o3["id"].(string)+"/cod-confirm"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "confirmed", e.order(o3["id"].(string))["cod_status"])

	// Returns: fulfil the first order, then the customer asks.
	e.setFeature("returns_requests", ptrBool(true), nil)
	o = e.order(id)
	fo := o["fulfillment_orders"].([]any)[0].(map[string]any)
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/fulfillments"), map[string]any{"fulfillment_order_id": fo["id"]})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	_, page = s.page("/orders/" + token)
	assert.Contains(t, page, "Return or exchange items")
	line := o["lines"].([]any)[0].(map[string]any)
	status, out = s.app(http.MethodPost, "/apps/returns/"+token, map[string]any{"kind": "refund", "note": "Too small",
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 2, "reason": "size_too_small"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "only what was delivered: %v", out)
	status, out = s.app(http.MethodPost, "/apps/returns/"+token, map[string]any{"kind": "refund",
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1, "reason": "nope"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a reason from the list: %v", out)
	status, rr := s.app(http.MethodPost, "/apps/returns/"+token, map[string]any{"kind": "refund", "note": "Too small",
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1, "reason": "size_too_small"}}})
	require.Equal(t, http.StatusCreated, status, "%v", rr)
	assert.Equal(t, o["name"].(string)+"-R1", rr["name"])
	status, out = s.app(http.MethodPost, "/apps/returns/"+token, map[string]any{"kind": "refund",
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1, "reason": "size_too_small"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "already requested: %v", out)

	// Staff approve (the customer is emailed), receive, close.
	rid := rr["id"].(string)
	status, rr = e.do(owner, http.MethodPost, e.store("/returns/"+rid), map[string]any{"action": "approve", "instructions": "Drop it at our West Bay shop.",
		"notify_customer": true, "version": rr["version"]})
	require.Equal(t, http.StatusOK, status, "%v", rr)
	assert.Equal(t, "approved", rr["status"])
	require.Len(t, e.queuedEmails("return_approved"), 1)
	status, rr = e.do(owner, http.MethodPost, e.store("/returns/"+rid), map[string]any{"action": "decline", "reason": "x", "version": rr["version"]})
	assert.Equal(t, http.StatusConflict, status, "%v", rr)
	status, rr = e.do(owner, http.MethodGet, e.store("/returns/"+rid), nil)
	require.Equal(t, http.StatusOK, status)
	status, rr = e.do(owner, http.MethodPost, e.store("/returns/"+rid), map[string]any{"action": "receive", "version": rr["version"]})
	require.Equal(t, http.StatusOK, status, "%v", rr)
	status, rr = e.do(owner, http.MethodPost, e.store("/returns/"+rid), map[string]any{"action": "close", "version": rr["version"]})
	require.Equal(t, http.StatusOK, status, "%v", rr)
	assert.Equal(t, "closed", rr["status"])
	status, list := e.do(owner, http.MethodGet, e.store("/orders/"+id+"/returns"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, list["data"], 1)

	// A review request goes out after fulfilment (when reviews are on).
	e.setFeature("reviews", ptrBool(true), nil)
	o4 := e.codOrder(variant, 1)
	e.drainEvents()
	_, err := e.owner.Exec(context.Background(), `UPDATE orders SET cod_status = 'confirmed' WHERE id = $1`, o4["id"])
	require.NoError(t, err)
	_, err = e.owner.Exec(context.Background(), `UPDATE fulfillment_orders SET status = 'open', hold_reason = NULL WHERE order_id = $1`, o4["id"])
	require.NoError(t, err)
	o4 = e.order(o4["id"].(string))
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+o4["id"].(string)+"/fulfillments"),
		map[string]any{"fulfillment_order_id": o4["fulfillment_orders"].([]any)[0].(map[string]any)["id"]})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	e.drainEvents()
	var due int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM review_requests WHERE order_id = $1`, o4["id"]).Scan(&due))
	assert.Equal(t, 1, due)
}

func TestBackInStockAndGiftMessages(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	var productID, handle, item, loc string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT p.id::text, p.handle, v.inventory_item_id::text, l.location_id::text
		FROM variants v JOIN products p ON p.id = v.product_id JOIN inventory_levels l ON l.inventory_item_id = v.inventory_item_id
		WHERE v.id = $1 LIMIT 1`, variant).Scan(&productID, &handle, &item, &loc))
	e.setFeature("back_in_stock", ptrBool(true), nil)
	s := e.storefront()

	// In stock: no sign-ups.
	status, out := s.app(http.MethodPost, "/apps/back-in-stock", map[string]any{"variant_id": variant, "email": "fan@example.com"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// Sold out: sign up, then restock sends the alert once.
	status, out = e.adjust("bis-1", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "set": 0})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, page := s.page("/products/" + handle)
	assert.Contains(t, page, "<back-in-stock")
	status, out = s.app(http.MethodPost, "/apps/back-in-stock", map[string]any{"variant_id": variant, "email": "fan@example.com", "accepts_marketing": true})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, _ = s.app(http.MethodPost, "/apps/back-in-stock", map[string]any{"variant_id": variant, "email": "fan@example.com"})
	assert.Equal(t, http.StatusCreated, status, "signing up twice is fine")
	status, out = s.app(http.MethodPost, "/apps/back-in-stock", map[string]any{"variant_id": variant, "phone": "+97455000000"})
	assert.Equal(t, http.StatusCreated, status, "WhatsApp allowed by the default option: %v", out)
	status, d := e.do(plain(e.ownerID), http.MethodGet, e.store("/features/back_in_stock/insights"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(2), d["data"].([]any)[0].(map[string]any)["waiting"])
	e.drainEvents()
	assert.Empty(t, e.queuedEmails("back_in_stock"))
	status, out = e.adjust("bis-2", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "set": 4})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	alerts := e.queuedEmails("back_in_stock")
	require.Len(t, alerts, 1, "email (WhatsApp isn't connected here)")
	assert.Contains(t, alerts[0]["link"], "/apps/back-in-stock/", "a tracked link to the cart")
	assert.Contains(t, alerts[0]["unsubscribe"], "/unsubscribe")
	var pending int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM stock_notifications WHERE status = 'waiting' AND store_id = $1`, e.storeID).Scan(&pending))
	assert.Equal(t, 0, pending, "each is told once")

	// Gift messages: offered at checkout while on, kept on the order.
	sh := e.shopper()
	sh.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := sh.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := sh.api(http.MethodPatch, token, "", map[string]any{"gift": true, "gift_message": "Happy Eid!"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "off by default: %v", view)
	e.setFeature("gift_message", ptrBool(true), map[string]any{"max_length": 20})
	status, view = sh.api(http.MethodPatch, token, "", map[string]any{"gift": true, "gift_message": strings.Repeat("x", 30)})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", view)
	status, view = sh.api(http.MethodPatch, token, "", map[string]any{"gift": true, "gift_message": "Happy Eid!"})
	require.Equal(t, http.StatusOK, status, "%v", view)
	res, html := sh.do(http.MethodGet, "/checkouts/"+token, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(html), "Happy Eid!")

	// Bestsellers get their badge.
	e.setFeature("product_badges", ptrBool(true), nil)
	o := e.codOrder(variant, 2)
	require.NoError(t, e.svc.Engage.RankNow(context.Background(), e.storeID))
	_, coll := s.page("/collections/all")
	assert.Contains(t, coll, "Bestseller")
	_ = o
}

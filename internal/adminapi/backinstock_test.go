package adminapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Restocks alert in batches sized to the stock (FIFO); the alert's links
// record clicks and lead to checkout; unsubscribing stops it; an order
// within 7 days converts; later batches follow while stock remains.
func TestBackInStockBatches(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	var item, loc string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT v.inventory_item_id::text, l.location_id::text
		FROM variants v JOIN inventory_levels l ON l.inventory_item_id = v.inventory_item_id WHERE v.id = $1 LIMIT 1`, variant).Scan(&item, &loc))
	e.setFeature("back_in_stock", ptrBool(true), map[string]any{"batch_multiplier": 3})
	status, out := e.adjust("bisb-0", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "set": 0})
	require.Equal(t, http.StatusOK, status, "%v", out)
	s := e.storefront()
	emails := []string{"noor@example.com"}
	for i := 1; i <= 7; i++ {
		emails = append(emails, fmt.Sprintf("fan%d@example.com", i))
	}
	for i, m := range emails {
		if i < 2 { // the form (rate limited per visitor), then the rest directly
			status, out := s.app(http.MethodPost, "/apps/back-in-stock", map[string]any{"variant_id": variant, "email": m})
			require.Equal(t, http.StatusCreated, status, "%v", out)
			continue
		}
		_, err := e.owner.Exec(context.Background(), `INSERT INTO stock_notifications (store_id, id, product_id, variant_id, contact_type, contact_value, created_at)
			SELECT store_id, gen_random_uuid(), product_id, id, 'email', $2, now() + make_interval(secs => $3) FROM variants WHERE id = $1`, variant, m, i)
		require.NoError(t, err)
	}
	var hooks int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM river_job WHERE args::text LIKE '%back_in_stock_subscription.created%'`).Scan(&hooks))
	assert.Positive(t, hooks, "the subscription event for webhooks")
	e.drainEvents()

	// 2 back × 3 = the first 6 in line.
	status, out = e.adjust("bisb-1", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "set": 2})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	alerts := e.queuedEmails("back_in_stock")
	require.Len(t, alerts, 6)
	waiting := func() []string {
		rows, err := e.owner.Query(context.Background(), `SELECT contact_value FROM stock_notifications WHERE status = 'waiting' ORDER BY created_at`)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			require.NoError(t, rows.Scan(&v))
			out = append(out, v)
		}
		return out
	}
	assert.Equal(t, []string{"fan6@example.com", "fan7@example.com"}, waiting(), "oldest first")
	assert.Contains(t, alerts[0]["vars"].(map[string]any)["price"], "QAR")

	// The first alert's links.
	link, err := url.Parse(alerts[0]["link"].(string))
	require.NoError(t, err)
	res, _ := s.do(http.MethodGet, link.Path, "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	cart := res.Header.Get("Location")
	assert.True(t, strings.HasPrefix(cart, "/cart/add?"), cart)
	res, _ = s.do(http.MethodGet, cart, "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/checkout", res.Header.Get("Location"), "straight to checkout")
	cartJS, _ := s.json(http.MethodGet, "/cart.js", nil)
	assert.Equal(t, http.StatusOK, cartJS)
	var clicked int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM stock_notifications WHERE clicked_at IS NOT NULL`).Scan(&clicked))
	assert.Equal(t, 1, clicked)

	unsub, err := url.Parse(alerts[1]["unsubscribe"].(string))
	require.NoError(t, err)
	status, page := s.page(unsub.Path)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, "Stop this alert?", "a GET only asks (mail scanners)")
	res = s.form(unsub.Path, url.Values{})
	assert.Equal(t, http.StatusOK, res.StatusCode)
	var cancelled int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM stock_notifications WHERE status = 'cancelled'`).Scan(&cancelled))
	assert.Equal(t, 1, cancelled)

	// noor@example.com was alerted first and orders now: a conversion.
	e.codOrder(variant, 1)
	e.drainEvents()
	var converted string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT contact_value FROM stock_notifications WHERE status = 'converted'`).Scan(&converted))
	assert.Equal(t, "noor@example.com", converted)

	// A day later, stock is still there: the next batch.
	_, err = e.owner.Exec(context.Background(), `UPDATE stock_notifications SET notified_at = notified_at - interval '25 hours' WHERE notified_at IS NOT NULL`)
	require.NoError(t, err)
	require.NoError(t, e.svc.Engage.RebatchNow(context.Background(), e.storeID))
	assert.Empty(t, waiting(), "1 unit left × 3 covers the last 2")

	// Admin: the demand list, send now, export, the report.
	status, d := e.do(plain(e.ownerID), http.MethodGet, e.store("/features/back_in_stock/insights"), nil)
	require.Equal(t, http.StatusOK, status)
	row := d["data"].([]any)[0].(map[string]any)
	assert.Equal(t, float64(1), row["clicked"])
	assert.Equal(t, float64(1), row["converted"])
	status, sent := e.do(plain(e.ownerID), http.MethodPost, e.store("/features/back_in_stock/variants/"+variant+"/send"), map[string]any{})
	require.Equal(t, http.StatusOK, status, "%v", sent)
	assert.Equal(t, float64(0), sent["notified"], "nobody left waiting")
	code, csv := e.raw(http.MethodGet, e.store("/features/back_in_stock/export"), "", nil)
	require.Equal(t, http.StatusOK, code)
	assert.Contains(t, string(csv), "noor@example.com")
	assert.Contains(t, string(csv), "converted")
	status, rep := e.do(plain(e.ownerID), http.MethodGet, e.store("/analytics/reports/back_in_stock_alerts"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
}

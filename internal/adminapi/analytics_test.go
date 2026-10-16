package adminapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/analytics"
)

// collect posts storefront events like the tracker script.
func (s *shopper) collect(events ...map[string]any) int {
	s.t.Helper()
	raw, _ := json.Marshal(map[string]any{"events": events})
	res, _ := s.do(http.MethodPost, "/.sooquna/e", "text/plain", strings.NewReader(string(raw)), "User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) Safari/604.1",
		"CF-IPCountry", "QA", "CF-IPCity", "Doha")
	return res.StatusCode
}

func TestAnalytics(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	var productID, handle string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT p.id::text, p.handle FROM variants v JOIN products p ON p.id = v.product_id WHERE v.id = $1`,
		variant).Scan(&productID, &handle))
	owner := plain(e.ownerID)

	// The storefront carries the tracker (and the banner, regions by default).
	s := e.storefront()
	_, page := s.page("/products/" + handle)
	assert.Contains(t, page, "/.sooquna/a.js")
	assert.Contains(t, page, "/.sooquna/consent.js")
	assert.Contains(t, page, `"product_id":"`+productID+`"`)
	assert.NotContains(t, page, "/.sooquna/pixels.js", "no pixels configured")

	// A visit from Instagram on a phone, a search, a view, an add to cart.
	assert.Equal(t, http.StatusNoContent, s.collect(
		map[string]any{"type": "page_viewed", "path": "/", "url": "https://shop.sooquna.test/?utm_source=instagram&utm_medium=social&utm_campaign=eid",
			"referrer": "https://l.instagram.com/"},
		map[string]any{"type": "product_viewed", "path": "/products/" + handle, "product_id": productID, "value": 5000},
		map[string]any{"type": "search_submitted", "path": "/search", "query": "Linen"}))
	require.NotNil(t, s.cookies[analytics.SessionCookie], "a first-party session cookie (Qatar: no banner needed)")
	status, out := s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 2})
	require.Equal(t, http.StatusOK, status, "%v", out)
	// Bots are dropped.
	res, _ := s.do(http.MethodPost, "/.sooquna/e", "text/plain", strings.NewReader(`{"events":[{"type":"page_viewed"}]}`), "User-Agent", "Googlebot/2.1")
	assert.Equal(t, http.StatusNoContent, res.StatusCode)
	// EU visitors without consent get no cookies (a daily hash instead).
	eu := e.storefront()
	raw, _ := json.Marshal(map[string]any{"events": []any{map[string]any{"type": "page_viewed", "path": "/"}}})
	res, _ = eu.do(http.MethodPost, "/.sooquna/e", "text/plain", strings.NewReader(string(raw)), "User-Agent", "Mozilla/5.0 (Windows NT 10.0) Chrome/120", "CF-IPCountry", "DE")
	assert.Equal(t, http.StatusNoContent, res.StatusCode)
	assert.Nil(t, eu.cookies[analytics.SessionCookie])
	require.NoError(t, e.svc.Analytics.Flush(context.Background()))

	// Checkout through the same session: the order is attributed to Instagram.
	res, _ = s.do(http.MethodGet, "/checkout", "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	var codVersion int
	_ = e.owner.QueryRow(context.Background(), `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&codVersion)
	e.enable("cod", map[string]any{"enabled": true, "version": codVersion})
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "buyer@example.com", "phone": "+97455000001",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Sara", "last_name": "K", "city": "Doha", "address1": "Street 1"}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	res, _ = s.do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.NoError(t, e.svc.Analytics.Flush(context.Background()))
	e.drainEvents()
	require.NoError(t, e.svc.Analytics.RebuildStore(context.Background(), e.storeID))

	var channel, campaign string
	var total int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT channel, utm_campaign, total FROM fact_orders WHERE store_id = $1`, e.storeID).
		Scan(&channel, &campaign, &total))
	assert.Equal(t, "social", channel)
	assert.Equal(t, "eid", campaign)
	assert.Equal(t, int64(11500), total, "2 × 50 + 15 shipping")

	// The dashboard: sales reconcile with the orders, the funnel is complete.
	status, d := e.do(owner, http.MethodGet, e.store("/analytics/dashboard"), nil)
	require.Equal(t, http.StatusOK, status, "%v", d)
	m := d["metrics"].(map[string]any)
	assert.Equal(t, 115.0, m["total_sales"].(map[string]any)["value"])
	assert.Equal(t, 1.0, m["orders"].(map[string]any)["value"])
	assert.Equal(t, 2.0, m["sessions"].(map[string]any)["value"], "the Qatar shopper and the EU visitor")
	funnel := d["funnel"].([]any)
	assert.Equal(t, float64(1), funnel[1].(map[string]any)["count"], "added to cart")
	assert.Equal(t, float64(1), funnel[2].(map[string]any)["count"], "reached checkout")
	assert.Equal(t, float64(1), funnel[3].(map[string]any)["count"], "converted")
	assert.Equal(t, "social", d["by_channel"].([]any)[0].(map[string]any)["key"])
	assert.Equal(t, "linen", d["top_searches"].([]any)[0].(map[string]any)["key"])

	// Reports: catalog, a run, exports.
	status, cat := e.do(owner, http.MethodGet, e.store("/analytics/reports"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Greater(t, len(cat["data"].([]any)), 30)
	status, rep := e.do(owner, http.MethodGet, e.store("/analytics/reports/sales_by_product"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
	row := rep["rows"].([]any)[0].([]any)
	assert.Equal(t, "Checkout Tee", row[0])
	assert.Equal(t, float64(2), row[2], "units")
	assert.Equal(t, 100.0, row[6], "net sales (no tax here)")
	status, rep = e.do(owner, http.MethodGet, e.store("/analytics/reports/sales_over_time?group_by=month"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
	assert.Equal(t, "month", rep["group_by"])
	assert.Equal(t, 115.0, rep["totals"].([]any)[8])
	for _, key := range []string{"finance_summary", "taxes", "cod_reconciliation", "orders_over_time", "fulfillment_time", "delivery_performance",
		"new_vs_returning", "customer_cohorts", "stock_on_hand", "sell_through", "abc_analysis", "low_stock", "conversion_over_time", "sessions_by_utm",
		"landing_pages", "product_views", "cart_abandonment", "web_vitals", "marketing_attribution", "returns_by_reason", "cod_refusals", "gross_profit",
		"inventory_valuation", "customer_lifetime", "at_risk_customers", "discount_performance", "sales_by_collection"} {
		status, rep = e.do(owner, http.MethodGet, e.store("/analytics/reports/"+key), nil)
		assert.Equal(t, http.StatusOK, status, "%s: %v", key, rep)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/analytics/reports/sales_by_product/export?format=xlsx"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "PK", rec.Body.String()[:2], "an xlsx (zip)")

	// Staff without analytics can't see it.
	staff := e.addStaff("cashier@example.com", map[string]any{"permissions": []string{"orders.view"}})
	status, _ = e.do(plain(staff), http.MethodGet, e.store("/analytics/dashboard"), nil)
	assert.Equal(t, http.StatusForbidden, status)

	// Live view.
	status, live := e.do(owner, http.MethodGet, e.store("/analytics/live"), nil)
	require.Equal(t, http.StatusOK, status, "%v", live)
	assert.Equal(t, float64(2), live["visitors"])
	assert.Equal(t, float64(1), live["purchased"])
	var countries []string
	for _, l := range live["locations"].([]any) {
		countries = append(countries, l.(map[string]any)["key"].(string))
	}
	assert.ElementsMatch(t, []string{"DE", "QA"}, countries)

	// A report schedule.
	status, sch := e.do(owner, http.MethodPost, e.store("/analytics/schedules"), map[string]any{"report": "sales_by_product", "period": "last_7_days",
		"frequency": "weekly", "recipients": []string{"Owner@Example.com"}})
	require.Equal(t, http.StatusCreated, status, "%v", sch)
	assert.Equal(t, []any{"owner@example.com"}, sch["recipients"])
}

func TestServerSideConversions(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	owner := plain(e.ownerID)
	var mu sync.Mutex
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		got = append(got, map[string]any{"path": r.URL.Path, "query": r.URL.RawQuery, "body": body})
		mu.Unlock()
		_, _ = w.Write([]byte(`{"events_received":1}`))
	}))
	t.Cleanup(srv.Close)
	e.svc.Analytics.SetConversionBase("meta", srv.URL)

	status, out := e.do(owner, http.MethodPut, e.store("/customer-events/integrations/meta"), map[string]any{"enabled": true,
		"config": map[string]any{"pixel_id": "bad"}, "version": 0})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPut, e.store("/customer-events/integrations/meta"), map[string]any{"enabled": true,
		"config": map[string]any{"pixel_id": "123456789012345"}, "secrets": map[string]any{"access_token": strings.Repeat("A", 60)}, "version": 0})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["server_side"])
	assert.NotContains(t, out["config"], "access_token")

	// Pages load the pixel; custom pixels run in the sandbox.
	status, px := e.do(owner, http.MethodPost, e.store("/customer-events/custom-pixels"), map[string]any{"name": "Affiliate",
		"code": "analytics.subscribe('checkout_completed', function (e) { fetch('https://aff.example/c?o=' + e.data.order_id) });", "enabled": true})
	require.Equal(t, http.StatusOK, status, "%v", px)
	s := e.storefront()
	_, page := s.page("/")
	assert.Contains(t, page, "/.sooquna/pixels.js")
	assert.Contains(t, page, `"meta":"123456789012345"`)
	assert.NotContains(t, page, strings.Repeat("A", 60), "the token never reaches the browser")
	res, body := s.do(http.MethodGet, "/.sooquna/sandbox", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(body), "aff.example")
	assert.Contains(t, res.Header.Get("Content-Security-Policy"), "default-src 'none'")

	// A purchase goes to Meta server-side, once, with the order id as event id.
	o := e.codOrder(variant, 1)
	e.drainEvents()
	e.drainEvents()
	rows, err := e.owner.Query(context.Background(), `SELECT id, args FROM river_job WHERE kind = 'analytics.conversion' ORDER BY id`)
	require.NoError(t, err)
	var jobs []analytics.ConversionArgs
	var jobIDs []int64
	for rows.Next() {
		var id int64
		var raw []byte
		require.NoError(t, rows.Scan(&id, &raw))
		var a analytics.ConversionArgs
		require.NoError(t, json.Unmarshal(raw, &a))
		jobs = append(jobs, a)
		jobIDs = append(jobIDs, id)
	}
	rows.Close()
	require.Len(t, jobs, 1)
	w := &analytics.ConversionWorker{Analytics: e.svc.Analytics}
	require.NoError(t, w.Work(context.Background(), &river.Job[analytics.ConversionArgs]{JobRow: &rivertype.JobRow{ID: jobIDs[0]}, Args: jobs[0]}))
	require.Len(t, got, 1)
	assert.Equal(t, "/123456789012345/events", got[0]["path"])
	ev := got[0]["body"].(map[string]any)["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "Purchase", ev["event_name"])
	assert.Equal(t, o["id"], ev["event_id"], "dedupes with the browser pixel")
	assert.Equal(t, 65.0, ev["custom_data"].(map[string]any)["value"])
	em := ev["user_data"].(map[string]any)["em"].([]any)[0].(string)
	assert.Len(t, em, 64, "hashed email, never plain")
	var sent string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM conversion_events WHERE store_id = $1`, e.storeID).Scan(&sent))
	assert.Equal(t, "sent", sent)
}

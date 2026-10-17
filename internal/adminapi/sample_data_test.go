package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/sample"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
)

// productUpdate turns a product read into an update body.
func productUpdate(p map[string]any) map[string]any {
	keep := func(m map[string]any, keys ...string) map[string]any {
		out := map[string]any{}
		for _, k := range keys {
			if v, ok := m[k]; ok {
				out[k] = v
			}
		}
		return out
	}
	out := keep(p, "title", "handle", "body_html", "status", "product_type", "vendor", "tags", "published", "version")
	var opts, vars []map[string]any
	for _, o := range p["options"].([]any) {
		opts = append(opts, keep(o.(map[string]any), "name", "values"))
	}
	for _, v := range p["variants"].([]any) {
		vars = append(vars, keep(v.(map[string]any), "id", "options", "sku", "barcode", "price", "compare_at_price", "weight", "weight_unit",
			"inventory_policy", "image_media_id", "taxable", "requires_shipping"))
	}
	out["options"], out["variants"] = opts, vars
	return out
}

func storeRow(e *env) storedb.Store {
	return storedb.Store{ID: e.storeID, Name: "Shop", Country: "QA", Currency: "QAR", PrimaryLocale: "en"}
}

func storeParams() store.ProvisionParams { return store.ProvisionParams{} }

// runSampleJobs runs the queued sample-data jobs (seed, remove, reports).
func (e *env) runSampleJobs() {
	e.t.Helper()
	ctx := context.Background()
	for range 10 {
		var id int64
		var kind string
		var raw []byte
		err := e.owner.QueryRow(ctx, `SELECT id, kind, args FROM river_job WHERE kind LIKE 'sample.%' ORDER BY id LIMIT 1`).Scan(&id, &kind, &raw)
		if err != nil {
			return
		}
		job := &rivertype.JobRow{Attempt: 1, MaxAttempts: 3}
		switch kind {
		case "sample.seed":
			var a sample.SeedArgs
			require.NoError(e.t, json.Unmarshal(raw, &a))
			require.NoError(e.t, (&sample.SeedWorker{Sample: e.svc.Sample}).Work(ctx, &river.Job[sample.SeedArgs]{JobRow: job, Args: a}))
		case "sample.remove":
			var a sample.RemoveArgs
			require.NoError(e.t, json.Unmarshal(raw, &a))
			require.NoError(e.t, (&sample.RemoveWorker{Sample: e.svc.Sample}).Work(ctx, &river.Job[sample.RemoveArgs]{JobRow: job, Args: a}))
		case "sample.reports":
			var a sample.ReportsArgs
			require.NoError(e.t, json.Unmarshal(raw, &a))
			require.NoError(e.t, (&sample.ReportsWorker{Sample: e.svc.Sample}).Work(ctx, &river.Job[sample.ReportsArgs]{JobRow: job, Args: a}))
		}
		_, err = e.owner.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, id)
		require.NoError(e.t, err)
	}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	require.NoError(e.t, e.owner.QueryRow(context.Background(), q, args...).Scan(&n), q)
	return n
}

func TestSampleData(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.location("Doha warehouse")
	_, err := e.owner.Exec(ctx, `INSERT INTO store_settings (store_id) VALUES ($1) ON CONFLICT DO NOTHING`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, e.svc.Content.ProvisioningStep().Run(ctx, storeRow(e), storeParams()))
	// An app listening for orders and products: sample data must never reach it.
	_, err = e.owner.Exec(ctx, `INSERT INTO webhook_subscriptions (store_id, id, topic, endpoint, api_version) VALUES
		($1, $2, 'orders/create', 'https://hooks.example.com/o', '2026-10'), ($1, $3, 'products/create', 'https://hooks.example.com/p', '2026-10')`,
		e.storeID, ids.New(), ids.New())
	require.NoError(t, err)
	owner := plain(e.ownerID)

	status, out := e.do(owner, http.MethodGet, e.store("/sample-data"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, false, out["present"])
	assert.Equal(t, true, out["can_add"])

	status, out = e.do(owner, http.MethodPost, e.store("/sample-data"), map[string]any{"industry": "fashion"})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/sample-data"), map[string]any{"industry": "fashion"})
	require.Equal(t, http.StatusConflict, status, "one batch at a time: %v", out)
	e.runSampleJobs()
	e.drainEvents()

	status, out = e.do(owner, http.MethodGet, e.store("/sample-data"), nil)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, true, out["present"], "%v", out)
	batch := out["batch"].(map[string]any)
	require.Equal(t, "ready", batch["status"], "%v", batch)
	counts := batch["counts"].(map[string]any)
	assert.EqualValues(t, 24, counts["product"])
	assert.EqualValues(t, 25, counts["customer"])
	assert.EqualValues(t, 4, counts["collection"])
	assert.EqualValues(t, 3, counts["page"])
	assert.EqualValues(t, 3, counts["article"])
	assert.EqualValues(t, 2, counts["discount"])
	assert.GreaterOrEqual(t, counts["order"], float64(36))

	// Realistic: every flagged, varied statuses, two months of history,
	// stock left consistent with the ledger, translated, @example.com only.
	assert.Equal(t, 24, e.count(`SELECT count(*) FROM products WHERE is_sample AND deleted_at IS NULL`))
	assert.Zero(t, e.count(`SELECT count(*) FROM customers WHERE is_sample AND email NOT LIKE '%@example.com'`))
	assert.Positive(t, e.count(`SELECT count(*) FROM orders WHERE is_sample AND financial_status = 'paid' AND fulfillment_status = 'fulfilled'`))
	assert.Positive(t, e.count(`SELECT count(*) FROM orders WHERE is_sample AND payment_method = 'cod' AND financial_status = 'pending'`))
	assert.Positive(t, e.count(`SELECT count(*) FROM orders WHERE is_sample AND financial_status = 'partially_refunded'`))
	assert.Positive(t, e.count(`SELECT count(*) FROM orders WHERE is_sample AND financial_status = 'refunded' AND cancelled_at IS NULL`))
	assert.Positive(t, e.count(`SELECT count(*) FROM orders WHERE is_sample AND cancelled_at IS NOT NULL`))
	assert.Positive(t, e.count(`SELECT count(*) FROM orders WHERE is_sample AND 'WELCOME10' = ANY(discount_codes)`))
	assert.Zero(t, e.count(`SELECT count(*) FROM orders WHERE source <> 'sample'`))
	var spread time.Duration
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT extract(epoch FROM max(processed_at) - min(processed_at))::bigint * 1000000000 FROM orders`).Scan(&spread))
	assert.Greater(t, spread, 30*24*time.Hour, "orders spread over weeks")
	assert.Zero(t, e.count(`SELECT count(*) FROM orders o WHERE o.created_at > now() + interval '1 minute'`))
	assert.Zero(t, e.count(`SELECT count(*) FROM payment_transactions WHERE NOT test`), "sample payments are test transactions")
	assert.Positive(t, e.count(`SELECT count(*) FROM translations WHERE locale = 'ar' AND resource_type = 'product'`))
	assert.Positive(t, e.count(`SELECT count(*) FROM inventory_levels WHERE available = 0`), "some sold out")
	assert.Zero(t, e.count(`SELECT count(*) FROM inventory_levels l WHERE l.available < 0`))

	// Nothing went out: no emails, no WhatsApp, no webhooks, no invoices.
	assert.Zero(t, e.count(`SELECT count(*) FROM river_job WHERE kind IN ('notify.send', 'notify.whatsapp')`))
	assert.Zero(t, e.count(`SELECT count(*) FROM webhook_deliveries`))
	assert.Zero(t, e.count(`SELECT count(*) FROM river_job WHERE kind = 'webhook.deliver'`))
	assert.Zero(t, e.count(`SELECT count(*) FROM invoices`))
	assert.Zero(t, e.count(`SELECT count(*) FROM admin_notifications`))

	// Reports leave sample orders out until the store shows them.
	assert.Zero(t, e.count(`SELECT count(*) FROM fact_orders`))
	status, out = e.do(owner, http.MethodPut, e.store("/sample-data/settings"), map[string]any{"show_in_reports": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.runSampleJobs()
	assert.Equal(t, e.count(`SELECT count(*) FROM orders`), e.count(`SELECT count(*) FROM fact_orders`))
	assert.Positive(t, e.count(`SELECT count(*) FROM rollup_daily_sales WHERE total > 0`))

	// The setup guide: "Remove sample data" first; sample products don't
	// complete "Add your first product".
	status, out = e.do(owner, http.MethodGet, e.store("/setup-guide"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	items := out["items"].([]any)
	assert.Equal(t, "remove_sample_data", items[0].(map[string]any)["key"])
	for _, it := range items {
		if m := it.(map[string]any); m["key"] == "add_product" {
			assert.Equal(t, "todo", m["status"])
		}
	}

	// The merchant edits one sample product: kept on removal, as theirs.
	var edited string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id FROM products WHERE is_sample ORDER BY created_at LIMIT 1`).Scan(&edited))
	status, prod := e.do(owner, http.MethodGet, e.store("/products/"+edited), nil)
	require.Equal(t, http.StatusOK, status)
	upd := productUpdate(prod)
	upd["title"] = "My own abaya"
	status, out = e.do(owner, http.MethodPut, e.store("/products/"+edited), upd)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/sample-data"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.EqualValues(t, 1, out["edited"].(map[string]any)["product"])

	status, out = e.do(owner, http.MethodDelete, e.store("/sample-data?keep_edited=true"), nil)
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	e.runSampleJobs()
	e.drainEvents()

	for _, table := range []string{"products", "customers", "orders", "collections", "pages", "articles", "discounts"} {
		assert.Zero(t, e.count(`SELECT count(*) FROM `+table+` WHERE is_sample`), table)
	}
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM products WHERE deleted_at IS NULL`), "the edited product stays")
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM products WHERE id = $1 AND title = 'My own abaya' AND NOT is_sample`, edited))
	assert.Zero(t, e.count(`SELECT count(*) FROM orders`))
	assert.Zero(t, e.count(`SELECT count(*) FROM customers`))
	assert.Zero(t, e.count(`SELECT count(*) FROM fact_orders`))
	assert.Zero(t, e.count(`SELECT count(*) FROM rollup_daily_sales WHERE total <> 0 OR orders <> 0`))
	assert.Zero(t, e.count(`SELECT count(*) FROM blogs`))
	var menus []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT coalesce(jsonb_agg(items), '[]') FROM menus`).Scan(&menus))
	assert.NotContains(t, string(menus), `"collection"`, "menu links to sample collections are gone")
	assert.NotContains(t, string(menus), `"page"`)
	assert.Zero(t, e.count(`SELECT count(*) FROM river_job WHERE kind IN ('notify.send', 'notify.whatsapp')`))
	assert.Zero(t, e.count(`SELECT count(*) FROM webhook_deliveries`))

	status, out = e.do(owner, http.MethodGet, e.store("/sample-data"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, out["present"])
	assert.Equal(t, "removed", out["batch"].(map[string]any)["status"])
	assert.Equal(t, true, out["can_add"])
	status, out = e.do(owner, http.MethodGet, e.store("/setup-guide"), nil)
	require.Equal(t, http.StatusOK, status)
	for _, it := range out["items"].([]any) {
		assert.NotEqual(t, "remove_sample_data", it.(map[string]any)["key"])
	}

	// Removal again: nothing to remove.
	status, _ = e.do(owner, http.MethodDelete, e.store("/sample-data"), nil)
	assert.Equal(t, http.StatusNotFound, status)

	// A store with real orders can't add sample data; staff without
	// settings access can't either.
	status, _ = e.do(plain(e.user("staff@example.com", true)), http.MethodPost, e.store("/sample-data"), map[string]any{"industry": "beauty"})
	assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, status)
	_, err = e.owner.Exec(ctx, `INSERT INTO orders (store_id, id, number, name, token, currency, locale, source, financial_status, delivery_method,
		payment_method, subtotal, order_discount, total_discounts, total_shipping, total_tax, taxes_included, tip, payment_fee, total, total_received)
		VALUES ($1, $2, 9001, '#9001', 'tok9001', 'QAR', 'en', 'web', 'paid', 'none', 'manual', 100, 0, 0, 0, 0, false, 0, 0, 100, 100)`,
		e.storeID, ids.New())
	require.NoError(t, err)
	status, _ = e.do(owner, http.MethodPost, e.store("/sample-data"), map[string]any{"industry": "beauty"})
	assert.Equal(t, http.StatusConflict, status)
}

// Every dataset seeds cleanly (Arabic-first store, other industries).
func TestSampleDatasets(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.location("Main")
	_, err := e.owner.Exec(ctx, `INSERT INTO store_settings (store_id) VALUES ($1) ON CONFLICT DO NOTHING`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, e.svc.Content.ProvisioningStep().Run(ctx, storeRow(e), storeParams()))
	_, err = e.owner.Exec(ctx, `UPDATE stores SET primary_locale = 'ar' WHERE id = $1`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, e.rc.FlushAll(ctx).Err()) // the store context is cached
	owner := plain(e.ownerID)
	for _, industry := range []string{"electronics", "grocery", "beauty"} {
		status, out := e.do(owner, http.MethodPost, e.store("/sample-data"), map[string]any{"industry": industry})
		require.Equal(t, http.StatusAccepted, status, "%s %v", industry, out)
		e.runSampleJobs()
		status, out = e.do(owner, http.MethodGet, e.store("/sample-data"), nil)
		require.Equal(t, http.StatusOK, status)
		b := out["batch"].(map[string]any)
		require.Equal(t, "ready", b["status"], "%s %v", industry, b)
		assert.EqualValues(t, len(sample.For(industry).Products), b["counts"].(map[string]any)["product"], industry)
		if industry == "electronics" {
			assert.Positive(t, e.count(`SELECT count(*) FROM metafields WHERE namespace = 'specs' AND key = 'warranty'`))
		}
		if industry == "grocery" {
			assert.Equal(t, 1, e.count(`SELECT count(*) FROM locations WHERE pickup_enabled`))
		}
		// Arabic store: Arabic titles, English translations.
		assert.Positive(t, e.count(`SELECT count(*) FROM products WHERE is_sample AND title ~ '[؀-ۿ]'`), industry)
		assert.Positive(t, e.count(`SELECT count(*) FROM translations WHERE locale = 'en' AND resource_type = 'product'`), industry)
		status, _ = e.do(owner, http.MethodDelete, e.store("/sample-data?keep_edited=false"), nil)
		require.Equal(t, http.StatusAccepted, status)
		e.runSampleJobs()
		assert.Zero(t, e.count(`SELECT count(*) FROM products WHERE deleted_at IS NULL`), industry)
		assert.Zero(t, e.count(`SELECT count(*) FROM locations WHERE pickup_enabled`), industry)
		assert.Zero(t, e.count(`SELECT count(*) FROM metafield_definitions WHERE namespace = 'specs'`), industry)
	}
}

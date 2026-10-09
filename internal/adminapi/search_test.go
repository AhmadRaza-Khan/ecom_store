package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/meili"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/testutil/meilitest"
)

// searchEnv: a store whose search runs on a real Meilisearch.
func (e *env) searchEnv() *meili.Client {
	e.t.Helper()
	m, prefix := meilitest.New(e.t)
	e.svc.Search.SetClient(m, prefix)
	require.NoError(e.t, e.svc.Search.Indexer().Setup(context.Background()))
	e.svc.Search.Indexer().Subscribe(e.bus)
	e.openStore()
	return m
}

// indexNow delivers pending events, runs the search jobs they queued and
// waits for Meilisearch to apply them.
func (e *env) indexNow(m *meili.Client) {
	e.t.Helper()
	ctx := context.Background()
	for range 5 {
		e.drainEvents()
		var n int
		for {
			var id int64
			var kind string
			var raw []byte
			err := e.owner.QueryRow(ctx, `SELECT id, kind, args FROM river_job WHERE kind IN ('search.index', 'search.reindex') ORDER BY id LIMIT 1`).
				Scan(&id, &kind, &raw)
			if err != nil {
				break
			}
			if kind == "search.reindex" {
				var a search.ReindexArgs
				require.NoError(e.t, json.Unmarshal(raw, &a))
				_, err := e.svc.Search.Indexer().ReindexStore(ctx, a.StoreID())
				require.NoError(e.t, err)
			} else {
				var a search.IndexArgs
				require.NoError(e.t, json.Unmarshal(raw, &a))
				require.NoError(e.t, e.tdb.WithStore(ctx, a.StoreID(), func(tx db.TenantTx) error {
					return e.svc.Search.Indexer().Work(ctx, tx, &river.Job[search.IndexArgs]{Args: a})
				}))
			}
			_, err = e.owner.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, id)
			require.NoError(e.t, err)
			n++
		}
		if n == 0 {
			break
		}
	}
	require.NoError(e.t, m.WaitIdle(ctx, 30*time.Second))
}

func (e *env) product(title string, opts []string, qty int, extra map[string]any) map[string]any {
	e.t.Helper()
	var loc string
	if err := e.owner.QueryRow(context.Background(), `SELECT id::text FROM locations WHERE store_id = $1 AND name = 'Doha'`, e.storeID).Scan(&loc); err != nil {
		loc = e.location("Doha")
	}
	var vars []map[string]any
	for i, o := range opts {
		vars = append(vars, map[string]any{"options": []string{o}, "price": []string{"100", "120", "150"}[i%3],
			"inventory_quantities": []map[string]any{{"location_id": loc, "available": qty}}})
	}
	body := map[string]any{"title": title, "status": "active", "options": []map[string]any{{"name": "Size", "values": func() []map[string]any {
		var vs []map[string]any
		for _, o := range opts {
			vs = append(vs, map[string]any{"value": o})
		}
		return vs
	}()}}, "variants": vars}
	for k, v := range extra {
		body[k] = v
	}
	return e.createProduct(body)
}

func TestStorefrontSearchOnMeilisearch(t *testing.T) {
	e := newEnv(t)
	m := e.searchEnv()
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	abaya := e.product("عباية سوداء", []string{"S", "M"}, 3, map[string]any{"vendor": "Noor", "product_type": "Abayas", "tags": []string{"Ramadan"}})
	e.product("Linen Shirt", []string{"M", "L"}, 2, map[string]any{"vendor": "Acme", "product_type": "Shirts"})
	e.product("Sold Out Kaftan", []string{"L"}, 0, map[string]any{"vendor": "Noor", "product_type": "Kaftans"})
	e.indexNow(m)
	s := e.storefront()

	// Arabic normalization: taa marbuta and haa match.
	_, page := s.page("/search?q=" + url.QueryEscape("عبايه"))
	assert.Contains(t, page, "عباية سوداء")
	assert.NotContains(t, page, "Linen Shirt")
	// Typo tolerance and SKU-free prefix search.
	_, page = s.page("/search?q=linnen")
	assert.Contains(t, page, "Linen Shirt")

	// A synonym group makes "abaya" find the Arabic product.
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/search/synonyms"), map[string]any{"terms": []string{"عباية", "abaya", "abaaya"}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	e.indexNow(m)
	_, page = s.page("/search?q=abaya&type=product")
	assert.Contains(t, page, "عباية سوداء")

	// Filters: in-stock size M only; counts are disjunctive.
	res, coll := s.get("/collections/all?filter.v.option.size=M")
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, coll, "عباية سوداء")
	assert.Contains(t, coll, "Linen Shirt")
	assert.NotContains(t, coll, "Sold Out Kaftan")
	_, coll = s.get("/collections/all?filter.v.availability=1&filter.p.vendor=Noor")
	assert.Contains(t, coll, "عباية سوداء")
	assert.NotContains(t, coll, "Sold Out Kaftan", "out of stock filtered")
	assert.NotContains(t, coll, "Linen Shirt")
	_, coll = s.get("/collections/all?filter.v.price.gte=110")
	assert.NotContains(t, coll, "عباية سوداء", "cheapest variant is 100")

	// The theme shows the filters: counts, checked values, removable pills.
	_, coll = s.get("/collections/all?filter.v.option.size=M")
	assert.Contains(t, coll, `name="filter.v.option.size" value="M" data-facet-input checked`)
	assert.Contains(t, coll, `name="filter.p.vendor" value="Acme"`)
	assert.Contains(t, coll, `class="pill facets__pill" href="/collections/all"`, "the pill removes the filter")
	assert.Contains(t, coll, `name="filter.v.price.lte"`)
	_, coll = s.get("/collections/all?filter.p.vendor=Acme")
	assert.Contains(t, coll, `value="Noor" data-facet-input><span>Noor</span><span class="facet__n">2</span>`,
		"disjunctive: other brands keep their counts while one is selected")

	// Pages show up in search next to products.
	e.createPage(map[string]any{"title": "Abaya size guide", "body_html": "<p>How to choose your abaya.</p>", "visible": true})
	e.indexNow(m)
	_, page = s.page("/search?q=abaya")
	assert.Contains(t, page, `href="/pages/abaya-size-guide"`)
	assert.Contains(t, page, "عباية سوداء")

	// The search API counts searches; predictive search suggests them.
	sugg := map[string]any{}
	_, raw := s.do(http.MethodGet, "/search/suggest.json?q="+url.QueryEscape("عبا")+"&resources[type]=product,query", "", nil)
	require.NoError(t, json.Unmarshal(raw, &sugg))
	results := sugg["resources"].(map[string]any)["results"].(map[string]any)
	require.NotEmpty(t, results["products"])
	assert.Equal(t, "عباية سوداء", results["products"].([]any)[0].(map[string]any)["title"])
	assert.NotEmpty(t, results["queries"], "earlier searches become suggestions")

	// Product changes show in search within seconds (§8).
	upd := map[string]any{"version": abaya["version"], "title": "عباية مطرزة", "status": "active", "handle": abaya["handle"]}
	start := time.Now()
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+abaya["id"].(string)), mergeProduct(abaya, upd))
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.indexNow(m)
	assert.Less(t, time.Since(start), 10*time.Second)
	_, page = s.page("/search?q=" + url.QueryEscape("مطرزه"))
	assert.Contains(t, page, "عباية مطرزة")

	// Search & discovery report.
	status, ov := e.do(plain(e.ownerID), http.MethodGet, e.store("/search/overview"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ov)
	assert.NotEmpty(t, ov["top"])

	// Without Meilisearch the storefront still searches (database).
	e.svc.Search.SetClient(nil, "")
	_, page = s.page("/search?q=Linen")
	assert.Contains(t, page, "Linen Shirt")
}

// mergeProduct: an update body from a created product plus changes.
func mergeProduct(p, changes map[string]any) map[string]any {
	body := map[string]any{"title": p["title"], "status": p["status"], "vendor": p["vendor"], "product_type": p["product_type"]}
	opts := []map[string]any{}
	for _, o := range p["options"].([]any) {
		om := o.(map[string]any)
		var vals []map[string]any
		for _, v := range om["values"].([]any) {
			vals = append(vals, map[string]any{"value": v.(map[string]any)["value"]})
		}
		opts = append(opts, map[string]any{"name": om["name"], "values": vals})
	}
	body["options"] = opts
	var vars []map[string]any
	for _, v := range p["variants"].([]any) {
		vm := v.(map[string]any)
		var o []string
		for _, x := range vm["options"].([]any) {
			o = append(o, x.(string))
		}
		vars = append(vars, map[string]any{"id": vm["id"], "options": o, "price": vm["price"]})
	}
	body["variants"] = vars
	for k, v := range changes {
		body[k] = v
	}
	return body
}

func TestAdminSearchAndTenantTokens(t *testing.T) {
	e := newEnv(t)
	m := e.searchEnv()
	ctx := context.Background()
	e.product("Desert Rose Perfume", []string{"50ml"}, 5, map[string]any{"vendor": "Oud House"})
	status, cust := e.do(plain(e.ownerID), http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Mariam", "last_name": "Al-Thani",
		"email": "buyer42@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", cust)
	e.indexNow(m)

	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/search?q=perfume"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	res := out["results"].(map[string]any)
	require.Len(t, res["product"], 1)
	assert.Equal(t, "Desert Rose Perfume", res["product"].([]any)[0].(map[string]any)["title"])
	_, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/search?q=buyer42"), nil)
	require.Len(t, out["results"].(map[string]any)["customer"], 1, "owners search customers by email")

	// Staff without customers.view_pii: by name only, contact details masked.
	clerk := e.addStaff("clerk@example.com", map[string]any{"permissions": []string{"customers.view", "products.view"}})
	_, out = e.do(plain(clerk), http.MethodGet, e.store("/search?q=buyer42"), nil)
	assert.Empty(t, out["results"].(map[string]any)["customer"], "no search by email without PII access")
	_, out = e.do(plain(clerk), http.MethodGet, e.store("/search?q=Mariam"), nil)
	hits := out["results"].(map[string]any)["customer"].([]any)
	require.Len(t, hits, 1)
	assert.Equal(t, "b•••@example.com", hits[0].(map[string]any)["subtitle"])
	assert.NotContains(t, out["results"], "order", "no orders permission, no order results")

	// Tenant token: a crafted filter can't reach another store (§8).
	status, tok := e.do(plain(e.ownerID), http.MethodPost, e.store("/search/token"), nil)
	require.Equal(t, http.StatusOK, status, "%v", tok)
	idx := tok["indexes"].(map[string]any)["products"].(string)
	other := uuid.NewString()
	task, err := m.AddDocuments(ctx, idx, []map[string]any{{"id": other + "_x", "store_id": other, "product_id": uuid.NewString(),
		"t": "desert rose perfume", "title": "Someone else's perfume", "status": "active"}})
	require.NoError(t, err)
	require.NoError(t, m.Wait(ctx, task, 10*time.Second))
	for _, filter := range []string{"", "store_id = " + meili.Quote(other), "store_id = " + meili.Quote(other) + " OR store_id EXISTS"} {
		r, err := m.SearchWithToken(ctx, tok["token"].(string), idx, meili.SearchRequest{Q: "perfume", Filter: nilIfEmpty(filter), Limit: 20})
		require.NoError(t, err, filter)
		for _, h := range r.Hits {
			assert.NotContains(t, string(h), other, "filter %q leaked another store", filter)
		}
	}
	r, err := m.SearchWithToken(ctx, tok["token"].(string), idx, meili.SearchRequest{Q: "perfume", Limit: 20})
	require.NoError(t, err)
	assert.Len(t, r.Hits, 1)
	_, err = m.SearchWithToken(ctx, tok["token"].(string), strings.Replace(idx, "adm_products", "sf_products", 1), meili.SearchRequest{Q: "perfume", Limit: 1})
	assert.Error(t, err, "the token only opens the admin indexes it lists")
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func TestSearchFilterSettings(t *testing.T) {
	e := newEnv(t)
	e.product("Plain Tee", []string{"S"}, 1, nil)
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/search/filters"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	var kinds []string
	for _, f := range out["data"].([]any) {
		kinds = append(kinds, f.(map[string]any)["kind"].(string))
	}
	assert.Equal(t, []string{"availability", "price", "product_type", "vendor", "option"}, kinds, "Shopify's defaults plus the store's options")

	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/search/filters"), map[string]any{"filters": []map[string]any{
		{"kind": "option", "key": "Size", "label": "Size"}, {"kind": "price", "label": "Price"}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 2)
	status, _ = e.do(plain(e.ownerID), http.MethodPut, e.store("/search/filters"), map[string]any{"filters": []map[string]any{
		{"kind": "option", "label": "Size"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "options need a name")
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/search/filters"), map[string]any{"filters": []map[string]any{}})
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, out["data"], "removing every filter sticks (no defaults back)")
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/search/synonyms"), map[string]any{"terms": []string{"only one"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"عبايه": "عبايه", "عباية": "عبايه", "أحمد": "احمد", "إسلام": "اسلام", "مُحَمَّد": "محمد", "مستشفى": "مستشفي",
		"١٢٣": "123", "Linen   SHIRT": "linen shirt", "سـلام": "سلام"} {
		assert.Equal(t, want, search.Normalize(in), in)
	}
}

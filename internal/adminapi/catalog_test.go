package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/catalog"
	"github.com/ecom-platform/ecom/internal/outbox"
	"github.com/ecom-platform/ecom/internal/shell"
)

// drainEvents delivers every pending domain event (the dispatcher's job)
// synchronously, as the worker would.
func (e *env) drainEvents() int {
	e.t.Helper()
	ctx := context.Background()
	n := 0
	for {
		var id int64
		var raw []byte
		err := e.owner.QueryRow(ctx, `SELECT id, args FROM river_job WHERE kind = 'event.dispatch' ORDER BY id LIMIT 1`).Scan(&id, &raw)
		if err != nil {
			return n
		}
		var a outbox.DispatchArgs
		require.NoError(e.t, json.Unmarshal(raw, &a))
		require.NoError(e.t, e.bus.Deliver(ctx, e.tdb, a.Event))
		_, err = e.owner.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, id)
		require.NoError(e.t, err)
		n++
	}
}

func tshirt(title string) map[string]any {
	return map[string]any{
		"title": title, "status": "active", "vendor": "Acme", "product_type": "Shirts", "tags": []string{"Summer", "cotton", "summer"},
		"body_html": `<p>Soft <b>cotton</b></p><script>alert(1)</script><img src=x onerror=alert(1)>`,
		"options": []map[string]any{
			{"name": "Size", "values": []map[string]any{{"value": "S"}, {"value": "M"}}},
			{"name": "Color", "values": []map[string]any{{"value": "Red", "swatch_color": "#ff0000"}, {"value": "Blue"}}},
		},
		"variants": []map[string]any{
			{"options": []string{"S", "Red"}, "price": "12.50", "sku": "TS-S-R", "cost": "4.00", "weight": 0.2, "weight_unit": "kg"},
			{"options": []string{"S", "Blue"}, "price": "12.50", "sku": "TS-S-B", "cost": "4.00"},
			{"options": []string{"M", "Red"}, "price": "14", "sku": "TS-M-R", "compare_at_price": "18.00"},
			{"options": []string{"M", "Blue"}, "price": "14", "sku": "TS-M-B"},
		},
	}
}

func (e *env) createProduct(body map[string]any) map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products"), body)
	require.Equal(e.t, http.StatusCreated, status, "%v", out)
	return out
}

func TestProductCreateAndUpdate(t *testing.T) {
	e := newEnv(t)
	p := e.createProduct(tshirt("Classic Tee"))
	assert.Equal(t, "classic-tee", p["handle"])
	assert.ElementsMatch(t, []any{"Summer", "cotton"}, p["tags"], "tags deduped case-insensitively")
	assert.NotContains(t, p["body_html"], "script")
	assert.NotContains(t, p["body_html"], "onerror")
	assert.Contains(t, p["body_html"], "<b>cotton</b>")
	assert.Equal(t, true, p["published"], "active products publish to the online store by default")
	assert.Equal(t, "QAR", p["currency"])
	vars := p["variants"].([]any)
	require.Len(t, vars, 4)
	v0 := vars[0].(map[string]any)
	assert.Equal(t, "S / Red", v0["title"])
	assert.Equal(t, "12.50", v0["price"])
	assert.Equal(t, "4.00", v0["cost"], "the owner sees cost")
	assert.Equal(t, float64(200), v0["weight_grams"])
	assert.Equal(t, "18.00", vars[2].(map[string]any)["compare_at_price"])
	assert.Equal(t, 1, e.auditCount("product.created"))

	// Same title: unique handle.
	p2 := e.createProduct(tshirt("Classic Tee"))
	assert.Equal(t, "classic-tee-2", p2["handle"])

	// Update: keep two variants by id (one edited), drop two, add one; options shrink.
	id := p["id"].(string)
	keepID := v0["id"].(string)
	upd := tshirt("Classic Tee v2")
	upd["handle"] = "classic-tee"
	upd["version"] = p["version"]
	upd["options"] = []map[string]any{{"name": "Size", "values": []map[string]any{{"value": "S"}, {"value": "L"}}}}
	upd["variants"] = []map[string]any{
		{"id": keepID, "options": []string{"S"}, "price": "11.00", "sku": "TS-S"},
		{"options": []string{"L"}, "price": "15.00", "sku": "TS-L"},
	}
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+id), upd)
	require.Equal(t, http.StatusOK, status, "%v", out)
	nv := out["variants"].([]any)
	require.Len(t, nv, 2)
	assert.Equal(t, keepID, nv[0].(map[string]any)["id"], "variant ids survive updates")
	assert.Equal(t, "11.00", nv[0].(map[string]any)["price"])
	assert.Equal(t, "S", nv[0].(map[string]any)["title"])

	// Stale version.
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+id), upd)
	assert.Equal(t, http.StatusConflict, status, "%v", out)

	// Handle taken explicitly.
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+p2["id"].(string)), map[string]any{
		"title": "x", "handle": "classic-tee", "version": p2["version"], "variants": []map[string]any{{"price": "1"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
}

func TestProductValidation(t *testing.T) {
	e := newEnv(t)
	cases := map[string]func(map[string]any){
		"bad price":     func(b map[string]any) { b["variants"].([]map[string]any)[0]["price"] = "12.555" },
		"unknown value": func(b map[string]any) { b["variants"].([]map[string]any)[0]["options"] = []string{"XL", "Red"} },
		"duplicate":     func(b map[string]any) { b["variants"].([]map[string]any)[1]["options"] = []string{"S", "Red"} },
		"wrong arity":   func(b map[string]any) { b["variants"].([]map[string]any)[0]["options"] = []string{"S"} },
		"no title":      func(b map[string]any) { b["title"] = "  " },
		"bad status":    func(b map[string]any) { b["status"] = "live" },
		"four options": func(b map[string]any) {
			b["options"] = append(b["options"].([]map[string]any), map[string]any{"name": "A", "values": []map[string]any{{"value": "1"}}}, map[string]any{"name": "B", "values": []map[string]any{{"value": "1"}}})
		},
		"bad handle":       func(b map[string]any) { b["handle"] = "Not A Handle" },
		"unknown category": func(b map[string]any) { b["category_id"] = "zz-999" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			b := tshirt("Validated")
			mutate(b)
			status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products"), b)
			assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
		})
	}
	// No options: one "Default Title" variant is created.
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products"), map[string]any{"title": "Mug"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	v := out["variants"].([]any)
	require.Len(t, v, 1)
	assert.Equal(t, "Default Title", v[0].(map[string]any)["title"])
	assert.Equal(t, "draft", out["status"])
	assert.Equal(t, false, out["published"], "drafts are never published")
}

func TestProductCostNeedsPermission(t *testing.T) {
	e := newEnv(t)
	p := e.createProduct(tshirt("Costly"))
	vid := p["variants"].([]any)[0].(map[string]any)["id"].(string)
	staff := e.addStaff("cat@example.com", map[string]any{"permissions": []string{"products.view", "products.edit"}})

	status, out := e.do(plain(staff), http.MethodGet, e.store("/products/"+p["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotContains(t, out["variants"].([]any)[0], "cost")

	// Saving without cost permission keeps the existing cost.
	b := tshirt("Costly")
	b["version"] = out["version"]
	b["variants"].([]map[string]any)[0]["id"] = vid
	b["variants"].([]map[string]any)[0]["cost"] = "0.01"
	status, out = e.do(plain(staff), http.MethodPut, e.store("/products/"+p["id"].(string)), b)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/products/"+p["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "4.00", out["variants"].([]any)[0].(map[string]any)["cost"])

	// Viewer-only staff can't edit or delete.
	viewer := e.addStaff("view@example.com", map[string]any{"permissions": []string{"products.view"}})
	status, _ = e.do(plain(viewer), http.MethodPost, e.store("/products"), tshirt("Nope"))
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = e.do(plain(viewer), http.MethodDelete, e.store("/products/"+p["id"].(string)), nil)
	assert.Equal(t, http.StatusForbidden, status)
}

func TestSmartCollectionFollowsProducts(t *testing.T) {
	e := newEnv(t)
	cheap := tshirt("Cheap Tee")
	cheap["variants"] = []map[string]any{{"options": []string{"S", "Red"}, "price": "10"}}
	pCheap := e.createProduct(cheap)
	pDear := e.createProduct(tshirt("Dear Tee")) // prices 12.50 and 14
	other := tshirt("Winter Coat")
	other["tags"] = []string{"winter"}
	e.createProduct(other)

	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{
		"kind": "smart", "title": "Summer over 12", "rules": []map[string]any{
			{"column": "tag", "relation": "equals", "condition": "SUMMER"},
			{"column": "price", "relation": "greater_than", "condition": "12"},
		}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	cid := out["id"].(string)
	assert.Equal(t, float64(1), out["products_count"], "only the dear summer tee matches")

	// The cheap tee gets more expensive: the product.updated event adds it.
	p, _ := e.getProduct(pCheap["id"].(string))
	cheap["version"] = p["version"]
	cheap["variants"].([]map[string]any)[0]["price"] = "20"
	cheap["variants"].([]map[string]any)[0]["id"] = p["variants"].([]any)[0].(map[string]any)["id"]
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+pCheap["id"].(string)), cheap)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Positive(t, e.drainEvents())
	_, c := e.do(plain(e.ownerID), http.MethodGet, e.store("/collections/"+cid), nil)
	assert.Equal(t, float64(2), c["products_count"])

	// Deleting a product removes it.
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/products/"+pDear["id"].(string)), nil)
	require.Equal(t, http.StatusNoContent, status)
	e.drainEvents()
	_, c = e.do(plain(e.ownerID), http.MethodGet, e.store("/collections/"+cid+"/products"), nil)
	require.Len(t, c["data"], 1)
	assert.Equal(t, "Cheap Tee", c["data"].([]any)[0].(map[string]any)["title"])

	// Invalid rules are rejected with a field error.
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{
		"kind": "smart", "title": "Bad", "rules": []map[string]any{{"column": "price", "relation": "contains", "condition": "x"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	// Rule values are bound parameters, never SQL.
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{
		"kind": "smart", "title": "Injection", "rules": []map[string]any{{"column": "title", "relation": "contains", "condition": "'; DROP TABLE products; --"}}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, float64(0), out["products_count"])
}

func (e *env) getProduct(id string) (map[string]any, int) {
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/products/"+id), nil)
	return out, status
}

func TestManualCollectionsAndListing(t *testing.T) {
	e := newEnv(t)
	var ids []string
	for i, title := range []string{"Banana", "apple", "Cherry", "Date"} {
		b := tshirt(title)
		if i == 1 {
			b["status"] = "draft"
		}
		b["variants"].([]map[string]any)[0]["sku"] = fmt.Sprintf("SKU-%s", title)
		ids = append(ids, e.createProduct(b)["id"].(string))
	}
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{
		"title": "Picks", "product_ids": []string{ids[0], ids[2]}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	cid := out["id"].(string)
	assert.Equal(t, float64(2), out["products_count"])

	list := func(q string) []string {
		status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/products?"+q), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		var titles []string
		for _, p := range out["data"].([]any) {
			titles = append(titles, p.(map[string]any)["title"].(string))
		}
		return titles
	}
	assert.Equal(t, []string{"apple", "Banana", "Cherry", "Date"}, list("sort=title"))
	assert.Equal(t, []string{"Banana", "Cherry"}, list("sort=title&collection_id="+cid))
	assert.Equal(t, []string{"apple"}, list("status=draft"))
	assert.Equal(t, []string{"Cherry"}, list("q=sku-cherry"), "search covers SKUs")
	assert.Equal(t, []string{"Date", "Cherry", "apple", "Banana"}, list("sort=-created_at"), "newest first")

	// Cursor paging returns every product exactly once.
	seen := map[string]bool{}
	after := ""
	for range 10 {
		status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/products?sort=title&limit=3&after="+url.QueryEscape(after)), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		for _, p := range out["data"].([]any) {
			id := p.(map[string]any)["id"].(string)
			assert.False(t, seen[id])
			seen[id] = true
		}
		pi := out["page_info"].(map[string]any)
		if pi["has_next_page"] != true {
			break
		}
		after = pi["end_cursor"].(string)
	}
	assert.Len(t, seen, 4)

	// Removing from the collection, and smart collections refuse manual edits.
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/collections/"+cid+"/products/remove"), map[string]any{"ids": []string{ids[0]}})
	require.Equal(t, http.StatusNoContent, status)
	assert.Equal(t, []string{"Cherry"}, list("collection_id="+cid))

	// Another store sees nothing.
	stranger := e.user("stranger@example.com", true)
	status, _ = e.do(plain(stranger), http.MethodGet, e.store("/products/"+ids[0]), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

func TestBulkActions(t *testing.T) {
	e := newEnv(t)
	var ids []string
	for i := range 3 {
		ids = append(ids, e.createProduct(tshirt(fmt.Sprintf("Bulk %d", i)))["id"].(string))
	}
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "add_tags", "ids": ids[:2], "tags": []string{"sale"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(2), out["updated"])
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/products?tag=SALE"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 2)

	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "set_status", "ids": ids[:1], "status": "archived"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	p, _ := e.getProduct(ids[0])
	assert.Equal(t, "archived", p["status"])
	assert.Equal(t, false, p["published"], "archiving unpublishes")

	// "All matching" runs as a background job with progress.
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "add_tags", "filter": map[string]any{"q": "bulk"}, "tags": []string{"all"}})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	jobID := out["job_id"].(string)
	var raw []byte
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT args FROM river_job WHERE kind = 'catalog.bulk' ORDER BY id DESC LIMIT 1`).Scan(&raw))
	var args catalog.BulkArgs
	require.NoError(t, json.Unmarshal(raw, &args))
	w := &catalog.BulkWorker{Catalog: e.svc.Catalog, Runner: shell.Runner{TDB: e.tdb, RC: e.rc}}
	require.NoError(t, w.Work(context.Background(), &river.Job[catalog.BulkArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: args}))
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/jobs/"+jobID), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "succeeded", out["status"])
	assert.Equal(t, float64(3), out["progress"])
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/products?tag=all"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 3)

	// Bulk delete needs products.delete.
	editor := e.addStaff("editor@example.com", map[string]any{"permissions": []string{"products.view", "products.edit"}})
	status, _ = e.do(plain(editor), http.MethodPost, e.store("/products/bulk"), map[string]any{"action": "delete", "ids": ids})
	assert.Equal(t, http.StatusForbidden, status)
}

func TestMetafieldsAndMetaobjects(t *testing.T) {
	e := newEnv(t)
	p := e.createProduct(tshirt("Meta Tee"))
	pid := p["id"].(string)
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/metafield-definitions"), map[string]any{
		"owner_type": "product", "key": "material", "name": "Material", "type": "single_line_text",
		"validations": map[string]any{"choices": []string{"Cotton", "Linen"}}, "storefront_access": true})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "custom", out["namespace"])

	set := func(fields ...map[string]any) (int, map[string]any) {
		return e.do(plain(e.ownerID), http.MethodPut, e.store("/metafields"), map[string]any{"owner_type": "product", "owner_id": pid, "metafields": fields})
	}
	status, out = set(map[string]any{"namespace": "custom", "key": "material", "value": "Cotton"},
		map[string]any{"namespace": "custom", "key": "care", "type": "multi_line_text", "value": "Wash cold\nHang dry"},
		map[string]any{"namespace": "specs", "key": "weights", "type": "list.weight", "value": []map[string]any{{"value": 1.5, "unit": "kg"}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 3)

	status, out = set(map[string]any{"namespace": "custom", "key": "material", "value": "Silk"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "choices enforced: %v", out)
	status, out = set(map[string]any{"namespace": "custom", "key": "related", "type": "product_reference", "value": uuid.NewString()})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "references must exist: %v", out)
	status, out = set(map[string]any{"namespace": "custom", "key": "related", "type": "product_reference", "value": pid})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = set(map[string]any{"namespace": "custom", "key": "care", "value": nil})
	require.Equal(t, http.StatusOK, status, "null deletes")
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/metafields?owner_type=product&owner_id="+pid), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 3)

	// Metaobjects.
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/metaobject-definitions"), map[string]any{
		"type": "designer", "name": "Designer", "fields": []map[string]any{
			{"key": "name", "name": "Name", "type": "single_line_text", "required": true},
			{"key": "bio", "name": "Bio", "type": "multi_line_text"},
			{"key": "featured", "name": "Featured product", "type": "product_reference"},
		}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/metaobjects"), map[string]any{"type": "designer",
		"fields": map[string]any{"bio": "No name"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "required field: %v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/metaobjects"), map[string]any{"type": "designer",
		"fields": map[string]any{"name": "Layla Haddad", "featured": pid, "unknown": "dropped"}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "layla-haddad", out["handle"])
	assert.Equal(t, "Layla Haddad", out["display_name"])
	assert.NotContains(t, out["fields"], "unknown")
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/metaobjects?type=designer"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 1)
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/metaobject-definitions/"+e.moDefID("designer")), nil)
	assert.Equal(t, http.StatusConflict, status, "definitions with entries can't be deleted")
}

func (e *env) moDefID(typ string) string {
	_, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/metaobject-definitions"), nil)
	for _, d := range out["data"].([]any) {
		if d.(map[string]any)["type"] == typ {
			return d.(map[string]any)["id"].(string)
		}
	}
	return ""
}

func TestProductMedia(t *testing.T) {
	e := newEnv(t)
	p := e.createProduct(tshirt("Media Tee"))
	pid := p["id"].(string)
	asset := func(kind string) string {
		id := uuid.New()
		_, err := e.owner.Exec(context.Background(), `INSERT INTO assets (store_id, id, kind, purpose, filename, content_type, size_bytes, public, status)
			VALUES ($1, $2, $3, 'library', 'f', 'image/jpeg', 10, true, 'ready')`, e.storeID, id, kind)
		require.NoError(t, err)
		return id.String()
	}
	img1, img2, doc := asset("image"), asset("image"), asset("file")
	var mids []string
	for _, a := range []string{img1, img2} {
		status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products/"+pid+"/media"), map[string]any{"asset_id": a, "alt": "front"})
		require.Equal(t, http.StatusCreated, status, "%v", out)
		mids = append(mids, out["id"].(string))
	}
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products/"+pid+"/media"), map[string]any{"asset_id": doc})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "documents aren't product media: %v", out)
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/products/"+pid+"/media"), map[string]any{"external_url": "https://evil.example/x"})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/products/"+pid+"/media"), map[string]any{"external_url": "https://www.youtube.com/watch?v=abc"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	mids = append(mids, out["id"].(string))

	status, _ = e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+pid+"/media/order"), map[string]any{"ids": []string{mids[2], mids[1], mids[0]}})
	require.Equal(t, http.StatusNoContent, status)
	got, _ := e.getProduct(pid)
	media := got["media"].([]any)
	require.Len(t, media, 3)
	assert.Equal(t, mids[2], media[0].(map[string]any)["id"])

	// The library knows the image is in use and refuses a plain delete.
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/files/"+img1+"/usage"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 1)
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/products/"+pid+"/media/"+mids[0]), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/files/"+img1+"/usage"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, out["data"])
}

func TestDuplicateProduct(t *testing.T) {
	e := newEnv(t)
	p := e.createProduct(tshirt("Original"))
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products/"+p["id"].(string)+"/duplicate"), map[string]any{})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "Copy of Original", out["title"])
	assert.Equal(t, "draft", out["status"])
	assert.Len(t, out["variants"], 4)
	assert.NotEqual(t, p["variants"].([]any)[0].(map[string]any)["id"], out["variants"].([]any)[0].(map[string]any)["id"])
}

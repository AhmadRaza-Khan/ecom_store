package adminapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/render"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

// storefront is a shopper on the themed storefront (cart API, checkout and
// the renderer, as cmd/storefront mounts them).
func (e *env) storefront() *shopper {
	e.t.Helper()
	sc, err := tenancy.NewResolver(e.tdb.Pool(), e.rc, slog.New(slog.NewTextHandler(io.Discard, nil))).ByID(context.Background(), e.storeID)
	require.NoError(e.t, err)
	rd := render.New(render.Config{Argon2: identity.FastArgon2}, e.tdb, e.svc.Themes, e.svc.Media, e.svc.Checkout, e.svc.Customers, nil,
		slog.New(slog.NewTextHandler(&e.renderLog, nil)))
	r := chi.NewRouter()
	r.Use(render.LocaleMiddleware)
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(tenancy.NewContext(r.Context(), sc)))
			})
		})
		e.svc.Checkout.StorefrontRoutes(r)
		rd.Routes(r)
	})
	return &shopper{t: e.t, h: r, cookies: map[string]*http.Cookie{}}
}

func (s *shopper) page(path string) (int, string) {
	s.t.Helper()
	res, body := s.do(http.MethodGet, path, "", nil)
	return res.StatusCode, string(body)
}

// openStore: store settings with the password removed (launched).
func (e *env) openStore() {
	e.t.Helper()
	_, err := e.owner.Exec(context.Background(), `INSERT INTO store_settings (store_id, password_protected) VALUES ($1, false)
		ON CONFLICT (store_id) DO UPDATE SET password_protected = false`, e.storeID)
	require.NoError(e.t, err)
}

func TestStorefrontRendersDefaultTheme(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	loc := e.location("Doha")
	shirt := tshirt("Linen Shirt")
	for _, v := range shirt["variants"].([]map[string]any) {
		v["inventory_quantities"] = []map[string]any{{"location_id": loc, "available": 5}}
	}
	p := e.createProduct(shirt)
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	status, col := e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{"kind": "manual", "title": "Summer", "published": true})
	require.Equal(t, http.StatusCreated, status, "%v", col)
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "add_to_collections", "ids": []any{p["id"]}, "collection_ids": []string{col["id"].(string)}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	s := e.storefront()

	// Home: installed on first visit, header and footer groups, sections.
	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status, home)
	assert.Contains(t, home, `<html lang="en" dir="ltr"`)
	assert.Contains(t, home, `id="shopify-section-sections--header-group__header"`)
	assert.Contains(t, home, `id="shopify-section-template--hero"`)
	assert.Contains(t, home, "Effortless pieces for warm days")
	assert.Contains(t, home, "Linen Shirt", "featured collection lists the product")
	assert.Contains(t, home, "/collections/summer", "main menu has the collection")
	assert.Contains(t, home, "/cdn/shop/t/", "assets are served by the store")
	assert.NotContains(t, home, "Liquid error")
	assert.NotContains(t, home, "translation missing")

	// Product page with variant selection.
	v := p["variants"].([]any)[2].(map[string]any)["id"].(string)
	status, prod := s.page("/products/linen-shirt?variant=" + v)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, prod, `<h1 class="product__title h1"`)
	assert.Contains(t, prod, "QAR 14.00", "the selected variant's price")
	assert.Contains(t, prod, "QAR 18.00", "and its compare-at price")
	assert.Contains(t, prod, `value="`+v+`" data-variant-id`)
	assert.Contains(t, prod, `"@type":"Product"`, "structured data")
	assert.Contains(t, prod, "Soft <b>cotton</b>", "sanitized description")
	assert.NotContains(t, prod, "<script>alert(1)")
	assert.NotContains(t, prod, "Liquid error")
	status, js := s.page("/products/linen-shirt.js")
	require.Equal(t, http.StatusOK, status)
	var pj map[string]any
	require.NoError(t, json.Unmarshal([]byte(js), &pj))
	assert.Len(t, pj["variants"], 4)

	// Collection, list, search, cart, 404, custom page.
	status, coll := s.page("/collections/summer?sort_by=price-descending")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, coll, "Linen Shirt")
	assert.Contains(t, coll, `<option value="price-descending" selected>`)
	_, all := s.page("/collections")
	assert.Contains(t, all, "Summer")
	_, search := s.page("/search?q=linen")
	assert.Contains(t, search, `1 result for “linen”`)
	_, sugg := s.page("/search/suggest?q=lin&section_id=predictive-search")
	assert.Contains(t, sugg, `href="/products/linen-shirt"`)
	assert.Contains(t, sugg, `<strong class="highlight">Lin</strong>en Shirt`)
	status, _ = s.page("/products/nope")
	assert.Equal(t, http.StatusNotFound, status)
	status, nf := s.page("/no/such/page")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Contains(t, nf, "Page not found")
	status, guide := s.page("/custom/size-guide")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, guide, "<h1 class=\"h1\">Size guide</h1>")

	// Cart: themed page, drawer section via the section rendering API.
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": v, "quantity": 2})
	_, cart := s.page("/cart")
	assert.Contains(t, cart, "Linen Shirt")
	assert.Contains(t, cart, "QAR 28.00")
	status, secs := s.page("/?sections=cart-drawer,sections--header-group__header")
	require.Equal(t, http.StatusOK, status)
	var sections map[string]string
	require.NoError(t, json.Unmarshal([]byte(secs), &sections))
	assert.Contains(t, sections["cart-drawer"], "QAR 28.00")
	assert.Contains(t, sections["sections--header-group__header"], `data-cart-count>2<`)

	// Arabic storefront.
	_, ar := s.page("/ar/products/linen-shirt")
	assert.Contains(t, ar, `<html lang="ar" dir="rtl"`)
	assert.Contains(t, ar, "أضف إلى السلة")
	assert.NotContains(t, ar, "translation missing")
}

func TestStorefrontPasswordAndPreview(t *testing.T) {
	e := newEnv(t)
	e.storeSettings() // password protected until launch
	s := e.storefront()
	res, _ := s.do(http.MethodGet, "/", "", nil)
	assert.Equal(t, http.StatusFound, res.StatusCode)
	assert.Equal(t, "/password", res.Header.Get("Location"))
	status, pw := s.page("/password")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, pw, "Opening soon")
	assert.Contains(t, pw, `action="/password"`)

	// Staff preview link bypasses the password and shows another theme.
	status, themes := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes"), nil)
	require.Equal(t, http.StatusOK, status, "%v", themes)
	list := themes["data"].([]any)
	require.Len(t, list, 1, "the default theme was installed on first visit")
	live := list[0].(map[string]any)
	assert.Equal(t, "main", live["role"])
	assert.Equal(t, "Sahil", live["name"])
	status, dup := e.do(plain(e.ownerID), http.MethodPost, e.store("/themes/"+live["id"].(string)+"/duplicate"), nil)
	require.Equal(t, http.StatusCreated, status, "%v", dup)
	status, prev := e.do(plain(e.ownerID), http.MethodPost, e.store("/themes/"+dup["id"].(string)+"/preview"), nil)
	require.Equal(t, http.StatusOK, status, "%v", prev)
	u := prev["url"].(string)
	_, query, ok := strings.Cut(u, "/?")
	require.True(t, ok, u)
	status, page := s.page("/?" + query)
	require.Equal(t, http.StatusOK, status, page)
	assert.Contains(t, page, "Previewing <strong>Copy of Sahil</strong> (not live)")
	status, _ = s.page("/collections/all")
	assert.Equal(t, http.StatusOK, status, "the preview cookie keeps working")
}

func TestThemeAdmin(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	status, lib := e.do(owner, http.MethodGet, e.store("/themes/library"), nil)
	require.Equal(t, http.StatusOK, status, "%v", lib)
	assert.Equal(t, "sahil", lib["data"].([]any)[0].(map[string]any)["key"])
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	id := th["id"].(string)
	assert.Equal(t, "unpublished", th["role"])

	// Code edits are checked: a broken section can't be saved.
	status, out := e.do(owner, http.MethodPut, e.store("/themes/"+id+"/file"), map[string]any{"path": "sections/broken.liquid",
		"content": "<div>{% if %}</div>{% schema %}{\"name\":\"B\"}{% endschema %}"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Contains(t, out["detail"], "sections/broken.liquid")
	status, out = e.do(owner, http.MethodPut, e.store("/themes/"+id+"/file"), map[string]any{"path": "snippets/hello.liquid", "content": "<p>Hello {{ name }}</p>"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/themes/"+id+"/file?path=snippets/hello.liquid"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "<p>Hello {{ name }}</p>", out["content"])

	// Publish, download, upload a copy, delete.
	status, out = e.do(owner, http.MethodPost, e.store("/themes/"+id+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "main", out["role"])
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/themes/"+id+"/download"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	require.NoError(t, err)
	assert.Greater(t, len(zr.File), 80)
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, e.store("/themes/upload"), bytes.NewReader(rec.Body.Bytes()))
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	req.Header.Set("Content-Type", "application/zip")
	rec2 := httptest.NewRecorder()
	e.router.ServeHTTP(rec2, req)
	require.Equal(t, http.StatusCreated, rec2.Code, rec2.Body.String())
	var up map[string]any
	require.NoError(t, json.Unmarshal(rec2.Body.Bytes(), &up))
	assert.Equal(t, "Sahil", up["name"])
	status, _ = e.do(owner, http.MethodDelete, e.store("/themes/"+id), nil)
	assert.Equal(t, http.StatusConflict, status, "the live theme can't be deleted")
	status, _ = e.do(owner, http.MethodDelete, e.store("/themes/"+up["id"].(string)), nil)
	assert.Equal(t, http.StatusNoContent, status)

	// A zip with a traversal path or junk is refused.
	var bad bytes.Buffer
	zw := zip.NewWriter(&bad)
	w, _ := zw.Create("../evil.liquid")
	_, _ = w.Write([]byte("x"))
	require.NoError(t, zw.Close())
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, e.store("/themes/upload"), bytes.NewReader(bad.Bytes()))
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec3 := httptest.NewRecorder()
	e.router.ServeHTTP(rec3, req)
	assert.Equal(t, http.StatusUnprocessableEntity, rec3.Code, rec3.Body.String())
}

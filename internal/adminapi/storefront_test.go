package adminapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/render"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
	themes_ "github.com/sooquna/sooquna/themes"
)

// storefront is a shopper on the themed storefront (cart API, checkout and
// the renderer, as cmd/storefront mounts them).
func (e *env) storefront() *shopper {
	e.t.Helper()
	sc, err := tenancy.NewResolver(e.tdb.Pool(), e.rc, slog.New(slog.NewTextHandler(io.Discard, nil))).ByID(context.Background(), e.storeID)
	require.NoError(e.t, err)
	rd := render.New(render.Config{Argon2: identity.FastArgon2}, e.tdb, e.rc, e.svc.Themes, e.svc.Media, e.svc.Checkout, e.svc.Customers, nil,
		slog.New(slog.NewTextHandler(&e.renderLog, nil)))
	rd.SetContent(e.svc.Content)
	rd.SetSearch(e.svc.Search)
	rd.SetFeatures(e.svc.Features)
	rd.SetAnalytics(e.svc.Analytics)
	rd.SetLaunchPreview(e.svc.Launchpad)
	rd.SetLoyalty(e.svc.Loyalty)
	rd.SetApps(e.svc.Apps)
	r := chi.NewRouter()
	r.Use(render.LocaleMiddleware)
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(tenancy.NewContext(r.Context(), sc)))
			})
		})
		r.Use(rd.PrimaryDomain)
		r.Use(e.svc.Apps.ProxyMiddleware(nil))
		e.svc.Customers.StorefrontRoutes(r, nil)
		e.svc.Checkout.StorefrontRoutes(r)
		e.svc.Invoices.StorefrontRoutes(r)
		e.svc.Account.Routes(r)
		e.svc.Engage.StorefrontRoutes(r)
		e.svc.OrderChanges.StorefrontRoutes(r)
		e.svc.Preorders.StorefrontRoutes(r)
		e.svc.Analytics.StorefrontRoutes(r)
		e.svc.Marketing.StorefrontRoutes(r)
		e.svc.GiftCards.StorefrontRoutes(r)
		e.svc.Downloads.StorefrontRoutes(r)
		e.svc.Loyalty.StorefrontRoutes(r)
		e.svc.Apps.StorefrontRoutes(r)
		rd.Routes(r)
	})
	// Mounted like cmd/storefront: chi then routes on its own path copy.
	outer := chi.NewRouter()
	outer.Mount("/", r)
	return &shopper{t: e.t, h: outer, cookies: map[string]*http.Cookie{}}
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
	assert.Contains(t, home, `id="sooquna-section-sections--header-group__header"`)
	assert.Contains(t, home, `id="sooquna-section-template--hero"`)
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

func (s *shopper) get(path string) (shopRes, string) {
	s.t.Helper()
	res, body := s.do(http.MethodGet, path, "", nil)
	return res, string(body)
}

func TestStorefrontPageCache(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	// cached pages are purged by the env bus (newEnv)
	p := e.createProduct(tshirt("Cached Shirt"))
	e.drainEvents()
	s := e.storefront()

	res, home := s.get("/")
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "MISS", res.Header.Get("X-Cache"))
	assert.Contains(t, res.Header.Get("Cache-Control"), "s-maxage=60")
	assert.Contains(t, res.Header.Get("Content-Security-Policy"), "frame-ancestors 'self'")
	assert.Contains(t, home, "Cached Shirt")
	res, again := s.get("/?utm_source=ig")
	assert.Equal(t, "HIT", res.Header.Get("X-Cache"), "tracking parameters share the cached page")
	assert.Equal(t, home, again)

	// A product change purges the store's pages.
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+p["id"].(string)), productInputOf(p, "Renamed Shirt"))
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.Positive(t, e.drainEvents())
	res, home = s.get("/")
	assert.Equal(t, "MISS", res.Header.Get("X-Cache"))
	assert.Contains(t, home, "Renamed Shirt")

	// Shoppers with a cart (or signed in) always get a fresh page.
	s.cookies["cart"] = &http.Cookie{Name: "cart", Value: "abc"}
	res, _ = s.get("/")
	assert.Equal(t, "MISS", res.Header.Get("X-Cache"))
	assert.Equal(t, "private, no-store", res.Header.Get("Cache-Control"))
	delete(s.cookies, "cart")

	res, _ = s.get("/search?q=shirt")
	assert.Equal(t, "noindex", res.Header.Get("X-Robots-Tag"))
}

func TestStorefrontRenderLimitsAndErrors(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	// cached pages are purged by the env bus (newEnv)
	s := e.storefront()
	s.page("/") // installs the theme (and caches the page)
	status, themes := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes"), nil)
	require.Equal(t, http.StatusOK, status)
	id := themes["data"].([]any)[0].(map[string]any)["id"].(string)
	// A runaway loop and a broken snippet in the live theme.
	for path, content := range map[string]string{
		"snippets/spin.liquid":           "{% for i in (1..1000000000) %}{% assign x = i %}{% endfor %}spun",
		"snippets/oops.liquid":           "{{ 'x' | money_with_currency: 'a', 'b', 'c', 'd' }}",
		"sections/custom-content.liquid": "{% render 'spin' %}{% render 'oops' %}{% schema %}{\"name\":\"Custom\"}{% endschema %}",
		"templates/index.json":           `{"sections":{"c":{"type":"custom-content"}},"order":["c"]}`,
	} {
		status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/themes/"+id+"/file"), map[string]any{"path": path, "content": content})
		require.Equal(t, http.StatusOK, status, "%s: %v", path, out)
	}
	require.Positive(t, e.drainEvents(), "theme edits purge cached pages")
	start := time.Now()
	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status)
	assert.Less(t, time.Since(start), 3*time.Second, "the loop is cut short")
	assert.Contains(t, home, "spun")
	assert.Contains(t, home, "<!-- Liquid error -->", "errors are hidden on the live site")
	status, errs := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes/"+id+"/errors"), nil)
	require.Equal(t, http.StatusOK, status, "%v", errs)
	var msgs []string
	for _, x := range errs["data"].([]any) {
		msgs = append(msgs, x.(map[string]any)["path"].(string)+": "+x.(map[string]any)["message"].(string))
	}
	joined := strings.Join(msgs, "\n")
	assert.Contains(t, joined, "render limit")
	assert.Contains(t, joined, "snippets/oops.liquid")
	e.renderLog.Reset()
}

func TestStorefrontSEO(t *testing.T) {
	e := newEnv(t)
	e.storeSettings() // behind the password
	e.createProduct(tshirt("Indexed Shirt"))
	s := e.storefront()
	_, robots := s.get("/robots.txt")
	assert.Equal(t, "User-agent: *\nDisallow: /\n", robots, "a store behind its password isn't crawled")
	res, _ := s.get("/sitemap.xml")
	assert.Equal(t, http.StatusNotFound, res.StatusCode)

	e.openStore()
	_, err := e.owner.Exec(context.Background(), `UPDATE stores SET version = version + 1 WHERE id = $1`, e.storeID) // nothing; epoch bump below
	require.NoError(t, err)
	require.NoError(t, cache.ForStore(e.storeID).BumpEpoch(context.Background(), e.rc))
	_, robots = s.get("/robots.txt")
	assert.Contains(t, robots, "Disallow: /cart")
	assert.Contains(t, robots, "Sitemap: https://shop.sooquna.test/sitemap.xml")
	res, idx := s.get("/sitemap.xml")
	require.Equal(t, http.StatusOK, res.StatusCode, idx)
	assert.Contains(t, idx, "<loc>https://shop.sooquna.test/sitemap_products_1.xml</loc>")
	_, products := s.get("/sitemap_products_1.xml")
	assert.Contains(t, products, "<loc>https://shop.sooquna.test/products/indexed-shirt</loc>")
	assert.Contains(t, products, `hreflang="ar" href="https://shop.sooquna.test/ar/products/indexed-shirt"`)
	_, pages := s.get("/sitemap_pages_1.xml")
	assert.Contains(t, pages, "/custom/size-guide")
	_, page2 := s.get("/collections/all?page=2")
	assert.Contains(t, page2, `<link rel="canonical" href="https://shop.sooquna.test/collections/all?page=2">`)

	// Other hosts redirect to the primary domain.
	_, err = e.owner.Exec(context.Background(), `INSERT INTO domains_index (hostname, store_id, is_primary) VALUES ('www.noor.example', $1, true)`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, tenancy.NewResolver(e.tdb.Pool(), e.rc, slog.New(slog.NewTextHandler(io.Discard, nil))).InvalidateStore(context.Background(), e.storeID))
	s = e.storefront()
	res, _ = s.get("/products/indexed-shirt?variant=1")
	assert.Equal(t, http.StatusMovedPermanently, res.StatusCode)
	assert.Equal(t, "https://www.noor.example/products/indexed-shirt?variant=1", res.Header.Get("Location"))
}

// productInputOf is an update body for a tshirt() product with a new title.
func productInputOf(p map[string]any, title string) map[string]any {
	b := tshirt(title)
	b["handle"], b["version"] = p["handle"], p["version"]
	for i, v := range b["variants"].([]map[string]any) {
		v["id"] = p["variants"].([]any)[i].(map[string]any)["id"]
	}
	return b
}

// An Arabic-first store: Arabic at /, English under /en, and links and the
// language switch follow; product images render as images.
func TestStorefrontArabicPrimary(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	_, err := e.owner.Exec(context.Background(), `UPDATE stores SET primary_locale = 'ar' WHERE id = $1`, e.storeID)
	require.NoError(t, err)
	e.createProduct(tshirt("Linen Shirt"))
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	s := e.storefront()

	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, home, `<html lang="ar" dir="rtl"`)
	assert.Contains(t, home, `href="/en/" hreflang="en"`, "the switch goes to English")
	assert.NotContains(t, home, `href="/ar/`, "Arabic has no prefix here")

	status, en := s.page("/en")
	require.Equal(t, http.StatusOK, status, en)
	assert.Contains(t, en, `<html lang="en" dir="ltr"`)
	assert.Contains(t, en, `href="/" hreflang="ar"`)
	assert.Contains(t, en, `href="/en/products/linen-shirt"`, "links stay in English")
	status, prod := s.page("/en/products/linen-shirt")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, prod, `<html lang="en" dir="ltr"`)
	assert.NotContains(t, prod, "&lt;img", "image tags aren't escaped")
}

// Fixes to a library theme version reach installed copies: files the
// merchant never edited update, new files appear, edited ones stay theirs.
func TestLibraryFixesReachInstalledThemes(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	s := e.storefront()
	s.page("/") // installs Sahil
	status, themes := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes"), nil)
	require.Equal(t, http.StatusOK, status)
	id := themes["data"].([]any)[0].(map[string]any)["id"].(string)
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/themes/"+id+"/file"), map[string]any{"path": "snippets/icon.liquid", "content": "mine"})
	require.Equal(t, http.StatusOK, status, "%v", out)

	lib := fstest.MapFS{}
	require.NoError(t, fs.WalkDir(themes_.FS, "sahil", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(themes_.FS, p)
		lib[p] = &fstest.MapFile{Data: b}
		return err
	}))
	lib["sahil/assets/base.css"].Data = append(append([]byte{}, lib["sahil/assets/base.css"].Data...), []byte("\n.fixed { color: red; }\n")...)
	lib["sahil/snippets/icon.liquid"] = &fstest.MapFile{Data: []byte("library fix")}
	lib["sahil/snippets/brand-new.liquid"] = &fstest.MapFile{Data: []byte("new")}
	_, err := themepkg.LoadLibrary(context.Background(), e.owner, lib)
	require.NoError(t, err)

	read := func(path string) string {
		status, f := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes/"+id+"/file?path="+path), nil)
		require.Equal(t, http.StatusOK, status, "%s: %v", path, f)
		return f["content"].(string)
	}
	assert.Contains(t, read("assets/base.css"), ".fixed { color: red; }")
	assert.Equal(t, "new", read("snippets/brand-new.liquid"))
	assert.Equal(t, "mine", read("snippets/icon.liquid"), "the merchant's edit is kept")
}

// Publishing a theme shows on the live store at once, without waiting for the
// worker to purge cached pages (and without a preview cookie).
func TestPublishPurgesPageCacheAtOnce(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.drainEvents()
	s := e.storefront()
	_, before := s.get("/")
	res, _ := s.get("/")
	require.Equal(t, "HIT", res.Header.Get("X-Cache"))

	owner := plain(e.ownerID)
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sufra"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	status, out := e.do(owner, http.MethodPost, e.store("/themes/"+th["id"].(string)+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)

	// No drainEvents: the worker hasn't run yet.
	res, after := s.get("/")
	assert.Equal(t, "MISS", res.Header.Get("X-Cache"))
	assert.NotEqual(t, before, after, "the new theme is live")
	assert.Contains(t, after, th["id"].(string), "assets come from the published theme")
}

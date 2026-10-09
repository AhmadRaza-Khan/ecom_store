package adminapi

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/render"
)

// form posts a urlencoded storefront form.
func (s *shopper) form(path string, v url.Values, hdr ...string) shopRes {
	s.t.Helper()
	res, _ := s.do(http.MethodPost, path, "application/x-www-form-urlencoded", strings.NewReader(v.Encode()), hdr...)
	return res
}

// raw sends a non-JSON admin request (CSV import).
func (e *env) raw(method, path, ctype string, body []byte) (int, []byte) {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// contentStore: an open store whose cached pages follow admin edits.
func (e *env) contentStore() *shopper {
	e.t.Helper()
	e.openStore()
	render.Subscribe(e.bus, e.rc)
	return e.storefront()
}

func (e *env) policyVersion(kind string) any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/policies"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	for _, p := range out["data"].([]any) {
		if p.(map[string]any)["kind"] == kind {
			return p.(map[string]any)["version"]
		}
	}
	e.t.Fatalf("no %s policy", kind)
	return nil
}

func (e *env) createPage(body map[string]any) map[string]any {
	e.t.Helper()
	status, p := e.do(plain(e.ownerID), http.MethodPost, e.store("/pages"), body)
	require.Equal(e.t, http.StatusCreated, status, "%v", p)
	e.drainEvents()
	return p
}

func TestPagesAndHandleRedirects(t *testing.T) {
	e := newEnv(t)
	s := e.contentStore()
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })

	p := e.createPage(map[string]any{"title": "About us", "body_html": "<p>We sell <em>linen</em>.</p>", "visible": true,
		"seo_description": "All about the shop"})
	assert.Equal(t, "about-us", p["handle"])
	status, about := s.page("/pages/about-us")
	require.Equal(t, http.StatusOK, status, about)
	assert.Contains(t, about, `<h1 class="h1 page-title">About us</h1>`)
	assert.Contains(t, about, "We sell <em>linen</em>.")
	assert.Contains(t, about, `content="All about the shop"`)

	// Same title: a unique handle.
	dup := e.createPage(map[string]any{"title": "About us"})
	assert.Equal(t, "about-us-1", dup["handle"])
	status, _ = s.page("/pages/about-us-1")
	assert.Equal(t, http.StatusNotFound, status, "hidden pages aren't shown")

	// Changing the handle leaves a 301 from the old URL.
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/pages/"+p["id"].(string)), map[string]any{
		"version": p["version"], "title": "About", "handle": "about", "body_html": p["body_html"], "visible": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	res, _ := s.get("/pages/about-us?ref=nav")
	assert.Equal(t, http.StatusMovedPermanently, res.StatusCode)
	assert.Equal(t, "/pages/about?ref=nav", res.Header.Get("Location"), "query strings carry over")
	status, _ = s.page("/pages/about")
	assert.Equal(t, http.StatusOK, status)
	status, rl := e.do(plain(e.ownerID), http.MethodGet, e.store("/redirects"), nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, rl["data"], 1)
	assert.Equal(t, true, rl["data"].([]any)[0].(map[string]any)["automatic"])

	// Stale version.
	status, _ = e.do(plain(e.ownerID), http.MethodPut, e.store("/pages/"+p["id"].(string)), map[string]any{
		"version": p["version"], "title": "Again"})
	assert.Equal(t, http.StatusConflict, status)

	// Contact template: the form posts, stores, and emails the store.
	_, err := e.owner.Exec(context.Background(), `UPDATE store_settings SET contact_email = 'hello@shop.example' WHERE store_id = $1`, e.storeID)
	require.NoError(t, err)
	status, tpls := e.do(plain(e.ownerID), http.MethodGet, e.store("/theme-templates?type=page"), nil)
	require.Equal(t, http.StatusOK, status, "%v", tpls)
	assert.Equal(t, []any{"contact"}, tpls["suffixes"])
	assert.Equal(t, []any{"size-guide"}, tpls["custom_pages"])
	e.createPage(map[string]any{"title": "Contact", "template_suffix": "contact", "visible": true})
	status, contact := s.page("/pages/contact")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, contact, `<form method="post" action="/contact"`)
	assert.Contains(t, contact, `name="form_type" value="contact"`)
	res = s.form("/contact", url.Values{"form_type": {"contact"}, "contact[name]": {"Mariam"}, "contact[email]": {"mariam@example.com"},
		"contact[body]": {"Do you ship to Al Khor?"}, "contact[order]": {"#1001"}}, "Referer", "https://shop.sooquna.test/pages/contact")
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	loc := res.Header.Get("Location")
	assert.True(t, strings.HasPrefix(loc, "/pages/contact?form_type=contact&contact_posted=true"), loc)
	_, thanks := s.page(strings.Split(loc, "#")[0])
	assert.Contains(t, thanks, "Thanks for your message")
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM messages WHERE store_id = $1 AND type = 'contact_form'
		AND recipient = 'hello@shop.example'`, e.storeID).Scan(&n))
	assert.Equal(t, 1, n, "the store is emailed")
	status, subs := e.do(plain(e.ownerID), http.MethodGet, e.store("/form-submissions"), nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, subs["data"], 1)
	sub := subs["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "Do you ship to Al Khor?", sub["body"])
	assert.Equal(t, map[string]any{"order": "#1001"}, sub["fields"])
	assert.EqualValues(t, 1, subs["unread"])

	// A bot filling the honeypot is kept aside and not emailed.
	s.form("/contact", url.Values{"form_type": {"contact"}, "contact[email]": {"bot@example.com"}, "contact[body]": {"cheap http://x.example"},
		"contact[website]": {"http://spam.example"}}, "Referer", "https://shop.sooquna.test/pages/contact")
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM messages WHERE store_id = $1 AND type = 'contact_form'`, e.storeID).Scan(&n))
	assert.Equal(t, 1, n)
	_, spam := e.do(plain(e.ownerID), http.MethodGet, e.store("/form-submissions?spam=true"), nil)
	assert.Len(t, spam["data"], 1)
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/form-submissions/mark"), map[string]any{"action": "read", "ids": []any{sub["id"]}})
	require.Equal(t, http.StatusOK, status)
	_, subs = e.do(plain(e.ownerID), http.MethodGet, e.store("/form-submissions"), nil)
	assert.EqualValues(t, 0, subs["unread"])

	// A theme without a page template (older copies) still shows pages.
	status, themes := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes"), nil)
	require.Equal(t, http.StatusOK, status)
	themeID := themes["data"].([]any)[0].(map[string]any)["id"].(string)
	_, err = e.owner.Exec(context.Background(), `DELETE FROM theme_files WHERE store_id = $1 AND theme_id = $2 AND path = 'templates/page.json'`, e.storeID, themeID)
	require.NoError(t, err)
	_, err = e.owner.Exec(context.Background(), `UPDATE themes SET version = version + 1 WHERE store_id = $1 AND id = $2`, e.storeID, themeID)
	require.NoError(t, err)
	require.NoError(t, cache.ForStore(e.storeID).BumpEpoch(context.Background(), e.rc))
	status, plainPage := s.page("/pages/about")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, plainPage, `<h1 class="h1">About</h1>`)
	assert.NotContains(t, plainPage, "Liquid error")

	// Deleting a page hides it.
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/pages/bulk"), map[string]any{"action": "delete", "ids": []any{p["id"]}})
	require.Equal(t, http.StatusOK, status)
	e.drainEvents()
	status, _ = s.page("/pages/about")
	assert.Equal(t, http.StatusNotFound, status)
}

func TestContentSanitization(t *testing.T) {
	e := newEnv(t)
	payloads := `<p>ok</p><script>alert(1)</script><img src=x onerror=alert(1)><a href="javascript:alert(1)">x</a>` +
		`<svg onload=alert(1)></svg><iframe src="https://evil.example/x"></iframe><style>body{display:none}</style>` +
		`<div style="background:url(javascript:alert(1))">s</div><form action="https://evil.example"><input name=p></form>` +
		`<iframe src="https://www.youtube.com/embed/abc123" allowfullscreen></iframe><a href="https://ok.example" target="_blank">ok</a>`
	p := e.createPage(map[string]any{"title": "XSS", "body_html": payloads})
	body := p["body_html"].(string)
	for _, bad := range []string{"<script", "onerror", "javascript:", "onload", "evil.example", "<style", "<form", "<input"} {
		assert.NotContains(t, strings.ToLower(body), bad)
	}
	assert.Contains(t, body, `<iframe src="https://www.youtube.com/embed/abc123"`, "video embeds are allowed")
	assert.Contains(t, body, `rel="nofollow noreferrer noopener"`)
	assert.Contains(t, body, "<p>ok</p>")

	status, b := e.do(plain(e.ownerID), http.MethodPost, e.store("/blogs"), map[string]any{"title": "News"})
	require.Equal(t, http.StatusCreated, status, "%v", b)
	status, a := e.do(plain(e.ownerID), http.MethodPost, e.store("/articles"), map[string]any{"blog_id": b["id"], "title": "Post",
		"body_html": payloads, "summary_html": `<b onmouseover=alert(1)>hi</b>`})
	require.Equal(t, http.StatusCreated, status, "%v", a)
	assert.NotContains(t, a["body_html"], "<script")
	assert.Equal(t, "<b>hi</b>", a["summary_html"])
	status, pol := e.do(plain(e.ownerID), http.MethodPut, e.store("/policies/refund"), map[string]any{"version": e.policyVersion("refund"), "title": "Refunds",
		"body_html": `<h2>Returns</h2><img src=x onerror=alert(1)>`})
	require.Equal(t, http.StatusOK, status, "%v", pol)
	assert.NotContains(t, pol["body_html"], "onerror")
}

func TestBlogsCommentsAndFeed(t *testing.T) {
	e := newEnv(t)
	s := e.contentStore()
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	status, b := e.do(plain(e.ownerID), http.MethodPost, e.store("/blogs"), map[string]any{"title": "Journal", "comments": "moderated"})
	require.Equal(t, http.StatusCreated, status, "%v", b)
	mk := func(title string, tags []string, visible bool) map[string]any {
		status, a := e.do(plain(e.ownerID), http.MethodPost, e.store("/articles"), map[string]any{"blog_id": b["id"], "title": title,
			"author": "Noor", "body_html": "<p>" + title + " body</p>", "tags": tags, "visible": visible})
		require.Equal(t, http.StatusCreated, status, "%v", a)
		return a
	}
	first := mk("Linen care", []string{"Care", "Linen"}, true)
	mk("Summer edit", []string{"Style"}, true)
	mk("Draft post", nil, false)
	e.drainEvents()

	status, blog := s.page("/blogs/journal")
	require.Equal(t, http.StatusOK, status, blog)
	assert.Contains(t, blog, "Linen care")
	assert.Contains(t, blog, "Summer edit")
	assert.NotContains(t, blog, "Draft post")
	assert.Contains(t, blog, `href="/blogs/journal/tagged/care"`)
	_, tagged := s.page("/blogs/journal/tagged/care")
	assert.Contains(t, tagged, "Linen care")
	assert.NotContains(t, tagged, "Summer edit")
	status, _ = s.page("/blogs/journal/draft-post")
	assert.Equal(t, http.StatusNotFound, status)

	res, atom := s.get("/blogs/journal.atom")
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, res.Header.Get("Content-Type"), "application/atom+xml")
	assert.Contains(t, atom, "<title>Linen care</title>")
	assert.NotContains(t, atom, "Draft post")
	_, sm := s.get("/sitemap_pages_1.xml")
	assert.Contains(t, sm, "/blogs/journal/linen-care")

	status, art := s.page("/blogs/journal/linen-care")
	require.Equal(t, http.StatusOK, status, art)
	assert.Contains(t, art, "Linen care body")
	assert.Contains(t, art, `action="/blogs/journal/linen-care/comments"`)
	assert.Contains(t, art, "Comments are approved before they appear.")

	// Moderated: the comment waits for approval.
	res = s.form("/blogs/journal/linen-care/comments", url.Values{"form_type": {"new_comment"}, "comment[author]": {"Huda"},
		"comment[email]": {"huda@example.com"}, "comment[body]": {"Lovely tips, thank you!"}})
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	loc := strings.Split(res.Header.Get("Location"), "#")[0]
	_, after := s.page(loc)
	assert.Contains(t, after, "will appear once it")
	assert.NotContains(t, after, "Lovely tips")
	s.form("/blogs/journal/linen-care/comments", url.Values{"comment[author]": {"Bot"}, "comment[email]": {"b@example.com"},
		"comment[body]": {"buy http://a.example http://b.example"}, "comment[website]": {"x"}})

	status, pending := e.do(plain(e.ownerID), http.MethodGet, e.store("/comments?status=pending"), nil)
	require.Equal(t, http.StatusOK, status, "%v", pending)
	require.Len(t, pending["data"], 1)
	_, spam := e.do(plain(e.ownerID), http.MethodGet, e.store("/comments?status=spam"), nil)
	assert.Len(t, spam["data"], 1, "honeypot comments go to spam")
	var notes int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM admin_notifications WHERE store_id = $1 AND type = 'comment_pending'`,
		e.storeID).Scan(&notes))
	assert.Equal(t, 1, notes)
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/comments/moderate"), map[string]any{
		"ids": []any{pending["data"].([]any)[0].(map[string]any)["id"]}, "status": "published"})
	require.Equal(t, http.StatusOK, status)
	e.drainEvents()
	_, art = s.page("/blogs/journal/linen-care")
	assert.Contains(t, art, "Lovely tips, thank you!")
	assert.Contains(t, art, "1 comment")

	// Renaming the blog redirects the blog and its posts.
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/blogs/"+b["id"].(string)), map[string]any{"version": b["version"],
		"title": "Journal", "handle": "stories", "comments": "moderated"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	res, _ = s.get("/blogs/journal/linen-care")
	assert.Equal(t, http.StatusMovedPermanently, res.StatusCode)
	assert.Equal(t, "/blogs/stories/linen-care", res.Header.Get("Location"))
	_ = first
}

func TestScheduledPublishing(t *testing.T) {
	e := newEnv(t)
	s := e.contentStore()
	soon := time.Now().Add(-time.Second).UTC()
	p := e.createPage(map[string]any{"title": "Sale", "visible": false, "publish_at": time.Now().Add(time.Hour).UTC()})
	assert.Equal(t, false, p["visible"])
	assert.NotNil(t, p["publish_at"])
	_, err := e.owner.Exec(context.Background(), `UPDATE pages SET publish_at = $1 WHERE id = $2`, soon, p["id"])
	require.NoError(t, err)
	status, _ := s.page("/pages/sale")
	assert.Equal(t, http.StatusNotFound, status)

	w := &content.PublishWorker{Content: e.svc.Content, Pool: e.plat, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	require.NoError(t, w.Work(context.Background(), nil))
	require.Positive(t, e.drainEvents(), "publishing purges cached pages")
	status, _ = s.page("/pages/sale")
	assert.Equal(t, http.StatusOK, status)
	status, got := e.do(plain(e.ownerID), http.MethodGet, e.store("/pages/"+p["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, got["visible"])
	assert.Nil(t, got["publish_at"])
}

func TestMenusFollowHandles(t *testing.T) {
	e := newEnv(t)
	s := e.contentStore()
	prod := e.createProduct(tshirt("Menu Shirt"))
	status, menus := e.do(plain(e.ownerID), http.MethodGet, e.store("/menus"), nil)
	require.Equal(t, http.StatusOK, status, "%v", menus)
	require.Len(t, menus["data"], 2, "main menu and footer by default")
	main := menus["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "main-menu", main["handle"])

	items := []map[string]any{{"title": "Home", "type": "home"},
		{"title": "Shop", "type": "catalog", "items": []map[string]any{
			{"title": "Shirt", "type": "product", "ref": prod["id"]},
			{"title": "Refunds", "type": "policy", "ref": "refund"},
			{"title": "Blog", "type": "url", "url": "https://blog.example.com"}}}}
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/menus/"+main["id"].(string)), map[string]any{
		"version": main["version"], "handle": "main-menu", "title": "Main menu", "items": items})
	require.Equal(t, http.StatusOK, status, "%v", out)
	shirt := out["items"].([]any)[1].(map[string]any)["items"].([]any)[0].(map[string]any)
	assert.Equal(t, "/products/menu-shirt", shirt["href"])

	// Bad links and too-deep trees are refused.
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/menus"), map[string]any{"title": "X",
		"items": []map[string]any{{"title": "Bad", "type": "url", "url": "javascript:alert(1)"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	deep := map[string]any{"title": "4", "type": "home"}
	for i := 3; i >= 1; i-- {
		deep = map[string]any{"title": "l", "type": "home", "items": []map[string]any{deep}}
	}
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/menus"), map[string]any{"title": "Deep", "items": []map[string]any{deep}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/menus/"+main["id"].(string)), nil)
	assert.Equal(t, http.StatusConflict, status, "the main menu can't be deleted")

	// The product's new handle shows in the menu and its old URL redirects.
	upd := productInputOf(prod, "Menu Shirt")
	upd["handle"] = "menu-shirt-2"
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+prod["id"].(string)), upd)
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	_, home := s.page("/")
	assert.Contains(t, home, `href="/products/menu-shirt-2"`)
	assert.Contains(t, home, `href="/policies/refund-policy"`)
	res, _ := s.get("/products/menu-shirt")
	assert.Equal(t, http.StatusMovedPermanently, res.StatusCode)
	assert.Equal(t, "/products/menu-shirt-2", res.Header.Get("Location"))

	// A deleted target is flagged in the admin and left out of the store.
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/products/"+prod["id"].(string)), nil)
	require.Equal(t, http.StatusNoContent, status)
	e.drainEvents()
	_, m := e.do(plain(e.ownerID), http.MethodGet, e.store("/menus/"+main["id"].(string)), nil)
	shirt = m["items"].([]any)[1].(map[string]any)["items"].([]any)[0].(map[string]any)
	assert.Equal(t, true, shirt["missing"])
	_, home = s.page("/")
	assert.NotContains(t, home, "/products/menu-shirt-2")

	status, lt := e.do(plain(e.ownerID), http.MethodGet, e.store("/link-targets?type=policy&q=refund"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, lt["data"], 1)
}

func TestRedirectsAdmin(t *testing.T) {
	e := newEnv(t)
	s := e.contentStore()
	mk := func(path, target string, force bool) (int, map[string]any) {
		return e.do(plain(e.ownerID), http.MethodPost, e.store("/redirects"), map[string]any{"path": path, "target": target, "force": force})
	}
	status, r1 := mk("https://shop.sooquna.test/Old-Shirts/", "/collections/all", false)
	require.Equal(t, http.StatusCreated, status, "%v", r1)
	assert.Equal(t, "/Old-Shirts", r1["path"], "host and trailing slash are dropped")
	status, _ = mk("/old-shirts", "/x", false)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "paths are unique, ignoring case")
	status, _ = mk("/a", "/a", false)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a redirect to itself")
	_, _ = mk("/b", "/c", false)
	status, _ = mk("/c", "/b", false)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a loop")
	status, _ = mk("/d", "javascript:alert(1)", false)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	e.drainEvents()

	res, _ := s.get("/old-shirts?utm_source=x")
	assert.Equal(t, http.StatusMovedPermanently, res.StatusCode)
	assert.Equal(t, "/collections/all?utm_source=x", res.Header.Get("Location"))

	// Without force, a page that exists wins; with force, the redirect does.
	_, _ = mk("/collections/all", "/pages/elsewhere", false)
	e.drainEvents()
	status, _ = s.page("/collections/all")
	assert.Equal(t, http.StatusOK, status)
	_, _ = mk("/search", "/collections/all", true)
	e.drainEvents()
	res, _ = s.get("/search")
	assert.Equal(t, http.StatusMovedPermanently, res.StatusCode)

	// CSV round trip; bad rows are reported, good ones kept.
	csv := "Redirect from,Redirect to\n/summer-sale,/collections/all\n/bad,javascript:alert(1)\n/old-shirts,/dup\n/winter,https://example.com/w\n"
	status, raw := e.raw(http.MethodPost, e.store("/redirects/import"), "text/csv", []byte(csv))
	require.Equal(t, http.StatusOK, status, string(raw))
	assert.Contains(t, string(raw), `"created":2`)
	assert.Contains(t, string(raw), `"row":3`)
	assert.Contains(t, string(raw), `"row":4`)
	status, raw = e.raw(http.MethodGet, e.store("/redirects/export"), "", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(raw), "Redirect from,Redirect to\n")
	assert.Contains(t, string(raw), "/summer-sale,/collections/all")
	assert.Equal(t, 1, e.auditCount("redirect.exported"))
}

func TestPoliciesAndPreferences(t *testing.T) {
	e := newEnv(t)
	s := e.contentStore()
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	status, pols := e.do(plain(e.ownerID), http.MethodGet, e.store("/policies"), nil)
	require.Equal(t, http.StatusOK, status, "%v", pols)
	assert.Len(t, pols["data"], 6, "drafted from the store's details")
	status, pol := e.do(plain(e.ownerID), http.MethodPut, e.store("/policies/refund"), map[string]any{"version": e.policyVersion("refund"), "title": "Refund policy",
		"body_html": "<p>Returns within 14 days.</p>"})
	require.Equal(t, http.StatusOK, status, "%v", pol)
	e.drainEvents()
	status, page := s.page("/policies/refund-policy")
	require.Equal(t, http.StatusOK, status, page)
	assert.Contains(t, page, `<div class="shopify-policy__container`)
	assert.Contains(t, page, "Returns within 14 days.")
	status, _ = s.page("/policies/nope")
	assert.Equal(t, http.StatusNotFound, status)

	// Home SEO and the storefront password.
	status, prefs := e.do(plain(e.ownerID), http.MethodGet, e.store("/online-store/preferences"), nil)
	require.Equal(t, http.StatusOK, status, "%v", prefs)
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/online-store/preferences"), map[string]any{"version": prefs["version"],
		"home_title": "Linen for Doha", "home_description": "Light clothes", "password_enabled": true, "spam_protection": true})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a password is needed: %v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/online-store/preferences"), map[string]any{"version": prefs["version"],
		"home_title": "Linen for Doha", "home_description": "Light clothes", "password_enabled": true, "password": "sesame",
		"password_message": "Back on the 1st", "spam_protection": true, "blocked_countries": []string{"kp"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["password_set"])
	assert.Equal(t, []any{"KP"}, out["blocked_countries"])

	res, _ := s.get("/")
	assert.Equal(t, http.StatusFound, res.StatusCode)
	_, pw := s.page("/password")
	assert.Contains(t, pw, "Back on the 1st")
	res = s.form("/password", url.Values{"password": {"wrong"}})
	assert.Equal(t, "/password?error=1", res.Header.Get("Location"))
	res = s.form("/password", url.Values{"password": {"sesame"}})
	assert.Equal(t, "/", res.Header.Get("Location"))
	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, home, "<title>Linen for Doha – Shop</title>")
	assert.Contains(t, home, `content="Light clothes"`)

	// Blocked countries see a notice.
	res, body := s.do(http.MethodGet, "/", "", nil, "CF-IPCountry", "KP")
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	assert.Contains(t, string(body), "available in your country")
}

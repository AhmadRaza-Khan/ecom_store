package adminapi

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The "Create a custom page" tutorial (sooquna.com/docs, specs 33 §6) works
// verbatim: its code, read from the docs page itself, saved on the live
// theme, renders at /custom/<name> and through a store page.
func TestDocsCustomPageTutorial(t *testing.T) {
	src, err := os.ReadFile("../../web/marketing/src/content/docs/docs/getting-started/custom-page.mdx")
	require.NoError(t, err)
	m := regexp.MustCompile("(?s)\n( *)```liquid title=\"(custom_pages/[a-z0-9-]+\\.liquid)\"\n(.*?)\n *```").FindSubmatch(src)
	require.NotNil(t, m, "the tutorial has a custom page code block")
	indent, path := string(m[1]), string(m[2])
	var lines []string
	for _, l := range strings.Split(string(m[3]), "\n") {
		lines = append(lines, strings.TrimPrefix(l, indent))
	}
	code := strings.Join(lines, "\n")
	name := strings.TrimSuffix(strings.TrimPrefix(path, "custom_pages/"), ".liquid")

	e := newEnv(t)
	e.openStore()
	owner := plain(e.ownerID)
	e.createProduct(map[string]any{"title": "Dates gift box", "status": "active",
		"variants": []map[string]any{{"price": "85.00", "sku": "DATES-1"}}})
	s := e.storefront()
	status, _ := s.page("/") // installs the default theme
	require.Equal(t, http.StatusOK, status)
	status, themes := e.do(owner, http.MethodGet, e.store("/themes"), nil)
	require.Equal(t, http.StatusOK, status, "%v", themes)
	var live string
	for _, th := range themes["data"].([]any) {
		if th.(map[string]any)["role"] == "main" {
			live = th.(map[string]any)["id"].(string)
		}
	}
	require.NotEmpty(t, live)

	// Steps 1–3: add the file with the tutorial's code and save.
	status, out := e.do(owner, http.MethodPut, e.store("/themes/"+live+"/code/file"), map[string]any{"path": path, "create": true, "content": code})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Step 4: the page, as the tutorial describes it.
	status, body := s.page("/custom/" + name)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "<h1>Ramadan offers</h1>")
	assert.Contains(t, body, "Our picks for Ramadan, delivered before Iftar.")
	assert.Contains(t, body, "Dates gift box")
	assert.Contains(t, body, "85.00")
	assert.Contains(t, body, "<title>Ramadan offers")
	assert.NotContains(t, body, "Liquid error")

	// Step 5: a store page using it.
	e.createPage(map[string]any{"title": "Ramadan", "body_html": "<p>Iftar boxes ship daily until the last night of Ramadan.</p>",
		"custom_page_name": name, "visible": true})
	status, body = s.page("/pages/ramadan")
	require.Equal(t, http.StatusOK, status, body)
	require.NotContains(t, body, "Liquid error", e.renderLog.String())
	assert.Contains(t, body, "<h1>Ramadan</h1>")
	assert.Contains(t, body, "Iftar boxes ship daily")
	assert.Contains(t, body, "Dates gift box")

	// Newsletter forms post to /contact as 'customer' (Shopify) or 'newsletter'.
	for _, typ := range []string{"customer", "newsletter"} {
		res := s.form("/contact", url.Values{"form_type": {typ}, "contact[email]": {typ + "@example.com"}, "contact[tags]": {"newsletter"}},
			"Referer", "https://shop.sooquna.test/")
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		assert.Equal(t, "/?form_type="+typ+"&contact_posted=true", res.Header.Get("Location"))
		var n int
		require.NoError(t, e.owner.QueryRow(t.Context(), `SELECT count(*) FROM customers WHERE store_id = $1 AND email = $2`, e.storeID, typ+"@example.com").Scan(&n))
		assert.Equal(t, 1, n, typ)
	}
}

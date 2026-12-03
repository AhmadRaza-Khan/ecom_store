package adminapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/checkout"
)

var appsConfigRe = regexp.MustCompile(`(?s)<script type="application/json" id="sooquna-apps">(.*?)</script>`)

// appsConfig is a page's checkout extensions and pixels (the JSON apps.js reads).
func appsConfig(t *testing.T, page string) map[string]any {
	t.Helper()
	m := appsConfigRe.FindStringSubmatch(page)
	require.NotNil(t, m, "the page has no apps config")
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(m[1]), &out), m[1])
	return out
}

// Checkout UI extensions and app pixels (specs-v2/43 §5, pass 4): checked
// on upload, switched on per store, run on checkout, thank-you and order
// status pages with a snapshot that holds no contact details; attributes
// and items they add go through checkout; their backend calls carry a
// session token; app pixels run in the customer events sandbox.
func TestAppCheckoutExtensions(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	ctx := context.Background()
	mfa := stepped(e.ownerID)
	owner := plain(e.ownerID)

	// The app's backend.
	var mu sync.Mutex
	var got []*http.Request
	var bodies []string
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, bodies = append(got, r), append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"offer":"gift-box"}`))
	}))
	t.Cleanup(backend.Close)
	e.svc.Apps.AllowPrivateEndpoints(backend.Client().Transport.(*http.Transport).TLSClientConfig)

	// A product, shipping and cash on delivery.
	doha := e.location("Doha")
	e.provisionShipping()
	g := e.generalProfile()
	group := g["groups"].([]any)[0].(map[string]any)
	zone := group["zones"].([]any)[0].(map[string]any)
	status, out := e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), map[string]any{
		"name": "General", "version": g["version"], "groups": []any{map[string]any{"id": group["id"], "location_ids": []string{doha},
			"zones": []any{map[string]any{"id": zone["id"], "name": "Domestic", "countries": []any{map[string]any{"code": "QA"}},
				"rates": []any{map[string]any{"name": "Standard", "price": "15"}}}}}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	shirt := tshirt("Extension Tee")
	shirt["variants"] = []map[string]any{
		{"options": []string{"S", "Red"}, "price": "50", "sku": "ET-S", "inventory_quantities": []map[string]any{{"location_id": doha, "available": 5}}},
		{"options": []string{"M", "Red"}, "price": "20", "sku": "ET-M", "inventory_quantities": []map[string]any{{"location_id": doha, "available": 5}}},
	}
	prod := e.createProduct(shirt)
	variant, giftBox := e.variantOf(prod, 0), e.variantOf(prod, 1)
	var version int
	_ = e.owner.QueryRow(ctx, `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&version)
	status, out = e.do(mfa, http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "version": version})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// A partner app.
	dev := e.user("ui@agency.example", true)
	var org string
	require.NoError(t, e.owner.QueryRow(ctx, `INSERT INTO organizations (id, type, name, referral_code, partner_status)
		VALUES (gen_random_uuid(), 'partner', 'UI Agency', 'UIAGENCY', 'approved') RETURNING id::text`).Scan(&org))
	_, err := e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, dev)
	require.NoError(t, err)
	status, papp := e.do(plain(dev), http.MethodPost, "/admin/v1/partners/"+org+"/apps", map[string]any{"name": "Gift Upsell", "handle": "gift-upsell",
		"developer_email": "ui@agency.example", "redirect_urls": []string{"https://agency.example/callback"}, "scopes": []string{"read_products"}})
	require.Equal(t, http.StatusCreated, status, "%v", papp)
	appID, clientID, secret := papp["id"].(string), papp["client_id"].(string), papp["client_secret"].(string)
	versions := "/admin/v1/partners/" + org + "/apps/" + appID + "/versions"
	manifest := func(v string, proxy bool) string {
		m := fmt.Sprintf(`name = "Gift Upsell"
handle = "gift-upsell"
version = %q
app_url = "https://agency.example/app"
redirect_urls = ["https://agency.example/callback"]
scopes = ["read_products"]
api_version = "2026-10"
`, v)
		if proxy {
			m += fmt.Sprintf("\n[app_proxy]\nurl = %q\nsubpath = \"gift-upsell\"\n", backend.URL+"/api")
		}
		return m
	}

	// Checks: an unknown target, network access without an app backend, a
	// pixel without a purpose — refused.
	bad := map[string]string{
		"extensions/checkout_ui/a/extension.js":   `sooquna.extend(() => [])`,
		"extensions/checkout_ui/a/extension.json": `{"target":"checkout.nowhere"}`,
		"extensions/checkout_ui/b/extension.js":   `sooquna.extend(() => [])`,
		"extensions/checkout_ui/b/extension.json": `{"target":"checkout.summary","network_access":true}`,
		"extensions/pixels/p/pixel.js":            `analytics.subscribe("all_events", function () {})`,
		"extensions/pixels/p/pixel.json":          `{"purposes":["everything"]}`,
	}
	status, out = e.rawAs(dev, http.MethodPost, versions, "application/zip", appBundle(t, manifest("0.9.0", false), bad))
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	msg := fmt.Sprint(out["errors"])
	assert.Contains(t, msg, "checks.checkout_ui")
	assert.Contains(t, msg, `target "checkout.nowhere"`)
	assert.Contains(t, msg, "add [app_proxy]")
	assert.Contains(t, msg, "checks.pixels")

	files := map[string]string{
		"extensions/checkout_ui/upsell/extension.js": `sooquna.extend((api) => [sooquna.ui.Banner({ title: api.settings.headline })])`,
		"extensions/checkout_ui/upsell/extension.json": `{"name":"Gift box offer","target":"checkout.summary","default_on":true,"network_access":true,
			"settings":[{"type":"text","id":"headline","label":"Headline","default":"Add a gift box"}]}`,
		"extensions/checkout_ui/thanks/extension.js":   `sooquna.extend(() => [sooquna.ui.Text({}, "Thanks from the app")])`,
		"extensions/checkout_ui/thanks/extension.json": `{"name":"Survey","target":"thank_you"}`,
		"extensions/checkout_ui/status/extension.js":   `sooquna.extend((api) => [sooquna.ui.Text({}, api.data.order.name)])`,
		"extensions/checkout_ui/status/extension.json": `{"name":"Order help","target":"order_status","default_on":true}`,
		"extensions/pixels/tracker/pixel.js":           `analytics.subscribe("checkout_completed", function (e) { /* app-pixel-zq7 */ fetch("https://px.example/?a=" + settings.account) })`,
		"extensions/pixels/tracker/pixel.json": `{"name":"Gift tracker","default_on":true,"purposes":["marketing"],
			"settings":[{"type":"text","id":"account","label":"Account","default":"acc-1"}]}`,
	}
	status, v1 := e.rawAs(dev, http.MethodPost, versions+"?release=true", "application/zip", appBundle(t, manifest("1.0.0", true), files))
	require.Equal(t, http.StatusCreated, status, "%v", v1)
	checks := map[string]string{}
	for _, c := range v1["checks"].([]any) {
		c := c.(map[string]any)
		checks[c["key"].(string)] = c["status"].(string)
	}
	assert.Equal(t, "pass", checks["checkout_ui"], "%v", v1["checks"])
	assert.Equal(t, "pass", checks["pixels"], "%v", v1["checks"])
	v1ID := v1["id"].(string)

	status, out = e.do(mfa, http.MethodPost, e.store("/apps/install"), map[string]any{"client_id": clientID, "redirect_uri": "https://agency.example/callback"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, list := e.do(owner, http.MethodGet, e.store("/installed-apps"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	ia := list["data"].([]any)[0].(map[string]any)
	storeApp := ia["id"].(string)
	require.Len(t, ia["checkout_extensions"], 3)
	require.Len(t, ia["pixels"], 1)
	assert.Equal(t, []any{"marketing"}, ia["pixels"].([]any)[0].(map[string]any)["purposes"])

	// The checkout page runs the summary extension with its settings, and
	// feeds the sandbox; the snapshot holds no contact details.
	s := e.storefront()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	patch := map[string]any{"email": "noor@example.com", "phone": "+97455123456",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
			"address1": "Building 12, Street 950, Zone 66"}}
	status, out = s.api(http.MethodPatch, token, "", patch)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, page := s.page("/checkouts/" + token)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, `data-ext-target="checkout.summary"`)
	assert.NotContains(t, page, `data-ext-target="thank_you"`)
	assert.Contains(t, page, `/checkout-assets/apps.js?v=`)
	cfg := appsConfig(t, page)
	exts := cfg["extensions"].([]any)
	require.Len(t, exts, 1, "only the checkout page's targets")
	ext := exts[0].(map[string]any)
	assert.Equal(t, "gift-upsell", ext["app"])
	assert.Equal(t, "/cdn/apps/"+v1ID+"/checkout/upsell.js", ext["src"])
	assert.Equal(t, "Add a gift box", ext["settings"].(map[string]any)["headline"])
	assert.Equal(t, true, ext["network"])
	assert.Equal(t, true, cfg["editable"])
	assert.NotEmpty(t, cfg["pixels"].(map[string]any)["key"])
	assert.Equal(t, "checkout_started", cfg["events"].([]any)[0].(map[string]any)["name"])
	data := cfg["data"].(map[string]any)["checkout"].(map[string]any)
	assert.Equal(t, float64(5000), data["subtotal"])
	assert.Equal(t, "Doha", data["delivery_address"].(map[string]any)["city"])
	snapshot := appsConfigRe.FindString(page)
	for _, secretish := range []string{"noor@example.com", "97455123456", "Noor", "Building 12"} {
		assert.NotContains(t, snapshot, secretish, "contact details stay out of the extensions' snapshot")
	}

	// The extension's code and the worker it runs in.
	res, js := s.do(http.MethodGet, "/cdn/apps/"+v1ID+"/checkout/upsell.js", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(js), "sooquna.extend")
	assert.Contains(t, res.Header.Get("Content-Type"), "javascript")
	res, _ = s.do(http.MethodGet, "/cdn/apps/"+v1ID+"/checkout/..%2Fpixels.js", "", nil)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	res, _ = s.do(http.MethodGet, "/checkout-assets/extension-worker.js", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, checkout.WorkerCSP, res.Header.Get("Content-Security-Policy"), "no network from the worker")
	res, _ = s.do(http.MethodGet, "/checkout-assets/apps.js", "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)

	// Attributes and an added item, through checkout.
	status, out = s.api(http.MethodPatch, token, "", map[string]any{"attributes": map[string]any{"gift_box": "yes", "note_for_packer": "Wrap it"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "yes", out["apps"].(map[string]any)["checkout"].(map[string]any)["attributes"].(map[string]any)["gift_box"])
	status, out = s.api(http.MethodPatch, token, "", map[string]any{"attributes": map[string]any{"note_for_packer": nil}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotContains(t, out["apps"].(map[string]any)["checkout"].(map[string]any)["attributes"], "note_for_packer")
	many := map[string]any{}
	for i := range 60 {
		many[fmt.Sprintf("k%d", i)] = "v"
	}
	status, out = s.api(http.MethodPatch, token, "", map[string]any{"attributes": many})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = s.api(http.MethodPatch, token, "", map[string]any{"add_line": map[string]any{"variant_id": "6a0e0000-0000-4000-8000-000000000000", "quantity": 1}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "an item that doesn't exist: %v", out)
	status, out = s.api(http.MethodPatch, token, "", map[string]any{"add_line": map[string]any{"variant_id": giftBox, "quantity": 1}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(7000), out["apps"].(map[string]any)["checkout"].(map[string]any)["subtotal"])

	// The app's backend, through Sooquna with a session token.
	fetch := func(body map[string]any, hdr ...string) (int, map[string]any) {
		t.Helper()
		return s.json(http.MethodPost, "/.sooquna/extensions/gift-upsell/fetch", body, hdr...)
	}
	call := map[string]any{"extension": "upsell", "checkout": token, "path": "/offers?size=m", "method": "POST", "body": `{"variant":"x"}`}
	status, _ = fetch(call)
	assert.Equal(t, http.StatusForbidden, status, "only checkout pages")
	status, out = fetch(call, "X-Sooquna-Checkout", "1", "Origin", "https://evil.example")
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	status, out = fetch(call, "X-Sooquna-Checkout", "1")
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(200), out["status"])
	assert.Equal(t, `{"offer":"gift-box"}`, out["body"])
	mu.Lock()
	require.Len(t, got, 1)
	req, reqBody := got[0], bodies[0]
	mu.Unlock()
	assert.Equal(t, "/api/offers", req.URL.Path)
	assert.Equal(t, "m", req.URL.Query().Get("size"))
	assert.Equal(t, `{"variant":"x"}`, reqBody)
	assert.Empty(t, req.Header.Get("Cookie"), "the buyer's cookies stay with Sooquna")
	parts := strings.Split(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), ".")
	require.Len(t, parts, 3)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	assert.Equal(t, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), parts[2], "signed with the app's secret")
	rawClaims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	require.NoError(t, json.Unmarshal(rawClaims, &claims))
	assert.Equal(t, clientID, claims["aud"])
	assert.Equal(t, "upsell", claims["extension"])
	assert.NotEmpty(t, claims["checkout_id"])
	assert.Equal(t, e.storeID.String(), claims["store_id"])
	// Another extension, or no page token: no.
	status, _ = fetch(map[string]any{"extension": "thanks", "checkout": token, "path": "/x"}, "X-Sooquna-Checkout", "1")
	assert.Equal(t, http.StatusNotFound, status, "off")
	status, _ = fetch(map[string]any{"extension": "upsell", "checkout": "nope", "path": "/x"}, "X-Sooquna-Checkout", "1")
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = fetch(map[string]any{"extension": "upsell", "checkout": token, "path": "//evil.example/x"}, "X-Sooquna-Checkout", "1")
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// The app's pixel runs in the sandbox with its settings, for marketing.
	res, sandbox := s.do(http.MethodGet, "/.sooquna/sandbox", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(sandbox), "app-pixel-zq7")
	assert.Contains(t, string(sandbox), `pixel({a:0,m:1}),{"account":"acc-1"}`)
	_, out = e.do(mfa, http.MethodPut, e.store("/installed-apps/"+storeApp+"/pixels/tracker"), map[string]any{"enabled": true, "settings": map[string]any{"nope": 1}})
	assert.Equal(t, "invalid_settings", out["code"])

	// The merchant turns the thank-you extension on; the buyer pays.
	status, out = e.do(mfa, http.MethodPut, e.store("/installed-apps/"+storeApp+"/checkout-extensions/thanks"), map[string]any{"enabled": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["enabled"])
	v, err := e.svc.Checkout.View(e.storeContext(), token)
	require.NoError(t, err)
	status, out = s.api(http.MethodPatch, token, "", map[string]any{"shipping_handle": v.ShippingOptions[0].Handle, "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": out["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	var orderToken string
	var attrs []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT token, attributes FROM orders WHERE store_id = $1 ORDER BY created_at DESC LIMIT 1`, e.storeID).
		Scan(&orderToken, &attrs))
	assert.JSONEq(t, `{"gift_box":"yes"}`, string(attrs), "the order takes the checkout's attributes")

	status, page = s.page("/checkouts/" + token + "/thank-you")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, `data-ext-target="thank_you"`)
	cfg = appsConfig(t, page)
	assert.Equal(t, false, cfg["editable"])
	assert.Equal(t, "checkout_completed", cfg["events"].([]any)[0].(map[string]any)["name"])
	assert.NotEmpty(t, cfg["data"].(map[string]any)["order"].(map[string]any)["name"])
	status, page = s.page("/checkouts/" + token + "/thank-you")
	require.Equal(t, http.StatusOK, status)
	assert.Nil(t, appsConfig(t, page)["events"], "a reload isn't another purchase")

	// The order status page.
	status, page = s.page("/orders/" + orderToken)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, `data-ext-target="order_status"`)
	cfg = appsConfig(t, page)
	assert.Equal(t, orderToken, cfg["order"])
	assert.Equal(t, "status", cfg["extensions"].([]any)[0].(map[string]any)["handle"])
	assert.Equal(t, float64(8500), cfg["data"].(map[string]any)["order"].(map[string]any)["total"])
	status, out = fetch(map[string]any{"extension": "upsell", "order": orderToken, "path": "/orders"}, "X-Sooquna-Checkout", "1")
	assert.Equal(t, http.StatusOK, status, "%v", out)

	// Pixels off: the sandbox runs nothing of the app.
	status, out = e.do(mfa, http.MethodPut, e.store("/installed-apps/"+storeApp+"/pixels/tracker"), map[string]any{"enabled": false})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, sandbox = s.do(http.MethodGet, "/.sooquna/sandbox", "", nil)
	assert.NotContains(t, string(sandbox), "app-pixel-zq7")
	s2 := e.storefront()
	s2.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ = s2.do(http.MethodGet, "/checkout", "", nil)
	token2 := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	_, page = s2.page("/checkouts/" + token2)
	assert.Nil(t, appsConfig(t, page)["pixels"], "no pixels left: no sandbox on checkout")
}

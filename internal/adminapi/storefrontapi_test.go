package adminapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/storefrontapi"
)

const sfv = "/api/storefront/" + apps.CurrentVersion

// sfClient calls the Storefront API on the API host, as cmd/api mounts it.
type sfClient struct {
	t        *testing.T
	h        http.Handler
	token    string
	customer string
}

func (e *env) storefrontAPI(token string) *sfClient {
	r := chi.NewRouter()
	r.Route(storefrontapi.Prefix, e.svc.StorefrontAPI.Routes)
	return &sfClient{t: e.t, h: r, token: token}
}

func (c *sfClient) do(method, path string, body any, hdr ...string) (int, map[string]any, http.Header) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(c.t.Context(), method, "https://api.sooquna.test"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("X-Sooquna-Storefront-Access-Token", c.token)
	}
	if c.customer != "" {
		req.Header.Set("X-Sooquna-Customer-Access-Token", c.customer)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header()
}

func TestStorefrontAPI(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock() // "Checkout Tee", 50.00, 3 in stock
	draft := tshirt("Hidden Draft")
	draft["status"] = "draft"
	e.createProduct(draft)
	mfa := stepped(e.ownerID)

	status, app := e.do(mfa, http.MethodPost, e.store("/apps"), map[string]any{"name": "Mobile app", "scopes": []string{"read_products"}})
	require.Equal(t, http.StatusCreated, status, "%v", app)
	status, tok := e.do(mfa, http.MethodPost, e.store("/apps/"+app["id"].(string)+"/tokens"), map[string]any{"kind": "storefront"})
	require.Equal(t, http.StatusCreated, status, "%v", tok)
	token := tok["value"].(string)
	require.True(t, strings.HasPrefix(token, apps.PrefixStorefront))

	// Token, version and CORS.
	status, out, _ := e.storefrontAPI("").do(http.MethodGet, sfv+"/products", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "%v", out)
	status, out, _ = e.storefrontAPI("sooquna_sf_bogus").do(http.MethodGet, sfv+"/products", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "%v", out)
	status, out, _ = e.storefrontAPI(token).do(http.MethodGet, "/api/storefront/2020-01/products", nil)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "unsupported_version", out["code"])
	c := e.storefrontAPI(token)
	status, _, hdr := c.do(http.MethodOptions, sfv+"/carts", nil, "Origin", "https://app.example", "Access-Control-Request-Method", "POST")
	assert.Equal(t, http.StatusNoContent, status)
	assert.Equal(t, "*", hdr.Get("Access-Control-Allow-Origin"))
	assert.Contains(t, hdr.Get("Access-Control-Allow-Headers"), "X-Sooquna-Storefront-Access-Token")

	// Shop and catalog: published products only, with live stock.
	status, shop, hdr := c.do(http.MethodGet, sfv+"/shop", nil)
	require.Equal(t, http.StatusOK, status, "%v", shop)
	assert.Equal(t, apps.CurrentVersion, hdr.Get("X-Sooquna-API-Version"))
	assert.Equal(t, "QAR", shop["currency"])
	assert.Contains(t, shop["checkout_url_format"], "/cart/c/{cart_token}")
	status, list, _ := c.do(http.MethodGet, sfv+"/products", nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	require.Len(t, list["data"], 1, "drafts are hidden")
	p := list["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "Checkout Tee", p["title"])
	assert.Equal(t, true, p["available"])
	v := p["variants"].([]any)[0].(map[string]any)
	assert.Equal(t, variant, v["id"])
	assert.Equal(t, map[string]any{"amount": float64(5000), "currency": "QAR"}, v["price"])
	assert.Equal(t, float64(3), v["quantity_available"])
	assert.Equal(t, false, list["page_info"].(map[string]any)["has_next_page"])
	status, one, _ := c.do(http.MethodGet, sfv+"/products/"+p["handle"].(string), nil)
	require.Equal(t, http.StatusOK, status, "%v", one)
	assert.Equal(t, p["id"], one["id"])
	status, _, _ = c.do(http.MethodGet, sfv+"/products/hidden-draft", nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, found, _ := c.do(http.MethodGet, sfv+"/search?q=checkout", nil)
	require.Equal(t, http.StatusOK, status, "%v", found)
	assert.Len(t, found["data"], 1)
	status, found, _ = c.do(http.MethodGet, sfv+"/search?q=draft", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, found["data"])
	// Content in a published language: ?locale= or Accept-Language.
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/translations"), map[string]any{"resource_type": "product", "resource_id": p["id"],
		"locale": "ar", "values": map[string]string{"title": "تيشيرت", "option1.name": "المقاس", "option1.value:S": "صغير"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	for _, h := range [][]string{{"?locale=ar"}, {"", "Accept-Language", "ar-QA,ar;q=0.9,en;q=0.5"}} {
		status, ar, _ := c.do(http.MethodGet, sfv+"/products/"+p["handle"].(string)+h[0], nil, h[1:]...)
		require.Equal(t, http.StatusOK, status, "%v", ar)
		assert.Equal(t, "تيشيرت", ar["title"], h)
		assert.Equal(t, "المقاس", ar["options"].([]any)[0].(map[string]any)["name"])
		assert.Equal(t, "صغير", ar["variants"].([]any)[0].(map[string]any)["options"].([]any)[0])
	}
	status, en, _ := c.do(http.MethodGet, sfv+"/products/"+p["handle"].(string)+"?locale=de", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "Checkout Tee", en["title"], "an unpublished language falls back to the primary")
	status, loc, _ := c.do(http.MethodGet, sfv+"/localization?locale=ar", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "ar", loc["locale"])
	assert.Contains(t, loc["locales"], "ar")

	status, _, _ = c.do(http.MethodGet, sfv+"/collections", nil)
	assert.Equal(t, http.StatusOK, status)
	status, _, _ = c.do(http.MethodGet, sfv+"/pages", nil)
	assert.Equal(t, http.StatusOK, status)

	// Carts: created with lines, priced, capped by stock, handed to checkout.
	status, cart, _ := c.do(http.MethodPost, sfv+"/carts", map[string]any{"lines": []any{map[string]any{"variant_id": variant, "quantity": 2}},
		"note": "Leave at the door"})
	require.Equal(t, http.StatusCreated, status, "%v", cart)
	cartToken := cart["token"].(string)
	assert.Equal(t, float64(2), cart["item_count"])
	assert.Equal(t, map[string]any{"amount": float64(10000), "currency": "QAR"}, cart["subtotal"])
	assert.Equal(t, "Leave at the door", cart["note"])
	assert.True(t, strings.HasSuffix(cart["checkout_url"].(string), "/cart/c/"+cartToken), cart["checkout_url"])
	status, out, _ = c.do(http.MethodPost, sfv+"/carts/"+cartToken+"/lines", map[string]any{"lines": []any{map[string]any{"variant_id": variant, "quantity": 2}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "only 3 in stock: %v", out)
	key := cart["lines"].([]any)[0].(map[string]any)["key"].(string)
	status, cart, _ = c.do(http.MethodPut, sfv+"/carts/"+cartToken+"/lines", map[string]any{"lines": []any{map[string]any{"key": key, "quantity": 1}}})
	require.Equal(t, http.StatusOK, status, "%v", cart)
	assert.Equal(t, float64(1), cart["item_count"])
	status, cart, _ = c.do(http.MethodPut, sfv+"/carts/"+cartToken, map[string]any{"attributes": map[string]string{"gift": "yes"}})
	require.Equal(t, http.StatusOK, status, "%v", cart)
	assert.Equal(t, map[string]any{"gift": "yes"}, cart["attributes"])
	status, _, _ = c.do(http.MethodGet, sfv+"/carts/nope", nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, out, _ = c.do(http.MethodPost, sfv+"/carts/nope/lines", map[string]any{"lines": []any{map[string]any{"variant_id": variant}}})
	assert.Equal(t, http.StatusNotFound, status, "writes never create another cart: %v", out)

	res, _ := e.shopper().do(http.MethodGet, "/cart/c/"+cartToken, "", nil)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/checkout", res.Header.Get("Location"))

	status, cart, _ = c.do(http.MethodDelete, sfv+"/carts/"+cartToken+"/lines/"+key, nil)
	require.Equal(t, http.StatusOK, status, "%v", cart)
	assert.Empty(t, cart["lines"])

	// Customers: classic accounts sign up and in; the token reads their account.
	status, cs := e.do(plain(e.ownerID), http.MethodGet, e.store("/customer-settings"), nil)
	require.Equal(t, http.StatusOK, status)
	status, cs = e.do(plain(e.ownerID), http.MethodPatch, e.store("/customer-settings"), map[string]any{"accounts": "optional", "login_method": "classic", "version": cs["version"]})
	require.Equal(t, http.StatusOK, status, "%v", cs)
	status, reg, _ := c.do(http.MethodPost, sfv+"/customer", map[string]any{"email": "layla@example.com", "password": "correct horse battery", "first_name": "Layla"})
	require.Equal(t, http.StatusCreated, status, "%v", reg)
	assert.NotEmpty(t, reg["access_token"])
	status, out, _ = c.do(http.MethodPost, sfv+"/customer/token", map[string]any{"email": "layla@example.com", "password": "wrong password!"})
	assert.Equal(t, http.StatusUnauthorized, status, "%v", out)
	status, login, _ := c.do(http.MethodPost, sfv+"/customer/token", map[string]any{"email": "layla@example.com", "password": "correct horse battery"})
	require.Equal(t, http.StatusCreated, status, "%v", login)
	c.customer = login["access_token"].(string)
	status, me, _ := c.do(http.MethodGet, sfv+"/customer", nil)
	require.Equal(t, http.StatusOK, status, "%v", me)
	assert.Equal(t, "layla@example.com", me["email"])
	assert.Equal(t, "Layla", me["first_name"])
	status, orders, _ := c.do(http.MethodGet, sfv+"/customer/orders", nil)
	require.Equal(t, http.StatusOK, status, "%v", orders)
	assert.Empty(t, orders["data"])

	// A cart made while signed in belongs to the customer.
	status, cart, _ = c.do(http.MethodPost, sfv+"/carts", map[string]any{"lines": []any{map[string]any{"variant_id": variant}}})
	require.Equal(t, http.StatusCreated, status, "%v", cart)
	var owner *string
	require.NoError(t, e.owner.QueryRow(t.Context(), `SELECT customer_id::text FROM carts WHERE token = $1`, cart["token"]).Scan(&owner))
	assert.Equal(t, me["id"], *owner)

	status, _, _ = c.do(http.MethodDelete, sfv+"/customer/token", nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, out, _ = c.do(http.MethodGet, sfv+"/customer", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "%v", out)
	assert.Equal(t, "invalid_customer_token", out["code"])

	// A revoked token stops working.
	status, _ = e.do(mfa, http.MethodPost, e.store("/apps/"+app["id"].(string)+"/tokens/"+tok["id"].(string)+"/revoke"), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _, _ = e.storefrontAPI(token).do(http.MethodGet, sfv+"/shop", nil)
	assert.Equal(t, http.StatusUnauthorized, status)
}

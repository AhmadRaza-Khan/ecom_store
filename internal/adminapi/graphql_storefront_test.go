package adminapi

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Storefront API's GraphQL (specs-v2/56).

func (c *sfClient) gql(query string, vars map[string]any) gqlResult {
	c.t.Helper()
	status, out, _ := c.do(http.MethodPost, sfv+"/graphql.json", map[string]any{"query": query, "variables": vars})
	require.Equal(c.t, http.StatusOK, status, "%v", out)
	return gqlResult{Data: asMap(out["data"]), Errors: asMaps(out["errors"]), Extensions: asMap(out["extensions"])}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asMaps(v any) []map[string]any {
	l, _ := v.([]any)
	out := []map[string]any{}
	for _, x := range l {
		out = append(out, asMap(x))
	}
	return out
}

func TestStorefrontGraphQL(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock() // "Checkout Tee", 50.00, 3 in stock
	mfa := stepped(e.ownerID)
	status, app := e.do(mfa, http.MethodPost, e.store("/apps"), map[string]any{"name": "Mobile app", "scopes": []string{"read_products"}})
	require.Equal(t, http.StatusCreated, status, "%v", app)
	status, tok := e.do(mfa, http.MethodPost, e.store("/apps/"+app["id"].(string)+"/tokens"), map[string]any{"kind": "storefront"})
	require.Equal(t, http.StatusCreated, status, "%v", tok)
	c := e.storefrontAPI(tok["value"].(string))

	// The catalog: same data as the REST Storefront API.
	out := c.gql(`{ shop { name currencyCode }
		products(first: 5) { edges { cursor node { id handle title availableForSale priceRange { minVariantPrice { amount currencyCode } }
			variants(first: 5) { nodes { id title availableForSale quantityAvailable price { amount } selectedOptions { name value } } }
			featuredImage { url(width: 200) } } } pageInfo { hasNextPage } } }`, nil)
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, "QAR", dig(out.Data, "shop", "currencyCode"))
	p := dig(out.Data, "products", "edges", 0, "node").(map[string]any)
	assert.Equal(t, "Checkout Tee", p["title"])
	assert.Equal(t, "50.00", dig(p, "priceRange", "minVariantPrice", "amount"))
	vid := dig(p, "variants", "nodes", 0, "id").(string)
	assert.Equal(t, "gid://sooquna/ProductVariant/"+variant, vid)
	assert.Equal(t, float64(3), dig(p, "variants", "nodes", 0, "quantityAvailable"))

	out = c.gql(`query($h: String) { product(handle: $h) { title } search(query: "tee", first: 2) { nodes { title } }
		predictiveSearch(query: "check") { products { title } } }`, map[string]any{"h": p["handle"]})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, "Checkout Tee", dig(out.Data, "product", "title"))
	assert.Equal(t, "Checkout Tee", dig(out.Data, "search", "nodes", 0, "title"))
	assert.Equal(t, "Checkout Tee", dig(out.Data, "predictiveSearch", "products", 0, "title"))

	// A cart, to the hosted checkout.
	out = c.gql(`mutation($v: ID!) { cartCreate(input: {lines: [{merchandiseId: $v, quantity: 2}], note: "Gift"}) {
		cart { id checkoutUrl totalQuantity note cost { totalAmount { amount } } lines(first: 5) { nodes { id quantity merchandise { title } } } }
		userErrors { message } } }`, map[string]any{"v": vid})
	require.Empty(t, out.Errors, "%v", out.Errors)
	cart := dig(out.Data, "cartCreate", "cart").(map[string]any)
	assert.Equal(t, float64(2), cart["totalQuantity"])
	assert.Equal(t, "Gift", cart["note"])
	assert.Contains(t, cart["checkoutUrl"], "/cart/c/", "the hosted checkout's hand-off link")
	assert.Equal(t, "100.00", dig(cart, "cost", "totalAmount", "amount"))
	cartID := cart["id"].(string)
	lineID := dig(cart, "lines", "nodes", 0, "id").(string)

	out = c.gql(`mutation($c: ID!, $l: ID!) { cartLinesUpdate(cartId: $c, lines: [{id: $l, quantity: 1}]) { cart { totalQuantity } userErrors { message } } }`,
		map[string]any{"c": cartID, "l": lineID})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, float64(1), dig(out.Data, "cartLinesUpdate", "cart", "totalQuantity"))
	out = c.gql(`mutation($c: ID!) { cartDiscountCodesUpdate(cartId: $c, discountCodes: ["NOPE"]) { cart { discountCodes { code applicable } } userErrors { message } } }`,
		map[string]any{"c": cartID})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, false, dig(out.Data, "cartDiscountCodesUpdate", "cart", "discountCodes", 0, "applicable"))
	out = c.gql(`mutation($v: ID!) { cartCreate(input: {lines: [{merchandiseId: $v, quantity: 99}]}) { cart { id } userErrors { code message } } }`,
		map[string]any{"v": vid})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.NotEmpty(t, dig(out.Data, "cartCreate", "userErrors"), "more than in stock")
	out = c.gql(`query($c: ID!) { cart(id: $c) { totalQuantity } }`, map[string]any{"c": cartID})
	assert.Equal(t, float64(1), dig(out.Data, "cart", "totalQuantity"))

	// Customers: an account, a token, the account through it.
	out = c.gql(`mutation { customerCreate(input: {email: "maha@example.com", password: "correct horse battery", firstName: "Maha"}) {
		customerAccessToken { accessToken } activationEmailSent userErrors { message } } }`, nil)
	require.Empty(t, out.Errors, "%v", out.Errors)
	at, _ := dig(out.Data, "customerCreate", "customerAccessToken", "accessToken").(string)
	if at == "" { // accounts needing activation: sign in once activated
		t.Skip("customer accounts need activation in this store")
	}
	out = c.gql(`query($t: String!) { customer(customerAccessToken: $t) { displayName email orders(first: 5) { nodes { name } } } }`, map[string]any{"t": at})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, "Maha", dig(out.Data, "customer", "displayName"))
	out = c.gql(`{ customer(customerAccessToken: "bogus") { email } }`, nil)
	require.NotEmpty(t, out.Errors)

	// GET with a persisted query: cacheable when it reads no cart or customer.
	q := `{ products(first: 1) { nodes { title } } }`
	sum := sha256.Sum256([]byte(q))
	hash := hex.EncodeToString(sum[:])
	ext := `{"persistedQuery":{"version":1,"sha256Hash":"` + hash + `"}}`
	status, body, _ := c.do(http.MethodGet, sfv+"/graphql.json?"+url.Values{"extensions": {ext}}.Encode(), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "PersistedQueryNotFound", dig(body, "errors", 0, "message"))
	status, _, _ = c.do(http.MethodGet, sfv+"/graphql.json?"+url.Values{"query": {q}, "extensions": {ext}}.Encode(), nil)
	require.Equal(t, http.StatusOK, status)
	status, body, hdr := c.do(http.MethodGet, sfv+"/graphql.json?"+url.Values{"extensions": {ext}}.Encode(), nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	assert.Equal(t, "Checkout Tee", dig(body, "data", "products", "nodes", 0, "title"))
	assert.Equal(t, "public, max-age=60", hdr.Get("Cache-Control"))
	_, _, hdr = c.do(http.MethodGet, sfv+"/graphql.json?"+url.Values{"query": {`query($c: ID!) { cart(id: $c) { id } }`},
		"variables": {`{"c":"` + cartID + `"}`}}.Encode(), nil)
	assert.True(t, strings.Contains(hdr.Get("Cache-Control"), "no-store"), "carts aren't cached")
	status, body, _ = c.do(http.MethodGet, sfv+"/graphql.json?"+url.Values{"query": {`mutation { cartCreate { cart { id } } }`}}.Encode(), nil)
	assert.NotEqual(t, http.StatusOK, status, "no mutations over GET: %v", body)
}

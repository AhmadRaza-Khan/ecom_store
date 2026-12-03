package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/functions/fntest"
)

// fnFiles is one function in a bundle.
func fnFiles(files map[string]string, handle, spec, query string, wasm []byte) {
	at := "extensions/functions/" + handle + "/"
	files[at+"function.json"] = spec
	files[at+"input.graphql"] = query
	files[at+"function.wasm"] = string(wasm)
}

// App functions at checkout (specs-v2/43 §4): checked on upload, switched
// on per store, and run at their targets — a cart transform, a discount,
// delivery and payment customization, validation, fulfillment constraints —
// with an infinite loop cut off while checkout carries on.
func TestAppFunctions(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	ctx := context.Background()
	mfa := stepped(e.ownerID)
	owner := plain(e.ownerID)

	// Two locations with stock, Standard shipping, cash on delivery.
	doha, wakra := e.location("Doha"), e.location("Wakra")
	e.provisionShipping()
	g := e.generalProfile()
	group := g["groups"].([]any)[0].(map[string]any)
	zone := group["zones"].([]any)[0].(map[string]any)
	status, out := e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), map[string]any{
		"name": "General", "version": g["version"], "groups": []any{map[string]any{"id": group["id"], "location_ids": []string{doha, wakra},
			"zones": []any{map[string]any{"id": zone["id"], "name": "Domestic", "countries": []any{map[string]any{"code": "QA"}},
				"rates": []any{map[string]any{"name": "Standard", "price": "15"}}}}}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	shirt := tshirt("Function Tee")
	shirt["variants"] = []map[string]any{{"options": []string{"S", "Red"}, "price": "50", "sku": "FT-S",
		"inventory_quantities": []map[string]any{{"location_id": doha, "available": 5}, {"location_id": wakra, "available": 5}}}}
	variant := e.variantOf(e.createProduct(shirt), 0)
	var version int
	_ = e.owner.QueryRow(ctx, `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&version)
	status, out = e.do(mfa, http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "version": version})
	require.Equal(t, http.StatusOK, status, "%v", out)

	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 2})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	patch := map[string]any{"email": "noor@example.com", "phone": "+97455123456",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
			"address1": "Building 12, Street 950, Zone 66"}}
	// viewOf saves what the buyer typed and reads the checkout as the page shows it.
	viewOf := func() map[string]any {
		t.Helper()
		status, out := s.api(http.MethodPatch, token, "", patch)
		require.Equal(t, http.StatusOK, status, "%v", out)
		v, err := e.svc.Checkout.View(e.storeContext(), token)
		require.NoError(t, err)
		raw, _ := json.Marshal(v)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		return m
	}
	view := viewOf()
	rate := view["shipping_options"].([]any)[0].(map[string]any)["handle"].(string)
	assert.Equal(t, float64(10000), view["pricing"].(map[string]any)["subtotal"])

	// A partner app whose version ships functions.
	dev := e.user("fn@agency.example", true)
	var org string
	require.NoError(t, e.owner.QueryRow(ctx, `INSERT INTO organizations (id, type, name, referral_code, partner_status)
		VALUES (gen_random_uuid(), 'partner', 'Fn Agency', 'FNAGENCY', 'approved') RETURNING id::text`).Scan(&org))
	_, err := e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, dev)
	require.NoError(t, err)
	status, papp := e.do(plain(dev), http.MethodPost, "/admin/v1/partners/"+org+"/apps", map[string]any{"name": "Checkout Rules", "handle": "checkout-rules",
		"developer_email": "fn@agency.example", "redirect_urls": []string{"https://agency.example/callback"}, "scopes": []string{"read_products"}})
	require.Equal(t, http.StatusCreated, status, "%v", papp)
	appID, clientID := papp["id"].(string), papp["client_id"].(string)
	versions := "/admin/v1/partners/" + org + "/apps/" + appID + "/versions"
	manifest := func(v string) string {
		return fmt.Sprintf(`name = "Checkout Rules"
handle = "checkout-rules"
version = %q
app_url = "https://agency.example/app"
redirect_urls = ["https://agency.example/callback"]
scopes = ["read_products"]
api_version = "2026-10"
`, v)
	}
	cart := `{ cart { item_count lines { id quantity } } }`

	// Checks: an unknown target, a field the target can't read, a module
	// that loops on the sample cart — all refused.
	bad := map[string]string{}
	fnFiles(bad, "a", `{"target":"cart.bogus"}`, cart, fntest.Const(`{}`))
	fnFiles(bad, "b", `{"target":"cart.discounts"}`, `{ payment_methods { handle } }`, fntest.Const(`{"discounts":[]}`))
	fnFiles(bad, "c", `{"target":"payment.customization"}`, cart, fntest.Loop())
	status, out = e.rawAs(dev, http.MethodPost, versions, "application/zip", appBundle(t, manifest("0.9.0"), bad))
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	msg := fmt.Sprint(out["errors"])
	assert.Contains(t, msg, "checks.functions")
	assert.Contains(t, msg, `target "cart.bogus"`)

	files := map[string]string{}
	fnFiles(files, "price", `{"name":"Member price","target":"cart.transform","default_on":true}`, cart,
		fntest.Const(`{"operations":[{"update":{"line":"`+variant+`","price":{"fixed_unit_price":4000}}}]}`))
	fnFiles(files, "vip", `{"name":"VIP","target":"cart.discounts","default_on":true,
		"settings":[{"type":"number","id":"percent","label":"Percent","default":10}]}`,
		`{ cart { cost { subtotal } } settings }`,
		fntest.Const(`{"discounts":[{"title":"VIP 10%","value":{"percentage":10},"targets":[{"order":{}}]}]}`))
	fnFiles(files, "express", `{"target":"delivery.customization","default_on":true}`, `{ delivery_options { handle } }`,
		fntest.Const(`{"operations":[{"rename":{"handle":"`+rate+`","title":"Express Doha"}}]}`))
	fnFiles(files, "cod", `{"target":"payment.customization","default_on":true}`, `{ payment_methods { handle } }`,
		fntest.Const(`{"operations":[{"rename":{"handle":"cod","title":"Pay at the door"}}]}`))
	fnFiles(files, "slow", `{"target":"payment.customization","default_on":true}`, `{ payment_methods { handle } }`,
		fntest.Const(`{"operations":[]}`))
	fnFiles(files, "limit", `{"name":"One per order","target":"cart.validation"}`, cart,
		fntest.Const(`{"errors":[{"message":"Only one Function Tee per order","target":"`+variant+`"}]}`))
	fnFiles(files, "wakra", `{"target":"fulfillment.constraints","default_on":true}`, `{ fulfillment { lines { id } } locations { id name } }`,
		fntest.Const(`{"constraints":[{"lines":["0"],"locations":["`+wakra+`"]}]}`))
	status, v1 := e.rawAs(dev, http.MethodPost, versions+"?release=true", "application/zip", appBundle(t, manifest("1.0.0"), files))
	require.Equal(t, http.StatusCreated, status, "%v", v1)
	var check map[string]any
	for _, c := range v1["checks"].([]any) {
		if c.(map[string]any)["key"] == "functions" {
			check = c.(map[string]any)
		}
	}
	require.NotNil(t, check)
	// The check also times each function on a sample cart and warns over
	// 5ms: under -race and coverage that can happen, so only a timing
	// warning is accepted.
	if check["status"] == "warn" {
		for _, w := range strings.Split(strings.TrimSuffix(check["detail"].(string), "."), "; ") {
			assert.Regexp(t, `: took .+ on a sample cart \(aim for under `, w, "%v", check)
		}
	} else {
		assert.Equal(t, "pass", check["status"], "%v", check)
	}
	v1ID := v1["id"].(string)
	// "slow" turns into an infinite loop after its checks (as if it only
	// looped on some carts).
	_, err = e.owner.Exec(ctx, `UPDATE app_version_files SET content = $2 WHERE version_id = $1 AND path = 'extensions/functions/slow/function.wasm'`,
		v1ID, fntest.Loop())
	require.NoError(t, err)

	status, out = e.do(mfa, http.MethodPost, e.store("/apps/install"), map[string]any{"client_id": clientID, "redirect_uri": "https://agency.example/callback"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, list := e.do(owner, http.MethodGet, e.store("/installed-apps"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	ia := list["data"].([]any)[0].(map[string]any)
	storeApp := ia["id"].(string)
	require.Len(t, ia["functions"], 7)
	byHandle := map[string]map[string]any{}
	for _, f := range ia["functions"].([]any) {
		byHandle[f.(map[string]any)["handle"].(string)] = f.(map[string]any)
	}
	assert.Equal(t, false, byHandle["limit"]["enabled"])
	assert.Equal(t, true, byHandle["vip"]["enabled"])

	// The checkout: transformed price, the app's discount, renamed rate and
	// method; the looping function is cut off and checkout carries on.
	view = viewOf()
	pricing := view["pricing"].(map[string]any)
	line := pricing["lines"].([]any)[0].(map[string]any)
	assert.Equal(t, float64(4000), line["unit_price"])
	assert.Equal(t, float64(8000), pricing["original_subtotal"])
	assert.Equal(t, "VIP 10%", pricing["discounts"].([]any)[0].(map[string]any)["title"])
	assert.Equal(t, float64(800), pricing["order_discount"])
	assert.Equal(t, "Express Doha", view["shipping_options"].([]any)[0].(map[string]any)["title"])
	var methods []string
	for _, m := range view["payment_methods"].([]any) {
		methods = append(methods, m.(map[string]any)["title"].(string))
	}
	assert.Contains(t, methods, "Pay at the door")
	assert.Empty(t, view["validation"])

	// Validation, once the merchant switches it on, stops payment.
	status, out = e.do(mfa, http.MethodPut, e.store("/installed-apps/"+storeApp+"/functions/limit"), map[string]any{"enabled": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	view = viewOf()
	require.Len(t, view["validation"], 1)
	assert.Equal(t, "Only one Function Tee per order", view["validation"].([]any)[0].(map[string]any)["message"])
	assert.Contains(t, view["blockers"], "validation")
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, page := s.page("/checkouts/" + token)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, "Only one Function Tee per order")
	_, out = e.do(mfa, http.MethodPut, e.store("/installed-apps/"+storeApp+"/functions/vip"), map[string]any{"enabled": true,
		"settings": map[string]any{"nope": 1}})
	assert.Equal(t, "invalid_settings", out["code"])
	status, out = e.do(mfa, http.MethodPut, e.store("/installed-apps/"+storeApp+"/functions/limit"), map[string]any{"enabled": false})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Paid: the function's discount is on the order (no stored discount to
	// count), and the stock is held at the location the constraint chose.
	view = viewOf()
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	var orderTotal int64
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT total FROM orders WHERE store_id = $1 ORDER BY created_at DESC LIMIT 1`, e.storeID).Scan(&orderTotal))
	assert.Equal(t, int64(8000-800+1500), orderTotal)
	var committedAt string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT location_id::text FROM inventory_levels WHERE store_id = $1 AND committed > 0`, e.storeID).Scan(&committedAt))
	assert.Equal(t, wakra, committedAt, "the fulfillment constraint routed the line to Wakra")

	// The developer sees the timed-out run (no buyer data kept).
	status, runs := e.do(plain(dev), http.MethodGet, "/admin/v1/partners/"+org+"/apps/"+appID+"/function-runs", nil)
	require.Equal(t, http.StatusOK, status, "%v", runs)
	var timeouts int
	for _, r := range runs["data"].([]any) {
		r := r.(map[string]any)
		if r["handle"] == "slow" && r["outcome"] == "timeout" {
			timeouts++
			assert.Equal(t, "1.0.0", r["version"])
		}
	}
	assert.Equal(t, 1, timeouts, "logged once a minute per function: %v", runs)
	assert.False(t, strings.Contains(fmt.Sprint(runs), "noor@example.com"))
}

package adminapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sfHeader = "X-Sooquna-Storefront"

// signIn signs the shopper in by email code (passwordless, the default).
func (s *shopper) signIn(e *env, email string) {
	s.t.Helper()
	status, out := s.json(http.MethodPost, "/account/api/code", map[string]any{"email": email}, sfHeader, "1")
	require.Equal(s.t, http.StatusAccepted, status, "%v", out)
	var code string
	require.NoError(s.t, e.owner.QueryRow(context.Background(), `SELECT args->'vars'->>'code' FROM river_job
		WHERE kind = 'notify.send' AND args->>'type' = 'customer_login_code' ORDER BY id DESC LIMIT 1`).Scan(&code))
	status, out = s.json(http.MethodPost, "/account/api/code/verify", map[string]any{"email": email, "code": code}, sfHeader, "1")
	require.Equal(s.t, http.StatusOK, status, "%v", out)
}

func TestCustomerAccountPages(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	o := e.codOrder(variant, 2) // noor@example.com
	id := o["id"].(string)
	var token string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT token FROM orders WHERE id = $1`, id).Scan(&token))
	assert.Contains(t, o["status_url"], "/orders/"+token, "emails link to the order status page")

	s := e.storefront()
	// Guests are sent to sign in, then back.
	res, _ := s.do(http.MethodGet, "/account/orders", "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	loc := res.Header.Get("Location")
	assert.True(t, strings.HasPrefix(loc, "/account/login?return_to="), loc)
	status, login := s.page("/account/login")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, login, `data-method="passwordless"`)
	assert.Contains(t, res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'")
	status, _ = s.page("/account/login?return_to=" + url.QueryEscape("https://evil.example/x"))
	assert.Equal(t, http.StatusOK, status)

	// The order status page works for anyone with the link.
	status, page := s.page("/orders/" + token)
	require.Equal(t, http.StatusOK, status, page)
	assert.Contains(t, page, o["name"].(string))
	assert.Contains(t, page, "QAR 115.00")
	assert.Contains(t, page, "Confirmed")
	assert.Contains(t, page, "Noor Hassan", "shipping address")
	assert.Contains(t, page, "data-reorder", "buy again (on by default)")
	assert.NotContains(t, page, "← Orders", "not signed in: no account breadcrumb")
	status, _ = s.page("/orders/not-a-token")
	assert.Equal(t, http.StatusNotFound, status)

	// Signed in: history and the order under the account.
	s.signIn(e, "noor@example.com")
	status, list := s.page("/account")
	require.Equal(t, http.StatusOK, status, list)
	assert.Contains(t, list, o["name"].(string))
	assert.Contains(t, list, "/account/orders/"+id)
	status, mine := s.page("/account/orders/" + id)
	require.Equal(t, http.StatusOK, status, mine)
	assert.Contains(t, mine, "← Orders")
	status, out := s.json(http.MethodGet, "/account/api/orders", nil, sfHeader, "1")
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 1)

	// Someone else's order looks like no order.
	other := e.storefront()
	other.signIn(e, "someone@example.com")
	status, _ = other.page("/account/orders/" + id)
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = s.page("/account/profile")
	assert.Equal(t, http.StatusOK, status)
	status, addr := s.page("/account/addresses")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, addr, `<option value="QA">`)

	// Arabic under /ar.
	status, ar := s.page("/ar/account")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, ar, `dir="rtl"`)
	assert.Contains(t, ar, "الطلبات")

	// Order lookup by number + email (order tracking is on by default).
	number := strings.TrimPrefix(o["name"].(string), "#")
	form := url.Values{"order": {number}, "contact": {"NOOR@example.com"}}
	res, _ = other.do(http.MethodPost, "/orders/lookup", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/orders/"+token, res.Header.Get("Location"))
	form.Set("contact", "+974 5512 3456")
	res, _ = other.do(http.MethodPost, "/orders/lookup", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	assert.Equal(t, http.StatusSeeOther, res.StatusCode, "by phone too")
	form.Set("contact", "wrong@example.com")
	res, _ = other.do(http.MethodPost, "/orders/lookup", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	e.setFeature("order_tracking", ptrBool(false), nil)
	status, _ = other.page("/orders/lookup")
	assert.Equal(t, http.StatusNotFound, status, "feature off")

	// Signing out.
	res, _ = s.do(http.MethodGet, "/account/logout", "", nil)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	res, _ = s.do(http.MethodGet, "/account", "", nil)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
}

package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPhoneLogin: a sign-in code on WhatsApp (an AUTHENTICATION template
// with a copy-code button) signs in by phone and creates the account.
func TestPhoneLogin(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	s := e.storefront()

	// Not offered until the store's WhatsApp is connected.
	status, set := s.json(http.MethodGet, "/account/api/settings", nil, sfHeader, "1")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, set["phone_login"])
	status, out := s.json(http.MethodPost, "/account/api/phone-code", map[string]any{"phone": "5555 1234"}, sfHeader, "1")
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	f := e.connectWhatsApp()
	var auth map[string]any
	for _, tp := range f.templates {
		if tp["name"] == "sooquna_customer_login_code_v1" && tp["language"] == "en" {
			auth = tp
		}
	}
	require.NotNil(t, auth, "the code template is submitted")
	assert.Equal(t, "AUTHENTICATION", auth["category"])
	raw, _ := json.Marshal(auth["components"])
	assert.Contains(t, string(raw), `"otp_type":"COPY_CODE"`)
	status, set = s.json(http.MethodGet, "/account/api/settings", nil, sfHeader, "1")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, set["phone_login"])
	_, page := s.page("/account/login")
	assert.Contains(t, page, "data-use-phone")

	// A national number reads in the store's country.
	status, out = s.json(http.MethodPost, "/account/api/phone-code", map[string]any{"phone": "5555 1234", "locale": "ar"}, sfHeader, "1")
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	require.Equal(t, 1, e.runWhatsAppJobs())
	msg := f.sent[len(f.sent)-1]
	assert.Equal(t, "97455551234", msg["to"])
	tpl := msg["template"].(map[string]any)
	assert.Equal(t, "sooquna_customer_login_code_v1", tpl["name"])
	assert.Equal(t, "ar", tpl["language"].(map[string]any)["code"])
	comps := tpl["components"].([]any)
	code := comps[0].(map[string]any)["parameters"].([]any)[0].(map[string]any)["text"].(string)
	assert.Len(t, code, 6)
	assert.Equal(t, code, comps[1].(map[string]any)["parameters"].([]any)[0].(map[string]any)["text"], "the copy-code button carries the code")

	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	status, _ = s.json(http.MethodPost, "/account/api/phone-code/verify", map[string]any{"phone": "+974 5555 1234", "code": wrong}, sfHeader, "1")
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	status, out = s.json(http.MethodPost, "/account/api/phone-code/verify", map[string]any{"phone": "+974 5555 1234", "code": code}, sfHeader, "1")
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, me := s.json(http.MethodGet, "/account/api/me", nil, sfHeader, "1")
	require.Equal(t, http.StatusOK, status, "%v", me)
	assert.Equal(t, "+97455551234", me["customer"].(map[string]any)["phone"])
	// The code works once.
	status, _ = e.storefront().json(http.MethodPost, "/account/api/phone-code/verify", map[string]any{"phone": "+97455551234", "code": code}, sfHeader, "1")
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM customers WHERE phone = '+97455551234'`).Scan(&n))
	assert.Equal(t, 1, n)
}

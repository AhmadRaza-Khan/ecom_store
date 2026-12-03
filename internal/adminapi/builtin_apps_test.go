package adminapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/payments"
)

// Payment providers are apps (specs-v2/43, pass 1): installed from the App
// Store with a recent second factor, set up in Settings › Payments, and
// uninstalled without losing their credentials.
func TestPaymentProviderApps(t *testing.T) {
	e := newEnv(t)
	f, srv := newFakeSkipCash(t)
	g := payments.NewSkipCash()
	g.SandboxURL, g.LiveURL = srv.URL, srv.URL
	e.svc.Payments.SetSkipCash(g)
	mfa := stepped(e.ownerID)

	provider := func(name string) map[string]any {
		t.Helper()
		status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/payments/providers"), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		for _, p := range out["data"].([]any) {
			if p.(map[string]any)["provider"] == name {
				return p.(map[string]any)
			}
		}
		t.Fatalf("no provider %s in %v", name, out)
		return nil
	}

	// The App Store lists card providers as payment apps; built-in methods
	// are installed already.
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/app-store/apps"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	var found bool
	for _, a := range out["data"].([]any) {
		if a.(map[string]any)["key"] == "skipcash" {
			found = true
			assert.Equal(t, "payment", a.(map[string]any)["kind"])
			assert.Equal(t, false, a.(map[string]any)["installed"])
		}
	}
	require.True(t, found)
	assert.Equal(t, false, provider("skipcash")["installed"])
	assert.Equal(t, true, provider("cod")["installed"], "built in")

	// Installing needs a recent second factor, and the right kind.
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/app-store/payments/skipcash/install"), nil)
	assert.NotEqual(t, http.StatusOK, status, "%v", out)
	status, out = e.do(mfa, http.MethodPost, e.store("/app-store/couriers/skipcash/install"), nil)
	assert.Equal(t, http.StatusNotFound, status, "%v", out)
	status, out = e.do(mfa, http.MethodPost, e.store("/app-store/payments/skipcash/install"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["installed"])
	status, out = e.do(mfa, http.MethodPost, e.store("/app-store/payments/skipcash/install"), nil)
	assert.Equal(t, http.StatusConflict, status, "already installed: %v", out)
	sc := provider("skipcash")
	assert.Equal(t, true, sc["installed"])
	assert.Equal(t, false, sc["configured"])

	// Set up, then uninstalled: off for checkout, credentials kept.
	status, out = e.do(mfa, http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{
		"enabled": true, "test_mode": true, "client_id": f.clientID, "key_id": "key-1", "key_secret": f.secret, "webhook_key": "hook-key"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, provider("skipcash")["enabled"])

	status, out = e.do(mfa, http.MethodPost, e.store("/app-store/payments/skipcash/uninstall"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	sc = provider("skipcash")
	assert.Equal(t, false, sc["installed"])
	assert.Equal(t, false, sc["enabled"])
	assert.Equal(t, true, sc["configured"], "credentials stay for refunds")
	status, out = e.do(mfa, http.MethodPost, e.store("/app-store/payments/skipcash/uninstall"), nil)
	assert.Equal(t, http.StatusConflict, status, "not installed: %v", out)

	var audits int
	require.NoError(t, e.owner.QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE store_id = $1 AND action = 'app.uninstalled' AND resource_id = 'skipcash'`,
		e.storeID).Scan(&audits))
	assert.Equal(t, 1, audits)

	// Installing again needs no new setup.
	status, out = e.do(mfa, http.MethodPost, e.store("/app-store/payments/skipcash/install"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	sc = provider("skipcash")
	assert.Equal(t, true, sc["installed"])
	assert.Equal(t, true, sc["configured"])

	// Setting a provider up through the API installs its app too.
	status, out = e.do(mfa, http.MethodPut, e.store("/payments/providers/tap"), map[string]any{"enabled": false, "test_mode": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["installed"])
	assert.Equal(t, true, provider("tap")["installed"])
}

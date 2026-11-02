package opsapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The console saves SkipCash credentials the way the app sends them: the
// mode, one set, a reason, and the security-key confirmation.
func TestSaveBillingGateway(t *testing.T) {
	e := newEnv(t)
	op := e.operator("ahmad@sooquna.com", "superadmin")
	status, out := op.call(http.MethodGet, "/v1/billing/gateway", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "sandbox", out["mode"])

	body := map[string]any{"mode": "sandbox", "reason": "Initial SkipCash sandbox setup",
		"sandbox": map[string]any{"client_id": "client-sandbox-1111", "key_id": "key-sandbox-2222", "key_secret": "secret-value", "webhook_key": "hook-value"}}
	status, out = op.call(http.MethodPut, "/v1/billing/gateway", body,
		map[string]string{"X-Ops-Reauth": op.reauth(ReauthAction("billing.gateway_save", ""))})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "sandbox", out["active"])
	assert.Equal(t, true, out["sandbox"].(map[string]any)["complete"])
}

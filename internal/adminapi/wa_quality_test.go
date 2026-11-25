package adminapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/notify"
)

// TestWhatsAppHealth: the number's quality and messaging limit come with
// the connection, drops from Meta's webhooks or the daily check alert
// staff, and template reviews by webhook update the list at once.
func TestWhatsAppHealth(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	ctx := context.Background()
	f := e.connectWhatsApp()
	status, wa := e.do(owner, http.MethodGet, e.store("/whatsapp"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "GREEN", wa["quality_rating"])
	assert.Equal(t, "TIER_1K", wa["messaging_limit"])
	alerts := func(typ string) int {
		var n int
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM admin_notifications WHERE type = $1`, typ).Scan(&n))
		return n
	}

	// Meta flags the number: staff are told.
	hook := `{"object":"whatsapp_business_account","entry":[{"changes":[{"field":"phone_number_quality_update",
		"value":{"display_phone_number":"97450000000","event":"FLAGGED","current_limit":"TIER_1K"}}]}]}`
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook))
	status, wa = e.do(owner, http.MethodGet, e.store("/whatsapp"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "YELLOW", wa["quality_rating"])
	assert.Equal(t, 1, alerts("whatsapp_quality"))

	// The daily check: back to green (no alert), then the limit lowered.
	f.mu.Lock()
	f.limit = "TIER_250"
	f.mu.Unlock()
	w := &notify.HealthWorker{Notify: e.svc.Notify, Pool: e.plat}
	_, err := e.owner.Exec(ctx, `UPDATE whatsapp_settings SET quality_checked_at = now() - interval '1 day'`)
	require.NoError(t, err)
	require.NoError(t, w.Work(ctx, &river.Job[notify.HealthArgs]{}))
	status, wa = e.do(owner, http.MethodGet, e.store("/whatsapp"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "GREEN", wa["quality_rating"])
	assert.Equal(t, "TIER_250", wa["messaging_limit"])
	assert.Equal(t, 1, alerts("whatsapp_quality"))
	assert.Equal(t, 1, alerts("whatsapp_limit"))
	require.NoError(t, w.Work(ctx, &river.Job[notify.HealthArgs]{}))
	assert.Equal(t, 1, alerts("whatsapp_limit"), "checked recently: not again")

	// A restricted account.
	hook = `{"object":"whatsapp_business_account","entry":[{"changes":[{"field":"account_update","value":{"event":"ACCOUNT_RESTRICTION"}}]}]}`
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook))
	assert.Equal(t, 1, alerts("whatsapp_account"))

	// A template rejected by webhook.
	hook = `{"object":"whatsapp_business_account","entry":[{"changes":[{"field":"message_template_status_update",
		"value":{"event":"REJECTED","message_template_name":"sooquna_delivered_v1","message_template_language":"ar","reason":"INVALID_FORMAT"}}]}]}`
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook))
	status, wa = e.do(owner, http.MethodGet, e.store("/whatsapp"), nil)
	require.Equal(t, http.StatusOK, status)
	var delivered map[string]any
	for _, tp := range wa["templates"].([]any) {
		if m := tp.(map[string]any); m["type"] == "delivered" {
			delivered = m
		}
	}
	require.NotNil(t, delivered)
	assert.Equal(t, "REJECTED", delivered["status"].(map[string]any)["ar"])
	assert.Equal(t, "APPROVED", delivered["status"].(map[string]any)["en"])
	assert.Equal(t, "invalid format", delivered["reason"])
}

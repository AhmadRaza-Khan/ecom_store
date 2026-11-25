package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/wacommerce"
)

// TestWhatsAppBroadcasts: consent from checkout, a broadcast written,
// approved by Meta, sent to the customers who agreed, its delivery
// tracked, and STOP unsubscribing.
func TestWhatsAppBroadcasts(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	e.storeSettings()
	variant := e.storeWithStock()
	f := e.connectWhatsApp()
	ctx := context.Background()

	body := map[string]any{"name": "Eid sale", "locale": "en", "body": "Eid Mubarak {name}! Everything is 20% off until Friday.",
		"button_text": "Shop the sale", "button_path": "/collections/eid"}
	status, out := e.do(owner, http.MethodPost, e.store("/whatsapp/broadcasts"), body)
	assert.Equal(t, http.StatusConflict, status, "the feature is off: %v", out)
	e.setFeature("whatsapp_broadcasts", ptrBool(true), nil)

	// Checkout: the phone marketing box now offers WhatsApp, and ticking it
	// records SMS and WhatsApp consent.
	var err error
	var cver int
	_ = e.owner.QueryRow(ctx, `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&cver)
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "version": cver})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, cs := e.do(owner, http.MethodGet, e.store("/checkout/settings"), nil)
	require.Equal(t, http.StatusOK, status)
	cs["sms_marketing"] = "unchecked"
	status, cs = e.do(owner, http.MethodPatch, e.store("/checkout/settings"), cs)
	require.Equal(t, http.StatusOK, status, "%v", cs)
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	res, page := s.do(http.MethodGet, "/checkouts/"+token, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(page), "by text message or WhatsApp")
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "huda@example.com", "phone": "+97455220011", "marketing_sms": true,
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Huda", "last_name": "Ali", "city": "Doha", "address1": "Zone 66"}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v %s", out, lastErrors(e.logs.String()))
	var huda uuid.UUID
	var smsState, waState string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id, sms_marketing_state, whatsapp_marketing_state FROM customers WHERE phone = '+97455220011'`).
		Scan(&huda, &smsState, &waState))
	assert.Equal(t, "subscribed", smsState)
	assert.Equal(t, "subscribed", waState)
	// Another customer who didn't agree.
	status, out = e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Omar", "phone": "+97455220022"})
	require.Equal(t, http.StatusCreated, status, "%v", out)

	// Writing it.
	bad := map[string]any{"name": "x", "locale": "en", "body": "{name}, hello"}
	status, out = e.do(owner, http.MethodPost, e.store("/whatsapp/broadcasts"), bad)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a variable can't start the message: %v", out)
	status, b := e.do(owner, http.MethodPost, e.store("/whatsapp/broadcasts"), body)
	require.Equal(t, http.StatusCreated, status, "%v", b)
	id := b["id"].(string)
	assert.Equal(t, "draft", b["status"])
	status, aud := e.do(owner, http.MethodGet, e.store("/whatsapp/broadcasts/audience"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.InDelta(t, 1, aud["count"], 0, "only the customer who agreed")
	status, _ = e.do(owner, http.MethodPost, e.store("/whatsapp/broadcasts/"+id+"/schedule"), map[string]any{"version": b["version"]})
	assert.Equal(t, http.StatusConflict, status, "not approved yet")

	// Approval.
	status, b = e.do(owner, http.MethodPost, e.store("/whatsapp/broadcasts/"+id+"/submit"), nil)
	require.Equal(t, http.StatusOK, status, "%v", b)
	assert.Equal(t, "pending", b["status"])
	tpl := f.templates[len(f.templates)-1]
	assert.Equal(t, "MARKETING", tpl["category"])
	raw, _ := json.Marshal(tpl["components"])
	assert.Contains(t, string(raw), "Eid Mubarak {{1}}!")
	assert.Contains(t, string(raw), "Reply STOP to unsubscribe.")
	assert.Contains(t, string(raw), "collections/eid?utm_campaign=eid-sale\\u0026utm_medium=broadcast\\u0026utm_source=whatsapp")
	_, err = e.owner.Exec(ctx, `UPDATE whatsapp_broadcasts SET checked_at = now() - interval '1 minute'`) // checks are spaced out
	require.NoError(t, err)
	status, b = e.do(owner, http.MethodGet, e.store("/whatsapp/broadcasts/"+id), nil)
	require.Equal(t, http.StatusOK, status, "%v", b)
	assert.Equal(t, "approved", b["status"], "Meta approved it")

	// Send now.
	status, b = e.do(owner, http.MethodPost, e.store("/whatsapp/broadcasts/"+id+"/schedule"), map[string]any{"version": b["version"]})
	require.Equal(t, http.StatusOK, status, "%v", b)
	bid := uuid.MustParse(id)
	sw := &wacommerce.BroadcastStartWorker{WACommerce: e.svc.WACommerce}
	require.NoError(t, sw.Work(ctx, &river.Job[wacommerce.BroadcastStartArgs]{Args: wacommerce.BroadcastStartArgs{Store: jobs.Store{ID: e.storeID}, BroadcastID: bid}}))
	before := len(f.sent)
	send := &wacommerce.BroadcastSendWorker{WACommerce: e.svc.WACommerce}
	require.NoError(t, send.Work(ctx, &river.Job[wacommerce.BroadcastSendArgs]{Args: wacommerce.BroadcastSendArgs{Store: jobs.Store{ID: e.storeID}, BroadcastID: bid}}))
	require.Len(t, f.sent, before+1, "one recipient")
	msg := f.sent[before]
	assert.Equal(t, "97455220011", msg["to"])
	raw, _ = json.Marshal(msg["template"])
	assert.Contains(t, string(raw), `"text":"Huda"`)
	assert.True(t, strings.HasPrefix(msg["template"].(map[string]any)["name"].(string), "sooquna_bc_"))

	var wamid string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT provider_id FROM whatsapp_broadcast_messages`).Scan(&wamid))
	hook := `{"object":"whatsapp_business_account","entry":[{"changes":[{"value":{"statuses":[{"id":"` + wamid + `","status":"read"}]}}]}]}`
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook))
	status, b = e.do(owner, http.MethodGet, e.store("/whatsapp/broadcasts/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "sent", b["status"])
	st := b["stats"].(map[string]any)
	assert.InDelta(t, 1, st["read"], 0)
	assert.InDelta(t, 1, st["delivered"], 0)
	status, _ = e.do(owner, http.MethodPut, e.store("/whatsapp/broadcasts/"+id), map[string]any{"name": "Again", "locale": "en", "body": "Hi there friend", "version": b["version"]})
	assert.Equal(t, http.StatusConflict, status, "sent: duplicate to send again")

	// STOP unsubscribes, with a confirmation.
	before = len(f.sent)
	require.Equal(t, http.StatusOK, e.whatsAppHook(inboundHook("wamid.stop1", "97455220011", "Huda", "stop", time.Now())))
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT whatsapp_marketing_state FROM customers WHERE id = $1`, huda).Scan(&waState))
	assert.Equal(t, "unsubscribed", waState)
	require.Len(t, f.sent, before+1)
	assert.Contains(t, f.sent[before]["text"].(map[string]any)["body"], "unsubscribed")
	status, aud = e.do(owner, http.MethodGet, e.store("/whatsapp/broadcasts/audience"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.InDelta(t, 0, aud["subscribed"], 0)
}

func lastErrors(logs string) string {
	var out []string
	for _, l := range strings.Split(logs, "\n") {
		if strings.Contains(l, `"error"`) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

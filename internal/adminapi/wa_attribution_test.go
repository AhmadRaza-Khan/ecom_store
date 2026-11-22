package adminapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWhatsAppAttribution: an order placed by someone who wrote on
// WhatsApp in the 7 days before is credited to the conversation, and
// counts under the WhatsApp channel in reports.
func TestWhatsAppAttribution(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Chat Abaya", "200", 10)
	e.connectWhatsApp()
	e.setFeature("whatsapp_inbox", ptrBool(true), nil)
	require.Equal(t, http.StatusOK, e.whatsAppHook(inboundHook("wamid.a1", "97455661234", "Reem", "Is the black one in size M?", time.Now())))
	var conv string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT id::text FROM conversations`).Scan(&conv))

	order := func(phone string) map[string]any {
		t.Helper()
		status, d := e.do(owner, http.MethodPost, e.store("/draft-orders"), map[string]any{"phone": phone,
			"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 1}}})
		require.Equal(t, http.StatusCreated, status, "%v", d)
		status, o := e.do(owner, http.MethodPost, e.store("/draft-orders/"+d["id"].(string)+"/complete"), map[string]any{"payment_pending": true})
		require.Equal(t, http.StatusOK, status, "%v", o)
		return e.order(o["id"].(string))
	}
	// The same number written nationally still matches.
	chat := order("5566 1234")
	assert.Equal(t, conv, chat["conversation_id"])
	other := order("+97455009999")
	assert.Nil(t, other["conversation_id"])

	status, side := e.do(owner, http.MethodGet, e.store("/inbox/conversations/"+conv+"/context"), nil)
	require.Equal(t, http.StatusOK, status, "%v", side)
	orders := side["orders"].([]any)
	require.Len(t, orders, 1)
	assert.Equal(t, true, orders[0].(map[string]any)["from_chat"])
	assert.NotEmpty(t, orders[0].(map[string]any)["token"], "for the order status link")
	assert.Empty(t, side["drafts"])
	status, d := e.do(owner, http.MethodPost, e.store("/draft-orders"), map[string]any{"phone": "+97455661234",
		"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 2}}})
	require.Equal(t, http.StatusCreated, status, "%v", d)
	status, side = e.do(owner, http.MethodGet, e.store("/inbox/conversations/"+conv+"/context"), nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, side["drafts"], 1, "an open manual order: its payment link can go in a reply")
	assert.Equal(t, d["name"], side["drafts"].([]any)[0].(map[string]any)["name"])

	// Reports: the chat's order is WhatsApp, the other a draft.
	e.drainEvents()
	require.NoError(t, e.svc.Analytics.RebuildStore(context.Background(), e.storeID))
	rows, err := e.owner.Query(context.Background(), `SELECT order_id::text, channel FROM fact_orders`)
	require.NoError(t, err)
	got := map[string]string{}
	for rows.Next() {
		var id, ch string
		require.NoError(t, rows.Scan(&id, &ch))
		got[id] = ch
	}
	rows.Close()
	assert.Equal(t, "whatsapp", got[chat["id"].(string)])
	assert.Equal(t, "draft", got[other["id"].(string)])

	// The WhatsApp report: the chat and the order it brought.
	status, rep := e.do(owner, http.MethodGet, e.store("/whatsapp/report"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
	assert.InDelta(t, 1, rep["conversations"], 0)
	assert.InDelta(t, 1, rep["chat_orders"], 0)
	assert.Equal(t, "200.00", rep["chat_sales"])
	assert.InDelta(t, 0, rep["cod_orders"], 0, "manual orders aren't cash on delivery")

	// Outside the window: no credit.
	_, err = e.owner.Exec(context.Background(), `UPDATE conversations SET last_inbound_at = now() - interval '8 days'`)
	require.NoError(t, err)
	assert.Nil(t, order("+97455661234")["conversation_id"])
}

// TestWhatsAppMessageEvents: messages reach app webhooks
// (whatsapp_messages/create, /update) without the customer's number.
func TestWhatsAppMessageEvents(t *testing.T) {
	e := newEnv(t)
	e.connectWhatsApp()
	e.setFeature("whatsapp_inbox", ptrBool(true), nil)
	require.Equal(t, http.StatusOK, e.whatsAppHook(inboundHook("wamid.ev1", "97455661234", "Reem", "Do you deliver to Lusail?", time.Now())))
	var n int
	var data string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*), max(args->'event'->>'data') FROM river_job
		WHERE kind = 'event.dispatch' AND args->'event'->>'type' = 'whatsapp_message.created'`).Scan(&n, &data))
	assert.Equal(t, 1, n)
	assert.Contains(t, data, "Do you deliver to Lusail?")
	assert.NotContains(t, data, "55661234", "no phone number")
}

package adminapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/wacommerce"
)

// fakeItems stands in for the product feed (test products have no images).
type fakeItems struct{ items []marketing.FeedItem }

func (f *fakeItems) CatalogItems(context.Context, db.TenantTx, string) ([]marketing.FeedItem, error) {
	return f.items, nil
}

func orderHook(id, from, name string, items ...[2]any) string {
	var parts []string
	for _, it := range items {
		parts = append(parts, fmt.Sprintf(`{"product_retailer_id":%q,"quantity":%v,"item_price":50,"currency":"QAR"}`, it[0], it[1]))
	}
	return fmt.Sprintf(`{"object":"whatsapp_business_account","entry":[{"changes":[{"value":{"messaging_product":"whatsapp",
		"contacts":[{"wa_id":%q,"profile":{"name":%q}}],
		"messages":[{"id":%q,"from":%q,"timestamp":"%d","type":"order","order":{"catalog_id":"555000111","text":"Deliver after 5pm",
		"product_items":[%s]}}]}}]}]}`, from, name, id, from, time.Now().Unix(), strings.Join(parts, ","))
}

// TestWhatsAppCatalog: the catalog is linked and synced (only changes), and
// a cart sent in a chat becomes a draft order answered with its link.
func TestWhatsAppCatalog(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Chat Tee", "50", 10)
	f := e.connectWhatsApp()
	items := &fakeItems{items: []marketing.FeedItem{
		{ID: st.variant, GroupID: "p1", Title: "Chat Tee", Description: "Soft", Link: "https://shop.sooquna.test/products/chat-tee", Image: "https://cdn/x.jpg",
			Availability: "in_stock", Price: "50.00 QAR"},
		{ID: "v-2", GroupID: "p2", Title: "Mug", Link: "https://shop.sooquna.test/products/mug", Image: "https://cdn/m.jpg", Availability: "out_of_stock", Price: "20.00 QAR"},
	}}
	e.svc.WACommerce.SetItems(items)

	status, _ := e.do(owner, http.MethodPut, e.store("/whatsapp/catalog"), map[string]any{"catalog_id": "555000111"})
	assert.Equal(t, http.StatusConflict, status, "the feature is off")
	e.setFeature("whatsapp_catalog", ptrBool(true), nil)
	status, out := e.do(owner, http.MethodPut, e.store("/whatsapp/catalog"), map[string]any{"catalog_id": "abc"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPut, e.store("/whatsapp/catalog"), map[string]any{"catalog_id": "777"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "Meta doesn't know it: %v", out)

	status, out = e.do(owner, http.MethodPut, e.store("/whatsapp/catalog"), map[string]any{"catalog_id": "555000111", "locale": "en",
		"carts_to_drafts": true, "send_link": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "pending", out["status"])
	require.Len(t, f.calls, 2)
	assert.Equal(t, "555000111", f.calls[0].Body["catalog_id"])
	assert.Contains(t, f.calls[1].Query, "is_cart_enabled=true")

	sync := func() {
		t.Helper()
		w := &wacommerce.SyncWorker{WACommerce: e.svc.WACommerce}
		require.NoError(t, w.Work(context.Background(), &river.Job[wacommerce.SyncArgs]{Args: wacommerce.SyncArgs{Store: jobs.Store{ID: e.storeID}}}))
	}
	batches := func() []graphCall {
		var out []graphCall
		for _, c := range f.calls {
			if strings.HasSuffix(c.Path, "/items_batch") {
				out = append(out, c)
			}
		}
		return out
	}
	sync()
	require.Len(t, batches(), 1)
	reqs := batches()[0].Body["requests"].([]any)
	require.Len(t, reqs, 2)
	first := reqs[0].(map[string]any)["data"].(map[string]any)
	assert.Equal(t, "UPDATE", reqs[0].(map[string]any)["method"])
	assert.Equal(t, "in stock", first["availability"])
	assert.Equal(t, "50.00 QAR", first["price"])
	status, out = e.do(owner, http.MethodGet, e.store("/whatsapp/catalog"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "synced", out["status"])
	assert.InDelta(t, 2, out["items"], 0)

	// Nothing changed: nothing sent. The mug is gone: deleted.
	sync()
	assert.Len(t, batches(), 1)
	items.items = items.items[:1]
	sync()
	require.Len(t, batches(), 2)
	reqs = batches()[1].Body["requests"].([]any)
	require.Len(t, reqs, 1)
	assert.Equal(t, "DELETE", reqs[0].(map[string]any)["method"])
	assert.Equal(t, "v-2", reqs[0].(map[string]any)["data"].(map[string]any)["id"])

	// A cart sent in the chat: a draft with the link, answered once.
	hook := orderHook("wamid.CART1", "97455551234", "Maha Saleh", [2]any{st.variant, 2}, [2]any{"not-a-variant", 1})
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook))
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook), "Meta delivers it again")
	var drafts int
	var note, phone string
	var tags []string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*), max(note), max(phone), max(tags::text)::text[] FROM draft_orders`).
		Scan(&drafts, &note, &phone, &tags))
	assert.Equal(t, 1, drafts)
	assert.Equal(t, "+97455551234", phone)
	assert.Contains(t, note, "Sent on WhatsApp by Maha Saleh")
	assert.Contains(t, note, "Deliver after 5pm")
	assert.Contains(t, note, "1 item(s)")
	assert.Equal(t, []string{"whatsapp"}, tags)
	var status2, link string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status, coalesce(invoice_token, '') FROM draft_orders`).Scan(&status2, &link))
	assert.Equal(t, "invoice_sent", status2)
	assert.NotEmpty(t, link)
	var replies []string
	for _, m := range f.sent {
		if m["type"] == "text" {
			replies = append(replies, m["text"].(map[string]any)["body"].(string))
		}
	}
	require.Len(t, replies, 1, "one answer")
	assert.Contains(t, replies[0], "#D1")
	assert.Contains(t, replies[0], "QAR 100.00")
	assert.Contains(t, replies[0], "/invoices/"+link)
	var notes int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM admin_notifications WHERE type = 'whatsapp_order'`).Scan(&notes))
	assert.Equal(t, 1, notes)

	// Disconnecting stops it.
	status, _ = e.do(owner, http.MethodDelete, e.store("/whatsapp/catalog"), nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(owner, http.MethodGet, e.store("/whatsapp/catalog"), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

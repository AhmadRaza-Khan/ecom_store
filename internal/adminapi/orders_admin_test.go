package adminapi

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The staff screens around an order: counts and filters, editing contact,
// notes, tags and addresses, comments, deleting a draft, carriers, and a
// pickup order made ready.
func TestOrderAdminEdits(t *testing.T) {
	e := newEnv(t)
	own := plain(e.ownerID)
	st := e.stocked("Cap", "40.00", 10)
	o := e.draftOrder(st.variant, 1, true)
	id := o["id"].(string)

	// Counts for the list's filters.
	status, counts := e.do(own, http.MethodGet, e.store("/orders/counts"), nil)
	require.Equal(t, http.StatusOK, status, "%v", counts)
	assert.EqualValues(t, 1, counts["unfulfilled"])
	assert.EqualValues(t, 1, counts["unpaid"])

	// Edit what staff may change.
	status, up := e.do(own, http.MethodPatch, e.store("/orders/"+id), map[string]any{"version": o["version"],
		"note": "  Leave at reception  ", "tags": []string{"VIP", "gift"}, "email": "New@Example.com", "phone": "+97455501234",
		"attributes": map[string]string{"gift_wrap": "yes"},
		"shipping_address": map[string]any{"first_name": "Mariam", "last_name": "Ali", "address1": "Street 12", "city": "Doha",
			"country_code": "QA", "phone": "+97455501234"}})
	require.Equal(t, http.StatusOK, status, "%v", up)
	assert.Equal(t, "Leave at reception", up["note"])
	assert.Equal(t, "new@example.com", up["email"])
	assert.ElementsMatch(t, []any{"VIP", "gift"}, up["tags"])
	assert.Equal(t, "Mariam", up["shipping_address"].(map[string]any)["first_name"])
	status, bad := e.do(own, http.MethodPatch, e.store("/orders/"+id), map[string]any{"version": up["version"], "email": "not-an-email"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", bad)
	status, _ = e.do(own, http.MethodPatch, e.store("/orders/"+id), map[string]any{"version": o["version"], "note": "stale"})
	assert.Equal(t, http.StatusConflict, status, "an old version")

	// The list's filters.
	for _, q := range []url.Values{
		{"tag": {"VIP"}}, {"financial_status": {"pending"}}, {"fulfillment_status": {"unfulfilled"}}, {"q": {"Mariam"}},
		{"payment_method": {"manual"}}, {"delivery_method": {"shipping"}}, {"sort": {"-total"}}, {"state": {"open"}},
		{"processed_at_min": {time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, "processed_at_max": {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}},
	} {
		status, list := e.do(own, http.MethodGet, e.store("/orders?"+q.Encode()), nil)
		require.Equal(t, http.StatusOK, status, "%v: %v", q, list)
	}
	status, list := e.do(own, http.MethodGet, e.store("/orders?tag=VIP"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, list["data"], 1)
	status, _ = e.do(own, http.MethodGet, e.store("/orders?processed_at_min=yesterday"), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "dates are RFC 3339")

	// Comments: add, then delete.
	status, _ = e.do(own, http.MethodPost, e.store("/orders/"+id+"/comments"), map[string]any{"body": "Called the customer"})
	require.Equal(t, http.StatusCreated, status)
	status, tl := e.do(own, http.MethodGet, e.store("/orders/"+id+"/timeline"), nil)
	require.Equal(t, http.StatusOK, status)
	var comment string
	for _, ev := range tl["data"].([]any) {
		if ev.(map[string]any)["kind"] == "comment" {
			comment = ev.(map[string]any)["id"].(string)
		}
	}
	require.NotEmpty(t, comment)
	status, _ = e.do(own, http.MethodDelete, e.store("/orders/"+id+"/comments/"+comment), nil)
	require.Equal(t, http.StatusNoContent, status)

	// Carriers offered when fulfilling.
	status, carriers := e.do(own, http.MethodGet, e.store("/orders/carriers"), nil)
	require.Equal(t, http.StatusOK, status, "%v", carriers)

	// A draft that's never sent is deleted.
	status, d := e.do(own, http.MethodPost, e.store("/draft-orders"), map[string]any{"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 1}}})
	require.Equal(t, http.StatusCreated, status, "%v", d)
	status, _ = e.do(own, http.MethodDelete, e.store("/draft-orders/"+d["id"].(string)), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(own, http.MethodGet, e.store("/draft-orders/"+d["id"].(string)), nil)
	assert.Equal(t, http.StatusNotFound, status)

	// A pickup order: ready for pickup once, then not again.
	p := e.draftOrder(st.variant, 1, false)
	fo := firstFO(p)["id"].(string)
	_, err := e.owner.Exec(context.Background(), `UPDATE fulfillment_orders SET delivery_method = 'pickup' WHERE id = $1`, fo)
	require.NoError(t, err)
	status, ready := e.do(own, http.MethodPost, e.store("/orders/"+p["id"].(string)+"/fulfillment-orders/"+fo+"/ready-for-pickup"), map[string]any{"notify_customer": false})
	require.Equal(t, http.StatusOK, status, "%v", ready)
	assert.Equal(t, "in_progress", firstFO(ready)["status"])
	status, _ = e.do(own, http.MethodPost, e.store("/orders/"+p["id"].(string)+"/fulfillment-orders/"+fo+"/ready-for-pickup"), map[string]any{})
	assert.Equal(t, http.StatusConflict, status)
	status, _ = e.do(own, http.MethodPost, e.store("/orders/"+id+"/fulfillment-orders/"+firstFO(o)["id"].(string)+"/ready-for-pickup"), map[string]any{})
	assert.Equal(t, http.StatusConflict, status, "not a pickup order")
}

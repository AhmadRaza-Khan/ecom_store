package adminapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Digital products (specs 13 §5): a file on the product, a download per
// order line that opens once the order is paid, counted and limited, and an
// email when payment arrives.
func TestDigitalDownloads(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	own := plain(e.ownerID)
	var product string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT product_id::text FROM variants WHERE id = $1`, variant).Scan(&product))
	asset := func(purpose string, public bool) string {
		id := uuid.New()
		_, err := e.owner.Exec(ctx, `INSERT INTO assets (store_id, id, kind, purpose, filename, content_type, size_bytes, public, status, storage_key)
			VALUES ($1, $2, 'file', $3, 'guide.pdf', 'application/pdf', 10, $4, 'ready', 'stores/x/digital/guide.pdf')`, e.storeID, id, purpose, public)
		require.NoError(t, err)
		return id.String()
	}
	files := e.store("/products/" + product + "/files")

	// Only private digital uploads can be sold.
	status, out := e.do(own, http.MethodPost, files, map[string]any{"asset_id": asset("product_media", true)})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(own, http.MethodPost, files, map[string]any{"asset_id": asset("digital", false), "max_downloads": -1})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, file := e.do(own, http.MethodPost, files, map[string]any{"asset_id": asset("digital", false), "name": "Size guide", "max_downloads": 2})
	require.Equal(t, http.StatusCreated, status, "%v", file)
	assert.Equal(t, "Size guide", file["name"])
	assert.EqualValues(t, 30, file["expires_days"], "default expiry")
	status, list := e.do(own, http.MethodGet, files, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, list["data"], 1)

	// A bank transfer order: the download waits for payment.
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/bank_transfer"), map[string]any{"enabled": true,
		"instructions": "IBAN QA00 0000"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	token, _ := e.checkoutWith(variant, "bank_transfer")
	var orderID string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id::text FROM orders WHERE token = $1`, token).Scan(&orderID))
	status, dl := e.do(own, http.MethodGet, e.store("/orders/"+orderID+"/downloads"), nil)
	require.Equal(t, http.StatusOK, status, "%v", dl)
	require.Len(t, dl["data"], 1)
	d := dl["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "unpaid", d["state"])
	assert.Nil(t, d["expires_at"])
	downloadID := d["id"].(string)

	s := e.storefront()
	status, page := s.page("/orders/" + token)
	require.Equal(t, http.StatusOK, status, page)
	assert.Contains(t, page, "Size guide")
	assert.Contains(t, page, "Available once your payment is received.")
	assert.NotContains(t, page, "/downloads/"+downloadID, "no link before payment")
	get := func() shopRes {
		res, _ := s.do(http.MethodGet, "/orders/"+token+"/downloads/"+downloadID, "", nil)
		return res
	}
	res := get()
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Contains(t, res.Header.Get("Location"), "/orders/"+token+"?download=unavailable")

	// Paid: the link works, twice, then it's used up.
	status, out = e.do(own, http.MethodPost, e.store("/orders/"+orderID+"/mark-paid"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	assert.Contains(t, e.notifyLink("order_downloads"), "/orders/"+token+"#downloads", "the buyer is emailed their downloads")
	status, page = s.page("/orders/" + token)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, "/orders/"+token+"/downloads/"+downloadID)
	assert.Contains(t, page, "2 downloads left")
	for i := range 2 {
		res = get()
		require.Equal(t, http.StatusFound, res.StatusCode, "download %d: %s", i+1, res.Header.Get("Location"))
		assert.Contains(t, res.Header.Get("Location"), "guide.pdf", "a signed URL of the file")
	}
	res = get()
	assert.Equal(t, http.StatusSeeOther, res.StatusCode, "used up")
	status, page = s.page("/orders/" + token + "?download=unavailable")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, "used all the downloads for this file.")
	assert.Contains(t, page, "See the details below, or contact the store.")

	// Someone else's token, or a made-up id, gets nothing.
	other, _ := e.checkoutWith(variant, "bank_transfer")
	res, _ = s.do(http.MethodGet, "/orders/"+other+"/downloads/"+downloadID, "", nil)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	res, _ = s.do(http.MethodGet, "/orders/"+token+"/downloads/not-an-id", "", nil)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)

	// Support resets the count; the download works again with a fresh expiry.
	status, d = e.do(own, http.MethodPost, e.store("/orders/"+orderID+"/downloads/"+downloadID+"/reset"), nil)
	require.Equal(t, http.StatusOK, status, "%v", d)
	assert.Equal(t, "available", d["state"])
	assert.NotNil(t, d["expires_at"])
	assert.Equal(t, http.StatusFound, get().StatusCode)

	// Expired: no more downloads.
	_, err := e.owner.Exec(ctx, `UPDATE order_downloads SET expires_at = now() - interval '1 minute' WHERE id = $1`, downloadID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusSeeOther, get().StatusCode)

	// Removing the file from the product keeps past orders' downloads.
	status, _ = e.do(own, http.MethodDelete, files+"/"+file["id"].(string), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, dl = e.do(own, http.MethodGet, e.store("/orders/"+orderID+"/downloads"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, dl["data"], 1)
	assert.True(t, strings.HasPrefix(dl["data"].([]any)[0].(map[string]any)["state"].(string), "expired"))
}

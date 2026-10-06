package adminapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCustomersAdminFlow(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)

	status, c := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{
		"first_name": "Noor", "phone": "5555 1234", "tags": []string{"vip"},
		"email_marketing": map[string]any{"state": "subscribed"},
		"addresses":       []map[string]any{{"city": "Doha", "extra": map[string]any{"zone": "66", "street": "950", "building": "12"}}},
	})
	require.Equal(t, http.StatusCreated, status, "%v", c)
	id := c["id"].(string)
	assert.Equal(t, "+97455551234", c["phone"])
	assert.Equal(t, true, c["accepts_email_marketing"])
	require.NotNil(t, c["default_address"])

	status, out := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"first_name": "No contact"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	status, out = e.do(owner, http.MethodPatch, e.store("/customers/"+id), map[string]any{"note": "Allergic to oud", "version": c["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPatch, e.store("/customers/"+id), map[string]any{"note": "stale", "version": c["version"]})
	assert.Equal(t, http.StatusConflict, status, "%v", out)

	status, out = e.do(owner, http.MethodGet, e.store("/customers?q=noor&sort=-amount_spent"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 1)
	status, out = e.do(owner, http.MethodGet, e.store("/customers/count?tag=VIP"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(1), out["count"])
	status, out = e.do(owner, http.MethodGet, e.store("/customers/tags"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "vip", out["data"].([]any)[0].(map[string]any)["tag"])

	status, out = e.do(owner, http.MethodPost, e.store("/customers/"+id+"/comments"), map[string]any{"body": "Called about sizes"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/customers/"+id+"/timeline"), nil)
	require.Equal(t, http.StatusOK, status)
	first := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "comment", first["kind"])
	assert.Equal(t, true, first["editable"])

	// Segments.
	status, out = e.do(owner, http.MethodPost, e.store("/segments/preview"), map[string]any{"query": "customer_tags CONTAINS 'vip'"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(1), out["count"])
	status, out = e.do(owner, http.MethodPost, e.store("/segments/preview"), map[string]any{"query": "customer_tags = 'vip'"})
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, out["valid"])
	status, out = e.do(owner, http.MethodPost, e.store("/segments"), map[string]any{"name": "VIPs", "query": "customer_tags CONTAINS 'vip'"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	seg := out["id"].(string)
	status, out = e.do(owner, http.MethodGet, e.store("/customers?segment_id="+seg), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 1)
	status, out = e.do(owner, http.MethodGet, e.store("/segments/fields"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.NotEmpty(t, out["data"])

	// Merge a duplicate in.
	status, dup := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"email": "noor@example.com", "last_name": "Hassan"})
	require.Equal(t, http.StatusCreated, status, "%v", dup)
	status, out = e.do(owner, http.MethodGet, e.store("/customers/"+id+"/merge-preview?source_id="+dup["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/customers/"+id+"/merge"), map[string]any{"source_id": dup["id"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "noor@example.com", out["email"])
	assert.Equal(t, "Noor Hassan", out["display_name"])
	status, out = e.do(owner, http.MethodGet, e.store("/customers/"+dup["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, id, out["id"], "merged id redirects")

	// Export and settings.
	status, out = e.do(owner, http.MethodPost, e.store("/customer-exports"), map[string]any{"tag": "vip"})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/customer-settings"), nil)
	require.Equal(t, http.StatusOK, status)
	status, out = e.do(owner, http.MethodPatch, e.store("/customer-settings"), map[string]any{"accounts": "required", "login_method": "classic", "version": out["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "required", out["accounts"])
	status, out = e.do(owner, http.MethodGet, e.store("/address-schemas/sa"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "SA", out["country"])

	// Erasure needs a recent second-factor sign-in.
	status, out = e.do(owner, http.MethodPost, e.store("/customers/"+id+"/erase"), nil)
	assert.Contains(t, []string{"step_up_required", "mfa_required"}, out["code"], "%d %v", status, out)
	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/customers/"+id+"/erase"), nil)
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/customers/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Nil(t, out["email"])
	assert.NotNil(t, out["erased_at"])
}

// Bell notifications render in the viewer's language, not the store's.
func TestNotificationsFollowViewerLanguage(t *testing.T) {
	e := newEnv(t)
	require.NoError(t, e.svc.Notify.NotifyOwner(t.Context(), e.storeID, "inventory_low_stock", map[string]string{"count": "3", "items": "Abaya"}))
	title := func(lang string) string {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/notifications"), nil)
		req.Header.Set("X-Test-User", e.ownerID.String())
		req.Header.Set("X-Test-AMR", "pwd")
		req.Header.Set("Accept-Language", lang)
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var out struct {
			Data []struct {
				Title string `json:"title"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		require.NotEmpty(t, out.Data)
		return out.Data[0].Title
	}
	assert.Equal(t, "3 products are low on stock", title("en"))
	assert.Equal(t, "3 منتجات أوشكت على النفاد", title("ar"))
}

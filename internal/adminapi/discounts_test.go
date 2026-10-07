package adminapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *env) preview(variant string, qty int, codes ...string) map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/discounts/preview"), map[string]any{
		"lines": []map[string]any{{"variant_id": variant, "quantity": qty}}, "codes": codes})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return out
}

func TestDiscountsAdminFlow(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	p := e.createProduct(map[string]any{"title": "Abaya", "variants": []map[string]any{{"price": "100.00"}}})
	variant := p["variants"].([]any)[0].(map[string]any)["id"].(string)

	// Amount off order with a code and a minimum.
	status, d := e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{
		"method": "code", "type": "order", "code": "eid10", "value_type": "percentage", "value": "10",
		"min_requirement": map[string]any{"type": "amount", "amount": "150.00"}, "once_per_customer": true})
	require.Equal(t, http.StatusCreated, status, "%v", d)
	id := d["id"].(string)
	assert.Equal(t, "eid10", d["title"], "code discounts are titled by their code")
	assert.Equal(t, "active", d["status"])
	assert.Equal(t, "150.00", d["min_requirement"].(map[string]any)["amount"])
	status, out := e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{
		"method": "code", "type": "order", "code": "EID10", "value_type": "percentage", "value": "5"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "codes are case-insensitive and unique: %v", out)

	out = e.preview(variant, 1, "EID10")
	assert.Equal(t, "0.00", out["discount"])
	assert.Equal(t, "minimum_not_met", out["rejected"].([]any)[0].(map[string]any)["reason"])
	out = e.preview(variant, 2, "Eid10")
	assert.Equal(t, "20.00", out["discount"])
	out = e.preview(variant, 2, "NOPE")
	assert.Equal(t, "not_found", out["rejected"].([]any)[0].(map[string]any)["reason"])

	// An automatic BXGY: buy 2 abayas, get 1 free (doesn't combine with EID10).
	status, b := e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{
		"method": "automatic", "type": "bxgy", "title": "Buy 2 get 1",
		"bxgy": map[string]any{
			"buy": map[string]any{"type": "quantity", "quantity": 2, "items": map[string]any{"product_ids": []string{p["id"].(string)}}},
			"get": map[string]any{"quantity": 1, "items": map[string]any{"product_ids": []string{p["id"].(string)}}, "value_type": "free"}}})
	require.Equal(t, http.StatusCreated, status, "%v", b)
	out = e.preview(variant, 3, "EID10")
	assert.Equal(t, "100.00", out["discount"], "the better one wins")
	assert.Equal(t, "not_combinable", out["rejected"].([]any)[0].(map[string]any)["reason"])

	// List, filter, lookup.
	status, out = e.do(owner, http.MethodGet, e.store("/discounts?method=automatic"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 1)
	status, out = e.do(owner, http.MethodGet, e.store("/discounts?q=eid"), nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, out["data"], 1)
	assert.Equal(t, "eid10", out["data"].([]any)[0].(map[string]any)["code"])
	status, out = e.do(owner, http.MethodGet, e.store("/discounts/lookup?code=EID10"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, id, out["id"])

	// Update: the single code is edited with the form.
	status, d = e.do(owner, http.MethodPut, e.store("/discounts/"+id), map[string]any{
		"code": "EID20", "value_type": "percentage", "value": "20", "combines_with": map[string]any{"product": true}, "version": d["version"]})
	require.Equal(t, http.StatusOK, status, "%v", d)
	assert.Equal(t, "EID20", d["code"])
	assert.Equal(t, "EID20", d["title"])

	// Bulk codes and export.
	status, out = e.do(owner, http.MethodPost, e.store("/discounts/"+id+"/codes/generate"), map[string]any{"count": 500, "prefix": "VIP-"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, float64(500), out["added"])
	status, out = e.do(owner, http.MethodGet, e.store("/discounts/"+id+"/codes?q=VIP"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(501), out["total"])
	assert.Len(t, out["data"], 100)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/discounts/"+id+"/codes/export"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 502, strings.Count(rec.Body.String(), "\n"), "header + 501 codes")

	// Deactivate: codes stop working; duplicate; delete.
	status, out = e.do(owner, http.MethodPost, e.store("/discounts/"+id+"/deactivate"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "expired", out["status"])
	out = e.preview(variant, 2, "EID20")
	assert.Equal(t, "expired", out["rejected"].([]any)[0].(map[string]any)["reason"])
	status, out = e.do(owner, http.MethodPost, e.store("/discounts/"+id+"/activate"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "active", out["status"])
	status, out = e.do(owner, http.MethodPost, e.store("/discounts/"+id+"/duplicate"), nil)
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.NotEqual(t, id, out["id"])
	status, _ = e.do(owner, http.MethodDelete, e.store("/discounts/"+b["id"].(string)), nil)
	assert.Equal(t, http.StatusNoContent, status)

	// Validation.
	status, out = e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{"method": "automatic", "type": "product", "title": "x",
		"value_type": "percentage", "value": "150"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{"method": "automatic", "type": "product", "title": "x",
		"value_type": "percentage", "value": "10", "applies_to": map[string]any{"all": false}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "products or collections required: %v", out)
}

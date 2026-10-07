package adminapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func countryRow(t *testing.T, out map[string]any, code string) map[string]any {
	t.Helper()
	for _, c := range out["data"].([]any) {
		if row := c.(map[string]any); row["country"] == code {
			return row
		}
	}
	t.Fatalf("country %s not listed", code)
	return nil
}

func TestTaxSettingsAndPreview(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)

	status, out := e.do(owner, http.MethodGet, e.store("/tax/settings"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["prices_include_tax"], "GCC default")

	status, out = e.do(owner, http.MethodGet, e.store("/tax/countries"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	ae := countryRow(t, out, "AE")
	assert.Equal(t, "5", ae["rate_percent"])
	assert.Equal(t, false, ae["collecting"])
	assert.Equal(t, "15", countryRow(t, out, "SA")["rate_percent"], "KSA rate in force today")
	assert.Equal(t, "0", countryRow(t, out, "QA")["rate_percent"])

	status, out = e.do(owner, http.MethodPost, e.store("/tax/registrations"), map[string]any{"country": "ae", "number": "100123456700003"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	reg := out["id"].(string)
	status, _ = e.do(owner, http.MethodPost, e.store("/tax/registrations"), map[string]any{"country": "AE"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "one registration per country")

	p := e.createProduct(map[string]any{"title": "Oud", "variants": []map[string]any{{"price": "105.00"}}})
	variant := p["variants"].([]any)[0].(map[string]any)["id"].(string)
	preview := func() map[string]any {
		status, out := e.do(owner, http.MethodPost, e.store("/tax/preview"), map[string]any{
			"country": "AE", "lines": []map[string]any{{"variant_id": variant, "quantity": 2}}, "shipping": "10.50"})
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out
	}
	out = preview()
	assert.Equal(t, float64(1000+50), out["tax"], "5% inside 210.00 + 5% inside 10.50 (QAR minor units)")
	assert.Equal(t, "Oud", out["lines"].([]any)[0].(map[string]any)["title"])

	// A zero-rate override for the product, then exclusive pricing.
	status, out = e.do(owner, http.MethodPost, e.store("/tax/overrides"), map[string]any{
		"scope": "product", "scope_id": p["id"], "country": "AE", "rate_percent": "0", "name": "Zero-rated"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "Oud", out["scope_title"])
	status, out = e.do(owner, http.MethodPost, e.store("/tax/overrides"), map[string]any{
		"scope": "product", "country": "AE", "rate_percent": "0"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "product scope needs a product: %v", out)
	out = preview()
	assert.Equal(t, float64(50), out["tax"], "only shipping is taxed now")

	status, out = e.do(owner, http.MethodGet, e.store("/tax/settings"), nil)
	require.Equal(t, http.StatusOK, status)
	status, out = e.do(owner, http.MethodPatch, e.store("/tax/settings"), map[string]any{"prices_include_tax": false, "charge_tax_on_shipping": false,
		"rounding": "per_line", "display_mode": "exclusive", "version": out["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	out = preview()
	assert.Equal(t, float64(0), out["tax"])
	assert.Equal(t, float64(21000+1050), out["total"])

	// Turning collection off for the country.
	status, out = e.do(owner, http.MethodPatch, e.store("/tax/registrations/"+reg), map[string]any{"number": "100123456700003", "active": false})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/tax/countries"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, countryRow(t, out, "AE")["collecting"])

	status, out = e.do(owner, http.MethodGet, e.store("/tax/rates"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.GreaterOrEqual(t, len(out["data"].([]any)), 8, "GCC rates with history")
}

package notify

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Buyer emails carry the store's logo and colour; merchant emails come from
// Sooquna. Both have the type's header picture, in the ink that reads on
// the band.
func TestRenderBranding(t *testing.T) {
	shop := StoreInfo{Name: "Noor Sweets", PrimaryColor: "#FDE68A", LogoURL: "https://cdn.sooquna.test/s/logo.png", Locale: "en"}
	const api = "https://api.sooquna.test"

	m, err := Render(SendArgs{Type: "order_confirmation", Locale: "en", Vars: map[string]string{"order": "#1001"}, Link: "https://noor.sooquna.test/o/1"}, shop, api)
	require.NoError(t, err)
	assert.Contains(t, m.HTML, `src="https://cdn.sooquna.test/s/logo.png"`, "the store's logo")
	assert.Contains(t, m.HTML, `src="https://api.sooquna.test/email-art/bag-dark.png?v=`, "ink art on a light store colour")
	assert.Contains(t, m.HTML, `bgcolor="#FDE68A"`)
	assert.NotContains(t, m.HTML, "sooquna-logo.png")
	assert.Equal(t, "Noor Sweets", m.FromName, "buyers get it from the store")
	assert.Contains(t, m.HTML, "color:#1c1917;padding:12px", "dark button text on a light colour")

	noLogo := shop
	noLogo.LogoURL = ""
	m, err = Render(SendArgs{Type: "shipping_confirmation", Locale: "en"}, noLogo, api)
	require.NoError(t, err)
	assert.Contains(t, m.HTML, `font-weight:700">Noor Sweets</span>`, "no logo: the store's name")
	assert.Contains(t, m.HTML, "/email-art/truck-dark.png")

	m, err = Render(SendArgs{Type: "billing_payment_failed", Locale: "ar"}, shop, api)
	require.NoError(t, err)
	assert.Contains(t, m.HTML, `src="https://api.sooquna.test/email-art/sooquna-logo.png?v=`, "merchant emails: Sooquna's logo")
	assert.Contains(t, m.HTML, "/email-art/alert-light.png", "white art on Sooquna's colour")
	assert.Contains(t, m.HTML, "Noor Sweets", "which store it's about")
	assert.NotContains(t, m.HTML, "cdn.sooquna.test")
	assert.Equal(t, "Sooquna", m.FromName, "merchants get it from Sooquna")

	m, err = Render(SendArgs{Type: "order_confirmation", Locale: "en"}, shop, "")
	require.NoError(t, err)
	assert.NotContains(t, m.HTML, "email-art", "no API URL: no pictures")
}

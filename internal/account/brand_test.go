package account

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sooquna/sooquna/internal/checkout"
)

// Account pages keep Sooquna's maroon until the merchant picks a checkout
// accent; then the store's colour (and plain headings) take over.
func TestBrandCSS(t *testing.T) {
	def := brandCSS(checkout.Settings{AccentColor: "#171717", ButtonRadius: 6})
	assert.Equal(t, ":root{--radius:6px}\n", def)
	assert.Equal(t, def, brandCSS(checkout.Settings{AccentColor: "#171717", ButtonRadius: 6}))

	own := brandCSS(checkout.Settings{AccentColor: "#0B6E4F", ButtonRadius: 12})
	assert.Contains(t, own, "--radius:12px")
	assert.Contains(t, own, "--accent:#0B6E4F")
	assert.Contains(t, own, "--heading:var(--text)")
	assert.Contains(t, own, "color-mix(in srgb,#0B6E4F 9%,#fff)")
}

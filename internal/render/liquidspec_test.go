package render

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Every filter themes can use is in the editor's reference.
func TestLiquidSpecCoversFilters(t *testing.T) {
	newEngine()
	listed := map[string]bool{}
	for _, f := range LiquidSpec().Filters {
		listed[f.Name] = true
	}
	n := 0
	registeredFilters.Range(func(k, _ any) bool {
		name := k.(string)
		n++
		if !strings.HasPrefix(name, "__") {
			assert.True(t, listed[name], "filter %q is missing from liquidspec.go", name)
		}
		return true
	})
	assert.Greater(t, n, 40)
	assert.Equal(t, "'a' | append: 'b'", func() string {
		for _, f := range LiquidSpec().Filters {
			if f.Name == "append" {
				return f.Syntax
			}
		}
		return ""
	}())
}

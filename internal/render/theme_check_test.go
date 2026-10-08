package render

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/theme/themepkg"
	"github.com/ecom-platform/ecom/themes"
)

// The first-party themes must pass the theme check (they ship to every store).
func TestLibraryThemesPassCheck(t *testing.T) {
	files, err := themepkg.ReadFS(themes.FS, "sahil")
	require.NoError(t, err)
	probs := themepkg.Check(files)
	for _, p := range probs {
		t.Log(p.Severity, p.Error())
	}
	assert.Empty(t, themepkg.Errors(probs))
}

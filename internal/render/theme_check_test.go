package render

import (
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
	"github.com/sooquna/sooquna/themes"
)

// The first-party themes must pass the theme check (they ship to every store).
func TestLibraryThemesPassCheck(t *testing.T) {
	dirs, err := fs.ReadDir(themes.FS, ".")
	require.NoError(t, err)
	n := 0
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		n++
		t.Run(d.Name(), func(t *testing.T) {
			files, err := themepkg.ReadFS(themes.FS, d.Name())
			require.NoError(t, err)
			probs := themepkg.Check(files)
			for _, p := range probs {
				t.Log(p.Severity, p.Error())
			}
			assert.Empty(t, themepkg.Errors(probs))
		})
	}
	assert.GreaterOrEqual(t, n, 2, "sahil and sufra")
}

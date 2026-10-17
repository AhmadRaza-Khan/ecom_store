package taxonomy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	cats, err := Parse()
	require.NoError(t, err)
	require.Greater(t, len(cats), 10000)
	seen := map[string]bool{}
	translated := 0
	for _, c := range cats {
		assert.False(t, seen[c.ID], "duplicate %s", c.ID)
		if c.ParentID != "" {
			assert.True(t, seen[c.ParentID], "%s: parent %s must come first", c.ID, c.ParentID)
		}
		seen[c.ID] = true
		if c.Level <= 2 {
			assert.NotEmpty(t, c.Names["ar"], "top-level category %q needs an Arabic name", c.NameEn)
		}
		if c.Names["ar"] != "" {
			translated++
		}
	}
	assert.GreaterOrEqual(t, translated, 244)
}

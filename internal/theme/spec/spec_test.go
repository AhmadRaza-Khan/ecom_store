package spec

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad(t *testing.T) {
	s, err := Load()
	require.NoError(t, err)
	assert.NotEmpty(t, s.Tags)
	assert.NotEmpty(t, s.Filters)
	assert.NotEmpty(t, s.Objects)
	assert.NotEmpty(t, s.Settings)
	names := map[string]bool{}
	for _, l := range [][]Entry{s.Tags, s.Filters} {
		for _, e := range l {
			names[e.Name] = true
		}
	}
	for _, o := range s.Objects {
		names[o.Name] = true
	}
	// Related and deprecated entries point at real names.
	for _, l := range [][]Entry{s.Tags, s.Filters} {
		for _, e := range l {
			for _, r := range e.Related {
				assert.True(t, names[r], "%s: related %q doesn't exist", e.Name, r)
			}
			if e.Deprecated != "" {
				assert.True(t, names[e.Deprecated], "%s: deprecated for %q, which doesn't exist", e.Name, e.Deprecated)
			}
		}
	}
	for _, o := range s.Objects {
		for _, r := range o.Related {
			assert.True(t, names[r], "%s: related %q doesn't exist", o.Name, r)
		}
	}
	ids := map[string]bool{}
	for _, x := range s.Examples() {
		assert.False(t, ids[x.ID], x.ID)
		ids[x.ID] = true
	}
}

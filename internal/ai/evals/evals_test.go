package evals

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/ai/router"
)

// The fixtures stay well formed (this runs without an API key).
func TestTasksAreWellFormed(t *testing.T) {
	tasks, err := Tasks()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(tasks), 30, "brief section 11: 30-50 tasks")
	assert.LessOrEqual(t, len(tasks), 50)
	types := map[string]bool{}
	for _, tk := range tasks {
		types[tk.Task] = true
	}
	for _, tt := range router.Tasks {
		if tt == router.Redesign {
			continue // covered by custom_section and multi-template theme tasks
		}
		assert.True(t, types[tt], "no eval covers %s", tt)
	}
}

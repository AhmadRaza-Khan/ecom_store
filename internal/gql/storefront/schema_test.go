package storefront

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// The generated code must match api/graphql (run make graphql after changing it).
func TestGeneratedFromSchema(t *testing.T) {
	want, err := os.ReadFile("../../../api/graphql/storefront-2026-10.graphql")
	require.NoError(t, err)
	require.Len(t, sources, 1)
	require.Equal(t, string(want), sources[0].Input, "api/graphql changed: run make graphql")
}

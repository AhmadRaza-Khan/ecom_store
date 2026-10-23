package aiconfig

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultIsValid(t *testing.T) {
	c := Default()
	assert.True(t, c.Enabled)
	assert.Equal(t, "claude-opus-5-5", c.Tiers[Deep].Model)
	assert.Equal(t, Balanced, Fast.Up())
	assert.Equal(t, Tier(""), Deep.Up())
}

// The release fails while the shipped config (or AI_CONFIG_FILE) has a
// TODO(...) placeholder left in it (brief section 9).
func TestNoTODO(t *testing.T) {
	assert.NotContains(t, string(defaultYAML), "TODO(")
	if p := os.Getenv("AI_CONFIG_FILE"); p != "" {
		b, err := os.ReadFile(p) //nolint:gosec // test reads the configured file
		require.NoError(t, err)
		assert.NotContains(t, string(b), "TODO(")
	}
}

func TestCostAndCredits(t *testing.T) {
	c := Default()
	// 1M input + 100k output on Sonnet: 2.00 + 1.00 = $3.00.
	cost := c.Cost("claude-sonnet-5-5", Usage{Input: 1_000_000, Output: 100_000}, false)
	assert.InDelta(t, 3.00, cost, 1e-9)
	assert.InDelta(t, 1.50, c.Cost("claude-sonnet-5-5", Usage{Input: 1_000_000, Output: 100_000}, true), 1e-9)
	// Cache reads are cheap: 1M cached tokens on Opus = $0.20.
	assert.InDelta(t, 0.20, c.Cost("claude-opus-5-5", Usage{CacheRead: 1_000_000}, false), 1e-9)
	// $0.03 x 100 x 2 = 6 credits.
	assert.InDelta(t, 6, c.CreditsFor(0.03), 1e-9)
	assert.InDelta(t, 0.01, c.CreditsFor(0.00001), 1e-9, "never zero for a real call")
}

func TestCapsNeverUnlimited(t *testing.T) {
	c := Default()
	assert.EqualValues(t, 1500, c.MonthlyCredits("basic"))
	assert.EqualValues(t, 375, c.DailyCredits("basic"))
	assert.EqualValues(t, 300, c.MonthlyCredits("some-new-plan"), "unknown plans get the smallest cap")

	bad := strings.Replace(string(defaultYAML), "basic: 1500", "basic: 0", 1)
	_, err := Parse([]byte(bad))
	assert.ErrorContains(t, err, "no unlimited")
	bad = strings.Replace(string(defaultYAML), "store_per_minute: 20", "store_per_minute: 0", 1)
	_, err = Parse([]byte(bad))
	assert.ErrorContains(t, err, "no unlimited")
}

func TestRejectsUnknownKeysAndMissingPrices(t *testing.T) {
	_, err := Parse(append([]byte("surprise: true\n"), defaultYAML...))
	assert.Error(t, err)
	bad := strings.Replace(string(defaultYAML), "claude-opus-5-5:   {", "claude-opus-x:   {", 1)
	_, err = Parse([]byte(bad))
	assert.ErrorContains(t, err, "no price")
}

func TestKillSwitches(t *testing.T) {
	c := Default()
	c.DisabledStores = []string{"noisy"}
	assert.True(t, c.StoreEnabled("artisha"))
	assert.False(t, c.StoreEnabled("noisy"))
	c.EnabledStores = []string{"pilot"}
	assert.True(t, c.StoreEnabled("pilot"), "staged rollout: allow-listed stores only")
	assert.False(t, c.StoreEnabled("artisha"))
	c.EnabledStores = nil
	c.Enabled = false
	assert.False(t, c.StoreEnabled("artisha"))
}

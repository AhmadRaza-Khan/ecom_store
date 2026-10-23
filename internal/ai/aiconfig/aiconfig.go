// Package aiconfig is the AI Builder's configuration: model tiers and IDs,
// prices, job budgets, credits per plan, rate limits and kill switches
// (brief sections 5 and 9). Everything that changes with a model or a price
// lives in ai-models.yaml, never in code.
package aiconfig

import (
	_ "embed"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed ai-models.yaml
var defaultYAML []byte

type Tier string

const (
	Fast     Tier = "fast"
	Balanced Tier = "balanced"
	Deep     Tier = "deep"
)

// Order is the tiers from cheapest to most capable.
var Order = []Tier{Fast, Balanced, Deep}

// Up is the next tier up ("" at the top).
func (t Tier) Up() Tier {
	i := slices.Index(Order, t)
	if i < 0 || i == len(Order)-1 {
		return ""
	}
	return Order[i+1]
}

type TierConfig struct {
	Model     string `yaml:"model"`
	MaxTokens int64  `yaml:"max_tokens"`
	Effort    string `yaml:"effort"`
	Thinking  bool   `yaml:"thinking"` // show thinking summaries (the model always reasons adaptively)
}

type Price struct {
	Input      float64 `yaml:"input"`
	Output     float64 `yaml:"output"`
	CacheWrite float64 `yaml:"cache_write"`
	CacheRead  float64 `yaml:"cache_read"`
}

type Budget struct {
	MaxTurns   int     `yaml:"max_turns"`
	MaxCostUSD float64 `yaml:"max_cost_usd"`
}

type Credits struct {
	Multiplier          float64          `yaml:"multiplier"`
	DailyShare          float64          `yaml:"daily_share"`
	Plans               map[string]int64 `yaml:"plans"`
	EstimateConfirmOver int64            `yaml:"estimate_confirm_over"`
}

type RateLimits struct {
	StorePerMinute         int `yaml:"store_per_minute"`
	UserPerMinute          int `yaml:"user_per_minute"`
	IPPerMinute            int `yaml:"ip_per_minute"`
	ConcurrentJobsPerStore int `yaml:"concurrent_jobs_per_store"`
	BulkItemsMax           int `yaml:"bulk_items_max"`
}

type Range struct {
	Min int `yaml:"min"`
	Max int `yaml:"max"`
}

type Content struct {
	MetaTitle       Range `yaml:"meta_title"`
	MetaDescription Range `yaml:"meta_description"`
	AltText         Range `yaml:"alt_text"`
}

type Config struct {
	Enabled        bool                `yaml:"enabled"`
	EnabledStores  []string            `yaml:"enabled_stores"` // staged rollout: an allow list when not empty
	DisabledStores []string            `yaml:"disabled_stores"`
	Tiers          map[Tier]TierConfig `yaml:"tiers"`
	FallbackOrder  []Tier              `yaml:"fallback_order"`
	Prices         map[string]Price    `yaml:"prices"`
	BatchDiscount  float64             `yaml:"batch_discount"`
	Budgets        map[string]Budget   `yaml:"budgets"`

	ValidationFailuresBeforeEscalation int `yaml:"validation_failures_before_escalation"`
	MaxEscalationsPerStep              int `yaml:"max_escalations_per_step"`
	BulkBatchThreshold                 int `yaml:"bulk_batch_threshold"`

	Credits       Credits    `yaml:"credits"`
	RateLimits    RateLimits `yaml:"rate_limits"`
	Content       Content    `yaml:"content"`
	RetentionDays int        `yaml:"retention_days"`
}

// Default is the embedded configuration.
func Default() *Config {
	c, err := Parse(defaultYAML)
	if err != nil {
		panic("aiconfig: embedded ai-models.yaml: " + err.Error())
	}
	return c
}

// Load reads path (AI_CONFIG_FILE), or the embedded default when empty.
func Load(path string) (*Config, error) {
	if path == "" {
		return Default(), nil
	}
	b, err := os.ReadFile(path) //nolint:gosec // operator-supplied config path
	if err != nil {
		return nil, fmt.Errorf("aiconfig: %w", err)
	}
	return Parse(b)
}

// Parse decodes and checks a configuration; unknown keys are refused.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("aiconfig: %w", err)
	}
	return &c, c.validate()
}

func (c *Config) validate() error {
	for _, t := range Order {
		tc, ok := c.Tiers[t]
		if !ok || tc.Model == "" || tc.MaxTokens <= 0 {
			return fmt.Errorf("aiconfig: tier %q needs a model and max_tokens", t)
		}
		if _, ok := c.Prices[tc.Model]; !ok {
			return fmt.Errorf("aiconfig: no price for %s", tc.Model)
		}
		switch tc.Effort {
		case "", "low", "medium", "high", "xhigh", "max":
		default:
			return fmt.Errorf("aiconfig: tier %q effort %q", t, tc.Effort)
		}
	}
	for _, t := range c.FallbackOrder {
		if _, ok := c.Tiers[t]; !ok {
			return fmt.Errorf("aiconfig: fallback tier %q is unknown", t)
		}
	}
	if _, ok := c.Budgets["default"]; !ok {
		return fmt.Errorf("aiconfig: budgets.default is required")
	}
	for k, b := range c.Budgets {
		if b.MaxTurns <= 0 || b.MaxCostUSD <= 0 {
			return fmt.Errorf("aiconfig: budget %q needs max_turns and max_cost_usd", k)
		}
	}
	if c.Credits.Multiplier <= 0 || c.Credits.DailyShare <= 0 || c.Credits.DailyShare > 1 {
		return fmt.Errorf("aiconfig: credits.multiplier and daily_share (0..1] are required")
	}
	for plan, n := range c.Credits.Plans {
		if n <= 0 {
			return fmt.Errorf("aiconfig: plan %q needs a positive monthly credit cap (no unlimited plans)", plan)
		}
	}
	r := c.RateLimits
	if r.StorePerMinute <= 0 || r.UserPerMinute <= 0 || r.IPPerMinute <= 0 || r.ConcurrentJobsPerStore <= 0 || r.BulkItemsMax <= 0 {
		return fmt.Errorf("aiconfig: every rate limit must be positive (no unlimited use)")
	}
	if c.RetentionDays <= 0 {
		return fmt.Errorf("aiconfig: retention_days is required")
	}
	return nil
}

// Budget is a task type's per-job budget.
func (c *Config) Budget(task string) Budget {
	if b, ok := c.Budgets[task]; ok {
		return b
	}
	return c.Budgets["default"]
}

// Usage is what one API call consumed.
type Usage struct {
	Input, Output, CacheWrite, CacheRead int64
}

// Cost in US$ of usage on model; batched calls get the batch discount.
func (c *Config) Cost(model string, u Usage, batch bool) float64 {
	p := c.Prices[model]
	cost := (float64(u.Input)*p.Input + float64(u.Output)*p.Output + float64(u.CacheWrite)*p.CacheWrite + float64(u.CacheRead)*p.CacheRead) / 1e6
	if batch && c.BatchDiscount > 0 {
		cost *= c.BatchDiscount
	}
	return cost
}

// Credits a cost is worth to the merchant (rounded up to a hundredth).
func (c *Config) CreditsFor(costUSD float64) float64 {
	return math.Ceil(costUSD*100*c.Credits.Multiplier*100) / 100
}

// MonthlyCredits is a plan's monthly cap; unknown plans get the smallest
// cap there is (never unlimited).
func (c *Config) MonthlyCredits(plan string) int64 {
	if n, ok := c.Credits.Plans[plan]; ok {
		return n
	}
	var low int64 = math.MaxInt64
	for _, n := range c.Credits.Plans {
		low = min(low, n)
	}
	if low == math.MaxInt64 {
		return 0
	}
	return low
}

// DailyCredits is a plan's daily cap.
func (c *Config) DailyCredits(plan string) int64 {
	return int64(math.Ceil(float64(c.MonthlyCredits(plan)) * c.Credits.DailyShare))
}

// StoreEnabled reports whether AI is on for a store: the kill switch, the
// rollout allow list (when set), then the per-store disable list.
func (c *Config) StoreEnabled(handle string) bool {
	if !c.Enabled || slices.Contains(c.DisabledStores, handle) {
		return false
	}
	return len(c.EnabledStores) == 0 || slices.Contains(c.EnabledStores, handle)
}

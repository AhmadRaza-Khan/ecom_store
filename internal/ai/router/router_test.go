package router

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
)

func TestRouteTable(t *testing.T) {
	cfg := aiconfig.Default()
	for task, want := range map[string]aiconfig.Tier{
		ShortAnswer: aiconfig.Fast, AltText: aiconfig.Fast, Meta: aiconfig.Fast,
		ProductDescription: aiconfig.Balanced, BulkContent: aiconfig.Balanced, SEOAudit: aiconfig.Balanced,
		ThemeSettings: aiconfig.Balanced, CustomSection: aiconfig.Deep, Redesign: aiconfig.Deep,
	} {
		d := Route(cfg, Job{Task: task, Complexity: "medium", Items: 1}, "basic", History{})
		assert.Equal(t, want, d.Tier, task)
		assert.Equal(t, cfg.Tiers[want].Model, d.Model, "model ids come from config")
		assert.Positive(t, d.Budget.MaxTurns)
	}
	d := Route(cfg, Job{Task: CustomSection}, "basic", History{})
	assert.True(t, d.Thinking, "deep tier shows its reasoning")
	assert.Equal(t, cfg.Budget(CustomSection), d.Budget)
}

func TestBulkGoesThroughBatches(t *testing.T) {
	cfg := aiconfig.Default()
	d := Route(cfg, Job{Task: BulkContent, Items: 120, Async: true}, "basic", History{})
	assert.True(t, d.Batch)
	assert.Equal(t, aiconfig.Balanced, d.Tier)
	d = Route(cfg, Job{Task: BulkContent, Items: 120}, "basic", History{})
	assert.False(t, d.Batch, "a merchant waiting live doesn't get the batch path")
	d = Route(cfg, Job{Task: Meta, Items: 50, Async: true}, "basic", History{})
	assert.Equal(t, aiconfig.Balanced, d.Tier, "bulk is at least balanced")
}

func TestEscalationAfterValidationFailures(t *testing.T) {
	cfg := aiconfig.Default()
	j := Job{Task: ThemeSettings}
	d := Route(cfg, j, "basic", History{Current: aiconfig.Balanced, ValidationFailures: 1})
	assert.Equal(t, aiconfig.Balanced, d.Tier, "one failure: same tier")
	d = Route(cfg, j, "basic", History{Current: aiconfig.Balanced, ValidationFailures: 2})
	assert.Equal(t, aiconfig.Deep, d.Tier)
	assert.Contains(t, d.Reason, "escalated")
	d = Route(cfg, j, "basic", History{Current: aiconfig.Balanced, ValidationFailures: 3, Escalations: 1})
	assert.Equal(t, aiconfig.Balanced, d.Tier, "at most one escalation per step")
	d = Route(cfg, j, "basic", History{Current: aiconfig.Deep, ValidationFailures: 5})
	assert.Equal(t, aiconfig.Deep, d.Tier, "nothing above deep")
}

func TestDeescalationAfterPlanning(t *testing.T) {
	cfg := aiconfig.Default()
	d := Route(cfg, Job{Task: Redesign}, "basic", History{Current: aiconfig.Deep, PlanDone: true})
	assert.Equal(t, aiconfig.Balanced, d.Tier)
	d = Route(cfg, Job{Task: CustomSection}, "basic", History{Current: aiconfig.Deep, PlanDone: true})
	assert.Equal(t, aiconfig.Deep, d.Tier, "new code stays on deep")
}

func TestFallback(t *testing.T) {
	cfg := aiconfig.Default()
	d := Route(cfg, Job{Task: ProductDescription}, "basic", History{Unavailable: []aiconfig.Tier{aiconfig.Balanced}})
	assert.Equal(t, aiconfig.Deep, d.Tier, "fallback_order: balanced -> deep")
	assert.Contains(t, d.Reason, "fallback")
	d = Route(cfg, Job{Task: CustomSection}, "basic", History{Unavailable: []aiconfig.Tier{aiconfig.Deep}})
	assert.True(t, d.Queue, "custom sections never fall back to a lower tier")
	d = Route(cfg, Job{Task: Meta}, "basic", History{Unavailable: aiconfig.Order})
	assert.True(t, d.Queue)
}

func TestArabicRewrite(t *testing.T) {
	d := Route(aiconfig.Default(), Job{Task: Meta}, "basic", History{Rewrite: true})
	assert.Equal(t, aiconfig.Balanced, d.Tier)
}

func TestClassifyRules(t *testing.T) {
	cases := []struct {
		text, task string
		items      int
		async      bool
	}{
		{"Add a new section for Ramadan offers", CustomSection, 1, false},
		{"make the hero darker", ThemeSettings, 1, false},
		{"write Arabic and English descriptions for these 20 products", ProductDescription, 20, false},
		{"write descriptions for all products missing one", BulkContent, 2, true},
		{"write descriptions for 45 products", BulkContent, 45, true},
		{"fix my SEO", SEOAudit, 1, false},
		{"alt text for this photo", AltText, 1, false},
		{"meta title for the abaya", Meta, 1, false},
		{"how do I add a discount?", ShortAnswer, 1, false},
		{"اكتب وصفاً للمنتج", ProductDescription, 1, false},
		{"أضف قسم جديد للعروض", CustomSection, 1, false},
		{"غيّر لون الهيدر", ThemeSettings, 1, false},
	}
	for _, c := range cases {
		j, ok := Classify(c.text, 0)
		assert.True(t, ok, c.text)
		assert.Equal(t, c.task, j.Task, c.text)
		assert.Equal(t, c.items, j.Items, c.text)
		assert.Equal(t, c.async, j.Async, c.text)
	}
	j, _ := Classify("أضف قسم جديد للعروض", 0)
	assert.Equal(t, "ar", j.Language)
	assert.Equal(t, "high", j.Complexity)
	_, ok := Classify("make it pop", 0)
	assert.False(t, ok, "the fast tier settles what the rules can't")
}

func TestJobValid(t *testing.T) {
	assert.True(t, Job{Task: Meta, Complexity: "low", Language: "ar"}.Valid())
	assert.False(t, Job{Task: "rm -rf", Complexity: "low", Language: "en"}.Valid())
}

// Package router picks the model for each AI job (brief section 5). The
// merchant never chooses a model: rules classify the request (a cheap
// model call settles what the rules can't), Route maps the job to a tier,
// and the history of the job escalates, de-escalates or falls back.
// Route is a pure function of its inputs.
package router

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
)

// Task types.
const (
	ShortAnswer        = "short_answer"        // questions about the store, intent
	AltText            = "alt_text"            // one image's alt text
	Meta               = "meta"                // one meta title/description
	ProductDescription = "product_description" // one product's copy (en + ar)
	Content            = "content"             // other copy: collections, pages, announcement, FAQ
	BulkContent        = "bulk_content"        // many items
	SEOAudit           = "seo_audit"
	ThemeSettings      = "theme_settings" // settings, tokens, add/move/remove sections
	CustomSection      = "custom_section" // new section code
	Redesign           = "redesign"       // several templates
)

var Tasks = []string{ShortAnswer, AltText, Meta, ProductDescription, Content, BulkContent, SEOAudit, ThemeSettings, CustomSection, Redesign}

// Job is the classified request.
type Job struct {
	Task       string `json:"task_type"`
	Complexity string `json:"complexity"` // low | medium | high
	Items      int    `json:"est_items"`
	Vision     bool   `json:"needs_vision"`
	Language   string `json:"language"` // en | ar
	Async      bool   `json:"-"`        // the merchant doesn't wait for it (bulk run in the background)
}

// History is what happened so far in the job (or in the step being routed).
type History struct {
	ValidationFailures int             // consecutive failed validations on the current tier
	Escalations        int             // escalations already made in this step
	Current            aiconfig.Tier   // tier in use ("" at the start)
	PlanDone           bool            // a deep job finished planning; what's left is mechanical
	Unavailable        []aiconfig.Tier // tiers that are overloaded / failing right now
	Rewrite            bool            // an Arabic review asked for one rewrite
}

// Decision is the router's answer.
type Decision struct {
	Tier      aiconfig.Tier
	Model     string
	MaxTokens int64
	Effort    string
	Thinking  bool
	Budget    aiconfig.Budget
	Batch     bool // run through Message Batches
	Queue     bool // no acceptable tier is available: queue and retry later
	Reason    string
}

var defaults = map[string]aiconfig.Tier{
	ShortAnswer: aiconfig.Fast, AltText: aiconfig.Fast, Meta: aiconfig.Fast,
	ProductDescription: aiconfig.Balanced, Content: aiconfig.Balanced, BulkContent: aiconfig.Balanced,
	SEOAudit: aiconfig.Balanced, ThemeSettings: aiconfig.Balanced,
	CustomSection: aiconfig.Deep, Redesign: aiconfig.Deep,
}

// Route picks the tier, model, parameters and budget for job.
func Route(cfg *aiconfig.Config, job Job, plan string, h History) Decision {
	_ = plan // credit caps by plan are enforced by metering before a job starts
	tier, reason := defaults[job.Task], "task "+job.Task
	if tier == "" {
		tier, reason = aiconfig.Balanced, "unknown task"
	}
	if job.Complexity == "high" && tier == aiconfig.Fast {
		tier, reason = aiconfig.Balanced, "high complexity"
	}
	batch := false
	if job.Items > cfg.BulkBatchThreshold {
		tier, reason = max(tier, aiconfig.Balanced), "bulk: "+strconv.Itoa(job.Items)+" items"
		batch = job.Async
	}

	switch {
	case h.Rewrite:
		tier, reason = max(tier, aiconfig.Balanced), "arabic rewrite"
	case h.Current != "" && h.ValidationFailures >= cfg.ValidationFailuresBeforeEscalation && h.Escalations < cfg.MaxEscalationsPerStep && h.Current.Up() != "":
		tier, reason = h.Current.Up(), "escalated: validation failed "+strconv.Itoa(h.ValidationFailures)+" times"
	case h.Current != "":
		tier = h.Current
		if h.PlanDone && tier == aiconfig.Deep && job.Task != CustomSection {
			tier, reason = aiconfig.Balanced, "de-escalated: plan done, steps are mechanical"
		}
	}

	if slices.Contains(h.Unavailable, tier) {
		if job.Task == CustomSection || job.Task == Redesign && tier == aiconfig.Deep {
			return Decision{Tier: tier, Queue: true, Reason: "deep tier unavailable; never downgraded for new code"}
		}
		next := ""
		for _, t := range cfg.FallbackOrder {
			if t != tier && !slices.Contains(h.Unavailable, t) {
				next = string(t)
				break
			}
		}
		if next == "" {
			return Decision{Tier: tier, Queue: true, Reason: "no tier available"}
		}
		reason = "fallback from " + string(tier) + ": " + reason
		tier = aiconfig.Tier(next)
	}

	tc := cfg.Tiers[tier]
	budgetKey := job.Task
	if job.Task == ProductDescription && job.Items > 1 {
		budgetKey = BulkContent
	}
	return Decision{Tier: tier, Model: tc.Model, MaxTokens: tc.MaxTokens, Effort: tc.Effort, Thinking: tc.Thinking,
		Budget: cfg.Budget(budgetKey), Batch: batch, Reason: reason}
}

func max(a, b aiconfig.Tier) aiconfig.Tier {
	if slices.Index(aiconfig.Order, a) >= slices.Index(aiconfig.Order, b) {
		return a
	}
	return b
}

// ---------- classification ----------

var (
	reArabic = regexp.MustCompile(`\p{Arabic}`)
	reNumber = regexp.MustCompile(`\b(\d{1,5})\b`)
	rules    = []struct {
		task string
		re   *regexp.Regexp
	}{
		{CustomSection, regexp.MustCompile(`(?i)\b(new|custom)\s+(section|block)\b|قسم\s+(جديد|مخصص)|سكشن\s+جديد`)},
		{Redesign, regexp.MustCompile(`(?i)\bredesign|\b(whole|entire|all)\s+(store|site|theme|pages)\b|إعادة\s+تصميم`)},
		{SEOAudit, regexp.MustCompile(`(?i)\bseo\b.*\b(audit|fix|check|improve)|\b(audit|fix|check|improve)\b.*\bseo\b|تحسين\s+محركات\s+البحث|السيو`)},
		{AltText, regexp.MustCompile(`(?i)\balt[\s-]?text|النص\s+البديل`)},
		{Meta, regexp.MustCompile(`(?i)\bmeta\s+(title|description)|العنوان\s+التعريفي|الوصف\s+التعريفي`)},
		{ProductDescription, regexp.MustCompile(`(?i)\bdescriptions?\b|\brewrite\b|\bcopy\b|وصف|أوصاف`)},
		{ThemeSettings, regexp.MustCompile(`(?i)\b(colou?rs?|fonts?|hero|banner|section|spacing|darker|lighter|luxur|layout|header|footer|announcement)|لون|ألوان|خط|البانر|قسم|الهيدر|الفوتر`)},
		{ShortAnswer, regexp.MustCompile(`(?i)^\s*(how|what|why|where|can i|do i|is there)\b|^\s*(كيف|ما|لماذا|أين|هل)\b|\?\s*$|؟\s*$`)},
	}
	bulkWords = regexp.MustCompile(`(?i)\b(all|every|each)\b.*\b(products?|collections?|pages?|items?)\b|\bmissing\b|جميع|كل\s+المنتجات`)
)

// Classify applies the rules. ok is false when they can't tell; the caller
// then asks the fast tier (ClassifySchema) and passes its answer to Route.
func Classify(text string, items int) (Job, bool) {
	j := Job{Complexity: "medium", Items: max1(items), Language: "en"}
	if reArabic.MatchString(text) {
		j.Language = "ar"
	}
	if items == 0 {
		if m := reNumber.FindStringSubmatch(text); m != nil {
			if n, _ := strconv.Atoi(m[1]); n > 1 && n <= 10000 {
				j.Items = n
			}
		}
	}
	for _, r := range rules {
		if r.re.MatchString(text) {
			j.Task = r.task
			break
		}
	}
	if j.Task == "" {
		return j, false
	}
	if bulkWords.MatchString(text) && (j.Task == ProductDescription || j.Task == Meta || j.Task == AltText) {
		j.Task, j.Async = BulkContent, true
		if j.Items < 2 {
			j.Items = 2 // at least "several"; the job counts the real items with tools
		}
	}
	if j.Task == ProductDescription && j.Items > 20 {
		j.Task, j.Async = BulkContent, true
	}
	switch j.Task {
	case AltText, Meta, ShortAnswer:
		if j.Items <= 1 {
			j.Complexity = "low"
		}
	case CustomSection, Redesign:
		j.Complexity = "high"
	}
	j.Vision = j.Task == AltText
	return j, true
}

func max1(n int) int {
	if n < 1 {
		return 1
	}
	return n
}

// ClassifySchema is the JSON schema the fast tier answers with when the
// rules can't classify a request.
func ClassifySchema() map[string]any {
	return map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"task_type", "complexity", "est_items", "needs_vision", "language"},
		"properties": map[string]any{
			"task_type":    map[string]any{"type": "string", "enum": Tasks},
			"complexity":   map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
			"est_items":    map[string]any{"type": "integer"},
			"needs_vision": map[string]any{"type": "boolean"},
			"language":     map[string]any{"type": "string", "enum": []string{"en", "ar"}},
		},
	}
}

// Valid reports whether a model-produced job can be routed as is.
func (j Job) Valid() bool {
	return slices.Contains(Tasks, j.Task) && slices.Contains([]string{"low", "medium", "high"}, j.Complexity) &&
		(j.Language == "en" || j.Language == "ar") && j.Items >= 0 && !strings.ContainsAny(j.Task, " ")
}

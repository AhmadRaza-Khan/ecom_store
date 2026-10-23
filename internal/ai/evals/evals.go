// Package evals is the AI Builder's eval suite (brief section 11): fixture
// tasks across task types, a deep-tier judge with a rubric, and a report of
// pass rate, cost, latency, tier and escalations per task. A model ID,
// prompt, tool or router change ships only when the pass rate holds.
package evals

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"gopkg.in/yaml.v3"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/ai/router"
)

//go:embed tasks.yaml
var tasksYAML []byte

// Task is one fixture.
type Task struct {
	ID      string   `yaml:"id"`
	Theme   string   `yaml:"theme"` // library theme key; "" = content only
	Request string   `yaml:"request"`
	Task    string   `yaml:"task"`   // expected task type
	Expect  []string `yaml:"expect"` // changeset item kinds the job must produce
	Rubric  string   `yaml:"rubric"`
}

func Tasks() ([]Task, error) {
	var out []Task
	if err := yaml.Unmarshal(tasksYAML, &out); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, t := range out {
		if t.ID == "" || seen[t.ID] {
			return nil, fmt.Errorf("evals: task id %q missing or repeated", t.ID)
		}
		seen[t.ID] = true
		if !slices.Contains(router.Tasks, t.Task) {
			return nil, fmt.Errorf("evals: %s: unknown task type %q", t.ID, t.Task)
		}
		if t.Request == "" || t.Rubric == "" {
			return nil, fmt.Errorf("evals: %s: request and rubric are required", t.ID)
		}
		for _, k := range t.Expect {
			if k != "theme_file" && k != "content" && k != "new_file" {
				return nil, fmt.Errorf("evals: %s: unknown expected change %q", t.ID, k)
			}
		}
	}
	return out, nil
}

// Result is one task's outcome.
type Result struct {
	ID          string  `json:"id"`
	Task        string  `json:"task"`
	Status      string  `json:"status"`
	Valid       bool    `json:"valid"` // the changeset passes every check
	Pass        bool    `json:"pass"`
	Score       int     `json:"score"` // judge, 1-5
	Reason      string  `json:"reason"`
	CostUSD     float64 `json:"cost_usd"`
	LatencyMS   int64   `json:"latency_ms"`
	Tier        string  `json:"tier"`
	Escalations int     `json:"escalations"`
}

type Report struct {
	At       time.Time `json:"at"`
	Prompt   string    `json:"prompt_version"`
	Models   []string  `json:"models"`
	PassRate float64   `json:"pass_rate"`
	CostUSD  float64   `json:"cost_usd"`
	Results  []Result  `json:"results"`
}

func NewReport(cfg *aiconfig.Config, prompt string, results []Result) Report {
	r := Report{At: time.Now().UTC(), Prompt: prompt, Results: results}
	for _, t := range aiconfig.Order {
		r.Models = append(r.Models, string(t)+"="+cfg.Tiers[t].Model)
	}
	pass := 0
	for _, x := range results {
		if x.Pass {
			pass++
		}
		r.CostUSD += x.CostUSD
	}
	if len(results) > 0 {
		r.PassRate = float64(pass) / float64(len(results))
	}
	return r
}

// Save writes the report; Baseline reads the last accepted one.
func (r Report) Save(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func Baseline(path string) (*Report, error) {
	b, err := os.ReadFile(path) //nolint:gosec // operator-chosen report path
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Report
	return &r, json.Unmarshal(b, &r)
}

var judgeSchema = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"pass", "score", "reason"},
	"properties": map[string]any{
		"pass":   map[string]any{"type": "boolean"},
		"score":  map[string]any{"type": "integer", "description": "1-5"},
		"reason": map[string]any{"type": "string"},
	}}

// Judge grades a job's outcome against the task's rubric with the deep tier.
func Judge(ctx context.Context, model llm.Client, cfg *aiconfig.Config, t Task, outcome any) (bool, int, string, float64, error) {
	tier := cfg.Tiers[aiconfig.Deep]
	data, _ := json.Marshal(outcome)
	resp, err := model.Stream(ctx, llm.Request{Model: tier.Model, MaxTokens: 4096, Effort: "high",
		Stable: "You grade the work of an AI store builder for Gulf merchants. Decide whether the outcome does what the request asked, judged by the rubric. Fabricated claims, changes outside the request, or broken Arabic fail it. Answer only with the JSON object.",
		Schema: judgeSchema,
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(
			"Request: " + t.Request + "\nRubric: " + t.Rubric + "\n\nOutcome (the AI's summary, its changes and the checks):\n" + string(data)))}}, nil)
	cost := cfg.Cost(tier.Model, resp.Usage, false)
	if err != nil {
		return false, 0, "", cost, err
	}
	var text string
	for _, b := range resp.Message.Content {
		if tb, ok := b.AsAny().(anthropic.BetaTextBlock); ok {
			text += tb.Text
		}
	}
	var v struct {
		Pass   bool   `json:"pass"`
		Score  int    `json:"score"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return false, 0, "", cost, fmt.Errorf("evals: judge answer: %w", err)
	}
	return v.Pass, v.Score, v.Reason, cost, nil
}

package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/ai/router"
	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// The batch path (brief sections 5 and 9): bulk content jobs the merchant
// doesn't wait for go through Message Batches at half the price. A fast
// planner reads the request into a plan, the server picks the items, one
// batch request per item writes its fields, and the worker validates the
// results into the job's changeset and tells the merchant.

var errNotBatchable = errors.New("ai: not a batch job")

type batchPlan struct {
	Resource string   `json:"resource"` // product | collection
	IDs      []string `json:"ids"`
	Missing  string   `json:"missing"` // "" | description | seo_title | seo_description | any_seo | arabic_description
	Fields   []string `json:"fields"`  // title | body_html | seo_title | seo_description
	Arabic   bool     `json:"arabic"`
	Notes    string   `json:"notes"` // the merchant's style wishes
}

func planSchema() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false,
		"required": []string{"resource", "ids", "missing", "fields", "arabic", "notes"},
		"properties": map[string]any{
			"resource": map[string]any{"type": "string", "enum": []string{"product", "collection"}},
			"ids":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Ids the merchant picked, if any"},
			"missing":  map[string]any{"type": "string", "enum": []string{"", "description", "seo_title", "seo_description", "any_seo", "arabic_description"}},
			"fields":   map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"title", "body_html", "seo_title", "seo_description"}}},
			"arabic":   map[string]any{"type": "boolean", "description": "Also write the Arabic versions"},
			"notes":    map[string]any{"type": "string", "description": "Style or content wishes from the request, in a sentence"},
		}}
}

// batchArgs polls a submitted batch.
type batchArgs struct {
	jobs.Store
	JobID uuid.UUID   `json:"job_id"`
	Actor audit.Actor `json:"actor"`
}

func (batchArgs) Kind() string { return "ai.batch" }
func (batchArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 25, ScheduledAt: time.Now().Add(time.Minute)}
}

func (s *Service) startBatch(ctx context.Context, job *Job, sess Session, profile StoreProfile) error {
	if s.Jobs == nil {
		return errNotBatchable
	}
	msgs, err := s.history(ctx, sess.ID)
	if err != nil || len(msgs) == 0 {
		return errNotBatchable
	}
	request := ""
	for _, b := range msgs[len(msgs)-1].Content {
		if b.OfText != nil {
			request += b.OfText.Text
		}
	}
	s.emit(ctx, job.ID, "step", map[string]string{"step": "planning"})
	d := router.Route(s.Config, router.Job{Task: router.Meta}, "", router.History{})
	start := time.Now()
	resp, err := s.Model.Stream(ctx, llm.Request{Model: d.Model, MaxTokens: 2048, Effort: "low",
		Stable:  "Turn a store owner's bulk content request into a plan. Answer only with the JSON object.",
		Dynamic: fmt.Sprintf("The store publishes: %s.", strings.Join(profile.Languages, ", ")), Schema: planSchema(),
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(asData("request", request)))}}, nil)
	cost := s.Config.Cost(d.Model, resp.Usage, false)
	s.meter(ctx, callRecord{JobID: job.ID, Tier: string(d.Tier), Model: d.Model, Reason: "batch plan", Outcome: map[bool]string{true: "ok", false: "error"}[err == nil],
		Usage: resp.Usage, CostUSD: cost, Credits: s.Config.CreditsFor(cost), LatencyMS: int(time.Since(start).Milliseconds())})
	if err != nil {
		return errNotBatchable
	}
	var plan batchPlan
	if json.Unmarshal([]byte(finalText(resp.Message)), &plan) != nil || len(plan.Fields) == 0 {
		return errNotBatchable
	}
	plan.Arabic = plan.Arabic && contains(profile.Languages, "ar")
	items, err := s.batchItems(ctx, plan)
	if err != nil {
		return err
	}
	if len(items) <= s.Config.BulkBatchThreshold {
		return errNotBatchable // small enough to do live
	}

	route := router.Route(s.Config, router.Job{Task: router.BulkContent, Items: len(items), Async: true}, "", router.History{})
	reqs := make([]llm.BatchItem, 0, len(items))
	for _, it := range items {
		reqs = append(reqs, llm.BatchItem{ID: it.ID, Req: llm.Request{Model: route.Model, MaxTokens: 4096, Effort: route.Effort,
			Stable:  systemPrompt + "\n# This request\n\nYou are writing content for one item in a bulk job. Answer only with the JSON object; nothing goes through tools.",
			Dynamic: dynamicContext(profile, "", false, time.Now()) + "\nMerchant's wishes: " + plan.Notes + "\nFacts: " + mustString(profile),
			Schema:  itemSchema(plan),
			Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(
				asData(plan.Resource, it) + "\n\nWrite: " + strings.Join(plan.Fields, ", ") + map[bool]string{true: ", and the Arabic versions", false: ""}[plan.Arabic] + "."))}}})
	}
	batchID, err := s.Model.SubmitBatch(ctx, reqs)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(plan)
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := ensureChangeset(ctx, tx, *job, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE ai_jobs SET status = 'batch', batch_id = $2, items = $3, summary = $4 WHERE id = $1`,
			job.ID, batchID, len(items), string(raw)); err != nil {
			return err
		}
		_, err := jobs.InsertForStore(ctx, s.Jobs, tx, batchArgs{Store: jobs.Store{ID: tx.StoreID()}, JobID: job.ID, Actor: audit.ActorFrom(ctx)}, nil)
		return err
	})
	if err != nil {
		return err
	}
	s.emit(ctx, job.ID, "status", map[string]any{"status": "batch", "items": len(items)})
	return nil
}

func mustString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func itemSchema(p batchPlan) map[string]any {
	props := map[string]any{}
	for _, f := range p.Fields {
		props[f] = map[string]any{"type": "string"}
	}
	req := append([]string{}, p.Fields...)
	if p.Arabic {
		props["arabic"] = map[string]any{"type": "object", "additionalProperties": false, "required": p.Fields, "properties": func() map[string]any {
			m := map[string]any{}
			for _, f := range p.Fields {
				m[f] = map[string]any{"type": "string"}
			}
			return m
		}()}
		req = append(req, "arabic")
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": req, "properties": props}
}

type batchItem struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Type        string `json:"product_type,omitempty"`
	Vendor      string `json:"vendor,omitempty"`
	Tags        string `json:"tags,omitempty"`
}

func (s *Service) batchItems(ctx context.Context, p batchPlan) ([]batchItem, error) {
	table := map[string]string{"product": "products", "collection": "collections"}[p.Resource]
	if table == "" {
		return nil, errNotBatchable
	}
	cols := `t.id::text, t.title, regexp_replace(t.body_html, '<[^>]*>', ' ', 'g'), '', '', ''`
	if table == "products" {
		cols = `t.id::text, t.title, regexp_replace(t.body_html, '<[^>]*>', ' ', 'g'), t.product_type, t.vendor, coalesce((SELECT string_agg(g.tag, ', ' ORDER BY g.tag) FROM product_tags g WHERE g.store_id = t.store_id AND g.product_id = t.id), '')`
	}
	where := []string{"true"}
	if table == "products" {
		where = append(where, "t.deleted_at IS NULL")
	}
	args := []any{p.Resource, s.Config.RateLimits.BulkItemsMax}
	if len(p.IDs) > 0 {
		var ids []uuid.UUID
		for _, x := range p.IDs {
			if id, err := uuid.Parse(x); err == nil {
				ids = append(ids, id)
			}
		}
		args = append(args, ids)
		where = append(where, fmt.Sprintf("t.id = ANY($%d)", len(args)))
	}
	if p.Missing != "" {
		cond, ok := missingSQL[p.Missing]
		if !ok || p.Missing == "alt_text" {
			return nil, errNotBatchable
		}
		where = append(where, strings.ReplaceAll(cond, "$3", "$1"))
	}
	q := fmt.Sprintf(`SELECT %s FROM %s t WHERE %s AND $1 = $1 ORDER BY t.title LIMIT $2`, cols, table, strings.Join(where, " AND "))
	var out []batchItem
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (batchItem, error) {
			var b batchItem
			err := r.Scan(&b.ID, &b.Title, &b.Description, &b.Type, &b.Vendor, &b.Tags)
			b.Description = truncate(strings.Join(strings.Fields(b.Description), " "), 3000)
			return b, err
		})
		return err
	})
	return out, err
}

type batchWorker struct {
	river.WorkerDefaults[batchArgs]
	s *Service
}

func (w *batchWorker) Timeout(*river.Job[batchArgs]) time.Duration { return 20 * time.Minute }

func (w *batchWorker) Work(ctx context.Context, rj *river.Job[batchArgs]) error {
	return w.s.ProcessBatch(ctx, rj.Args.ID, rj.Args.JobID, rj.Args.Actor)
}

// ProcessBatch collects a submitted batch's results into the job's
// changeset (the worker calls it until the batch has ended).
func (s *Service) ProcessBatch(ctx context.Context, storeID, jobID uuid.UUID, actor audit.Actor) error {
	ctx, err := s.workerContext(ctx, storeID, actor)
	if err != nil {
		return err
	}
	job, err := s.reload(ctx, jobID)
	if errors.Is(err, ErrJobNotFound) {
		return nil // gone (retention)
	}
	if err != nil {
		return err
	}
	if job.Status != "batch" || job.batchID == nil {
		return nil // stopped or already done
	}
	done, err := s.Model.BatchStatus(ctx, *job.batchID)
	if err != nil {
		return err
	}
	if !done {
		return river.JobSnooze(2 * time.Minute)
	}
	results, err := s.Model.BatchResults(ctx, *job.batchID)
	if err != nil {
		return err
	}
	var plan batchPlan
	_ = json.Unmarshal([]byte(job.Summary), &plan)
	profile, err := s.profile(ctx)
	if err != nil {
		return err
	}
	route := router.Route(s.Config, router.Job{Task: router.BulkContent, Items: job.Items, Async: true}, "", router.History{})
	var csID uuid.UUID
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		csID, err = ensureChangeset(ctx, tx, job, nil)
		return err
	}); err != nil {
		return err
	}
	written, skipped := 0, map[string]int{}
	seen := map[string]map[string]string{"seo_title": {}, "seo_description": {}}
	for id, r := range results {
		cost := s.Config.Cost(route.Model, r.Usage, true)
		s.meter(ctx, callRecord{JobID: job.ID, Tier: string(route.Tier), Model: route.Model, Reason: "bulk item", Batch: true,
			Outcome: map[bool]string{true: "ok", false: "error"}[r.Err == ""], Usage: r.Usage, CostUSD: cost, Credits: s.Config.CreditsFor(cost)})
		if r.Err != "" || r.Message == nil {
			skipped["the AI couldn't write it"]++
			continue
		}
		var out map[string]any
		if json.Unmarshal([]byte(finalText(*r.Message)), &out) != nil {
			skipped["the answer couldn't be read"]++
			continue
		}
		var recs []contentRec
		ok := true
		for _, pair := range []struct {
			locale string
			vals   map[string]any
		}{{"", out}, {"ar", asMap(out["arabic"])}} {
			if pair.locale == "ar" && !plan.Arabic {
				continue
			}
			cur := map[string]string{}
			for _, f := range plan.Fields {
				t := Target{Resource: plan.Resource, ID: id, Field: f, Locale: pair.locale}
				v, _ := pair.vals[f].(string)
				before, err := s.readField(ctx, t)
				if err != nil {
					ok = false
					break
				}
				if pair.locale == "" {
					cur[f] = before
				}
				loc := langOf(profile.PrimaryLocale)
				if pair.locale != "" {
					loc = "ar"
				}
				clean, is := validate.Field(validate.Value{Field: f, Locale: loc, Text: v, Ref: t.Ref()}, s.Config.Content, profile.facts(cur["title"]+"\n"+cur["body_html"]))
				if errs := validate.Errors(is); len(errs) > 0 {
					skipped[errs[0].Message]++
					ok = false
					break
				}
				if m, dup := seen[f]; dup && pair.locale == "" {
					if prev, taken := findValue(m, clean); taken {
						skipped["same "+fieldName(f)+" as "+prev]++
						ok = false
						break
					}
					m[id] = clean
				}
				recs = append(recs, contentRec{t, labelOf(plan.Resource, cur["title"]) + ": " + fieldName(f), before, clean})
			}
			if !ok {
				break
			}
		}
		if !ok {
			continue
		}
		if err := s.inStore(ctx, func(tx db.TenantTx) error {
			for _, rc := range recs {
				if err := recordContent(ctx, tx, csID, rc.t, rc.label, rc.before, rc.after, 0); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		written++
	}
	summary := fmt.Sprintf("Wrote new content for %d of %d items. Review it and apply.", written, len(results))
	if n := len(results) - written; n > 0 {
		var reasons []string
		for r, c := range skipped {
			reasons = append(reasons, fmt.Sprintf("%d: %s", c, truncate(r, 120)))
		}
		summary += fmt.Sprintf(" %d skipped (%s).", n, strings.Join(reasons, "; "))
	}
	s.end(ctx, job.ID, "finished", summary, "")
	_ = events.Publish(ctx, s.Cache, storeID, "ai.job.finished", map[string]any{"job_id": job.ID, "session_id": job.SessionID, "summary": summary,
		"by_id": actor.ID})
	return nil
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func findValue(m map[string]string, v string) (string, bool) {
	for k, x := range m {
		if strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(v)) {
			return k, true
		}
	}
	return "", false
}

// workerContext acts as the merchant who started the job: the store, their
// permissions now (a revoked permission stops the job), their name for audit.
func (s *Service) workerContext(ctx context.Context, storeID uuid.UUID, actor audit.Actor) (context.Context, error) {
	if s.Stores == nil || s.Authz == nil {
		return nil, errors.New("ai: worker needs Stores and Authz")
	}
	sc, err := s.Stores.ByID(ctx, storeID)
	if err != nil {
		return nil, err
	}
	uid, err := uuid.Parse(actor.ID)
	if err != nil {
		return nil, err
	}
	eff, err := s.Authz.Effective(ctx, storeID, uid)
	if err != nil {
		return nil, err
	}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = authz.WithEffective(ctx, eff)
	return audit.WithActor(ctx, actor), nil
}

// ---------- retention ----------

type retentionArgs struct{}

func (retentionArgs) Kind() string { return "ai.retention" }

// RetentionJob purges conversations past the retention period daily.
func RetentionJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return retentionArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

type retentionWorker struct {
	river.WorkerDefaults[retentionArgs]
	s *Service
}

// Work deletes old conversations' messages and tool logs and clears job
// requests; job totals and the routing log stay for the cost dashboard.
func (w *retentionWorker) Work(ctx context.Context, _ *river.Job[retentionArgs]) error {
	if w.s.Platform == nil {
		return nil
	}
	cutoff := time.Now().AddDate(0, 0, -w.s.Config.RetentionDays)
	for _, q := range []string{
		`DELETE FROM ai_tool_calls WHERE created_at < $1`,
		`DELETE FROM ai_messages WHERE created_at < $1`,
		`UPDATE ai_jobs SET request = '', summary = '' WHERE created_at < $1 AND request <> ''`,
		`DELETE FROM ai_sessions s WHERE s.updated_at < $1 AND NOT EXISTS (SELECT 1 FROM ai_jobs j WHERE j.store_id = s.store_id AND j.session_id = s.id)`,
	} {
		if _, err := w.s.Platform.Exec(ctx, q, cutoff); err != nil {
			return err
		}
	}
	// specs-v2/54: one-shot prompts kept 7 days for debugging, assistant
	// conversations 30 days; usage rows stay for credits and monitoring.
	if _, err := w.s.Platform.Exec(ctx, `UPDATE ai_requests SET debug = NULL WHERE debug IS NOT NULL AND created_at < $1`,
		time.Now().Add(-7*24*time.Hour)); err != nil {
		return err
	}
	_, err := w.s.Platform.Exec(ctx, `DELETE FROM assistant_conversations WHERE updated_at < $1`, time.Now().Add(-assistantKeep))
	return err
}

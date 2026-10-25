package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/ai/router"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// The agent loop (brief section 3): classify, route, stream, run tools,
// validate, escalate or fall back, meter, and stop on finish, a question,
// the budget, a refusal or the merchant's Stop.

const historyTurns = 60

// SendInput is a merchant message in a conversation.
type SendInput struct {
	Text       string      `json:"text"`
	ProductIDs []uuid.UUID `json:"product_ids,omitempty"` // picked on the product list (bulk entry point)
	Confirm    bool        `json:"confirm"`               // the merchant accepted the estimate
}

// SendResult is the started job, or the estimate to confirm first.
type SendResult struct {
	Job      *Job      `json:"job,omitempty"`
	Estimate *Estimate `json:"estimate,omitempty"`
}

// Send starts (or resumes) a job for a merchant message.
func (s *Service) Send(ctx context.Context, sessionID uuid.UUID, in SendInput, ip string) (SendResult, error) {
	if !s.Enabled(ctx) {
		return SendResult{}, ErrAIOff
	}
	actor := audit.ActorFrom(ctx)
	text := strings.TrimSpace(in.Text)
	if text == "" || utf8.RuneCountInString(text) > 8000 {
		return SendResult{}, errs.Invalid("ai_bad_message", "Write a request of up to 8,000 characters.")
	}
	if len(in.ProductIDs) > s.Config.RateLimits.BulkItemsMax {
		return SendResult{}, errs.Invalid("ai_too_many_items", fmt.Sprintf("Pick at most %d products at once.", s.Config.RateLimits.BulkItemsMax))
	}
	if err := s.rateLimit(ctx, actor.ID, ip); err != nil {
		return SendResult{}, err
	}
	credits, err := s.Credits(ctx)
	if err != nil {
		return SendResult{}, err
	}
	if err := credits.err(); err != nil {
		return SendResult{}, err
	}
	spec, known := router.Classify(text, len(in.ProductIDs))
	if !known {
		spec.Task = ""
	}
	if len(in.ProductIDs) > 0 && (spec.Task == "" || spec.Task == router.ProductDescription || spec.Task == router.Meta || spec.Task == router.AltText) {
		spec.Items = len(in.ProductIDs)
		if spec.Items > s.Config.BulkBatchThreshold {
			spec.Task, spec.Async = router.BulkContent, true
		}
	}
	if spec.Task != "" {
		est := s.estimate(spec)
		if est.Confirm && est.Credits > credits.spendable() {
			est.Credits = credits.spendable() // the job stops there and keeps its draft
		}
		if est.Confirm && !in.Confirm {
			err := s.inStore(ctx, func(tx db.TenantTx) error {
				return audit.Write(ctx, tx, audit.Entry{Action: "ai.job.estimated", ResourceType: "ai_session", ResourceID: sessionID.String(),
					Metadata: map[string]any{"task_type": est.Task, "items": est.Items, "credits": est.Credits}})
			})
			return SendResult{Estimate: &est}, err
		}
	}
	message := text
	if len(in.ProductIDs) > 0 {
		idsText := make([]string, len(in.ProductIDs))
		for i, id := range in.ProductIDs {
			idsText[i] = id.String()
		}
		message += "\n\nThe merchant picked these products (ids): " + strings.Join(idsText, ", ")
	}

	var job Job
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		sess, err := getSession(ctx, tx, sessionID, actor.ID, true)
		if err != nil {
			return err
		}
		running, err := runningJob(ctx, tx)
		if err != nil {
			return err
		}
		if running != nil {
			if running.Status == "waiting" && running.SessionID == sess.ID {
				job = *running // the answer to the AI's question: the same job goes on
				if _, err := tx.Exec(ctx, `UPDATE ai_jobs SET status = 'running' WHERE id = $1`, job.ID); err != nil {
					return err
				}
				job.Status = "running"
				return appendMessages(ctx, tx, sess.ID, &job.ID, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(message)))
			}
			return ErrJobRunning
		}
		job = Job{ID: ids.New(), SessionID: sess.ID, Request: text, Task: spec.Task, Items: spec.Items, Status: "running", createdBy: actor.ID}
		if _, err := tx.Exec(ctx, `INSERT INTO ai_jobs (store_id, id, session_id, request, task_type, complexity, items, status, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'running', $8)`, tx.StoreID(), job.ID, sess.ID, text, spec.Task, spec.Complexity, spec.Items, actor.ID); err != nil {
			if strings.Contains(err.Error(), "ai_jobs_one_running_idx") {
				return ErrJobRunning
			}
			return err
		}
		if sess.Title == "" {
			if _, err := tx.Exec(ctx, `UPDATE ai_sessions SET title = $2 WHERE id = $1`, sess.ID, truncate(text, 80)); err != nil {
				return err
			}
		}
		if err := appendMessages(ctx, tx, sess.ID, &job.ID, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(message))); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "ai.job.started", ResourceType: "ai_job", ResourceID: job.ID.String(),
			Metadata: map[string]any{"task_type": spec.Task, "items": spec.Items}})
	})
	if err != nil {
		return SendResult{}, err
	}
	if job.Request != text { // an answer to the AI's question: the job keeps its kind
		spec = router.Job{Task: job.Task, Complexity: "medium", Items: max(job.Items, 1), Language: spec.Language}
	}
	s.launch(ctx, job.ID, spec)
	return SendResult{Job: &job}, nil
}

// launch runs the job in the background with the request's identity
// (store, user, permissions) but not its cancellation.
func (s *Service) launch(ctx context.Context, jobID uuid.UUID, spec router.Job) {
	jctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.running.Store(jobID, cancel)
	go func() {
		defer s.running.Delete(jobID)
		defer cancel()
		s.run(jctx, jobID, spec)
	}()
}

// Stop cancels a running job; its changes so far stay in the draft.
func (s *Service) Stop(ctx context.Context, jobID uuid.UUID) error {
	return s.inStore(ctx, func(tx db.TenantTx) error {
		j, err := getJob(ctx, tx, jobID, true)
		if err != nil {
			return err
		}
		if _, err := getSession(ctx, tx, j.SessionID, audit.ActorFrom(ctx).ID, false); err != nil {
			return err
		}
		if j.Status == "waiting" || j.Status == "queued" || j.Status == "batch" {
			if err := setJobStatus(ctx, tx, jobID, "cancelled", "", ""); err != nil {
				return err
			}
			s.emit(ctx, jobID, "status", map[string]any{"status": "cancelled"})
		}
		s.requestCancel(ctx, jobID)
		return audit.Write(ctx, tx, audit.Entry{Action: "ai.job.stopped", ResourceType: "ai_job", ResourceID: jobID.String()})
	})
}

// textBuffer batches streamed text into a few events a second.
type textBuffer struct {
	mu   sync.Mutex
	s    *Service
	ctx  context.Context
	job  uuid.UUID
	kind string
	buf  strings.Builder
	last time.Time
}

func (b *textBuffer) add(t string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.WriteString(t)
	if time.Since(b.last) > 150*time.Millisecond || b.buf.Len() > 400 {
		b.flushLocked()
	}
}

func (b *textBuffer) flush() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushLocked()
}

func (b *textBuffer) flushLocked() {
	if b.buf.Len() == 0 {
		return
	}
	b.s.emit(b.ctx, b.job, b.kind, map[string]string{"delta": b.buf.String()})
	b.buf.Reset()
	b.last = time.Now()
}

// run is the job's agent loop.
func (s *Service) run(ctx context.Context, jobID uuid.UUID, spec router.Job) {
	store := current(ctx).ID
	defer func() {
		if r := recover(); r != nil {
			s.Log.ErrorContext(ctx, "ai: job panicked", "job", jobID, "panic", r)
			s.end(ctx, jobID, "failed", "", "Something went wrong on our side. Your changes so far are in the draft.")
		}
	}()
	var job Job
	var sess Session
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if job, err = getJob(ctx, tx, jobID, false); err != nil {
			return err
		}
		sess, err = getSession(ctx, tx, job.SessionID, job.createdBy, false)
		return err
	}); err != nil {
		s.end(ctx, jobID, "failed", "", "The conversation couldn't be loaded.")
		return
	}
	profile, err := s.profile(ctx)
	if err != nil {
		s.end(ctx, jobID, "failed", "", "The store's settings couldn't be read.")
		return
	}
	plan := s.planKey(ctx)

	if spec.Task == "" {
		s.emit(ctx, jobID, "step", map[string]string{"step": "understanding"})
		spec = s.classifyWithModel(ctx, &job, plan)
		_ = s.inStore(ctx, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE ai_jobs SET task_type = $2, complexity = $3, items = $4 WHERE id = $1`, jobID, spec.Task, spec.Complexity, spec.Items)
			return err
		})
	}
	if spec.Task == router.BulkContent && spec.Async { // the real item count decides (startBatch)
		if err := s.startBatch(ctx, &job, sess, profile, spec); err == nil {
			return
		} else if !errors.Is(err, errNotBatchable) {
			s.Log.ErrorContext(ctx, "ai: batch start failed", "job", jobID, "error", err)
			s.end(ctx, jobID, "failed", "", toolMessage(err))
			return
		}
		// not a shape the batch path handles: the agent loop does it live
	}

	tc := &toolCtx{s: s, ctx: ctx, job: &job, themeID: sess.ThemeID, profile: profile, canCode: authz.Require(ctx, authz.ThemesEditCode) == nil}
	contract, themeName := "", ""
	if sess.ThemeID != nil {
		c, st, err := s.contract(ctx, *sess.ThemeID)
		if err != nil {
			s.end(ctx, jobID, "failed", "", "The theme couldn't be read: "+toolMessage(err))
			return
		}
		contract, themeName = c, st.Theme.Name
	}
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		tc.csID, err = ensureChangeset(ctx, tx, job, sess.ThemeID)
		return err
	}); err != nil {
		s.end(ctx, jobID, "failed", "", "The job couldn't start.")
		return
	}
	tools, defs := toolsFor(spec.Task, sess.ThemeID != nil, tc.canCode)
	allowed := map[string]bool{}
	for _, t := range tools {
		allowed[t.def.Name] = true
	}
	stable := stablePrefix(contract)
	dynamic := dynamicContext(profile, themeName, tc.canCode, time.Now())
	budget := router.Route(s.Config, spec, plan, router.History{}).Budget
	s.emit(ctx, jobID, "status", map[string]any{"status": "running", "changeset_id": tc.csID})

	hist := router.History{}
	reviewed, queued := false, 0
	for {
		// Stop conditions before every model call.
		if ctx.Err() != nil || s.cancelRequested(ctx, store, jobID) {
			s.end(context.WithoutCancel(ctx), jobID, "cancelled", "", "")
			return
		}
		if job, err = s.reload(ctx, jobID); err != nil {
			s.end(ctx, jobID, "failed", "", "The job couldn't be read.")
			return
		}
		if job.turns >= budget.MaxTurns || job.costUSD >= budget.MaxCostUSD {
			s.end(ctx, jobID, "budget", "", "This job reached its limit. What's done so far is in the draft: review it, or ask again with a smaller request.")
			return
		}
		credits, err := s.Credits(ctx)
		if err == nil && credits.spendable() <= 0 {
			s.end(ctx, jobID, "budget", "", credits.err().Error())
			return
		}

		d := router.Route(s.Config, spec, plan, hist)
		if d.Queue {
			if queued >= 3 {
				s.end(ctx, jobID, "failed", "", "The AI is very busy right now. Your changes so far are in the draft; try again in a few minutes.")
				return
			}
			queued++
			s.emit(ctx, jobID, "status", map[string]any{"status": "queued"})
			select {
			case <-time.After(time.Duration(10*queued) * time.Second):
			case <-ctx.Done():
				continue
			}
			hist.Unavailable = nil
			continue
		}
		escalated := strings.HasPrefix(d.Reason, "escalated")
		if escalated {
			hist.Escalations++
		}
		hist.Current = d.Tier

		messages, err := s.history(ctx, sess.ID)
		if err != nil {
			s.end(ctx, jobID, "failed", "", "The conversation couldn't be loaded.")
			return
		}
		textBuf := &textBuffer{s: s, ctx: ctx, job: jobID, kind: "text"}
		thinkBuf := &textBuffer{s: s, ctx: ctx, job: jobID, kind: "thinking"}
		start := time.Now()
		resp, callErr := s.Model.Stream(ctx, llm.Request{Model: d.Model, MaxTokens: d.MaxTokens, Effort: d.Effort, ShowThinking: d.Thinking,
			Stable: stable, Dynamic: dynamic, Tools: defs, Messages: messages}, func(e llm.Event) {
			if e.Kind == "text" {
				textBuf.add(e.Text)
			} else {
				thinkBuf.add(e.Text)
			}
		})
		textBuf.flush()
		thinkBuf.flush()
		outcome := "ok"
		switch {
		case errors.Is(callErr, llm.ErrUnavailable):
			outcome = "unavailable"
		case errors.Is(callErr, llm.ErrRefused):
			outcome = "refused"
		case callErr != nil:
			outcome = "error"
		}
		cost := s.Config.Cost(d.Model, resp.Usage, false)
		s.meter(ctx, callRecord{JobID: jobID, Tier: string(d.Tier), Model: d.Model, Reason: d.Reason + " · prompt " + PromptVersion,
			Outcome: outcome, Usage: resp.Usage, CostUSD: cost, Credits: s.Config.CreditsFor(cost), LatencyMS: int(time.Since(start).Milliseconds()),
			Escalated: escalated})
		switch {
		case errors.Is(callErr, llm.ErrUnavailable):
			hist.Unavailable = append(hist.Unavailable, d.Tier)
			continue
		case errors.Is(callErr, llm.ErrRefused):
			s.end(ctx, jobID, "failed", "", "The AI can't help with that request. Try rephrasing what you'd like to change in your store.")
			return
		case ctx.Err() != nil:
			continue // cancelled mid-call: the loop top ends the job
		case callErr != nil:
			s.Log.ErrorContext(ctx, "ai: model call failed", "job", jobID, "error", callErr)
			s.end(ctx, jobID, "failed", "", "The AI couldn't finish because of an error. Your changes so far are in the draft.")
			return
		}

		// Keep the answer (the history is append-only).
		if err := s.inStore(ctx, func(tx db.TenantTx) error {
			return appendMessages(ctx, tx, sess.ID, &jobID, resp.Message.ToParam())
		}); err != nil {
			s.end(ctx, jobID, "failed", "", "The answer couldn't be saved.")
			return
		}

		// Run the tools it asked for.
		var results []anthropic.BetaContentBlockParamUnion
		tc.lastValidationFailed = false
		wrote := false
		for _, block := range resp.Message.Content {
			tu, ok := block.AsAny().(anthropic.BetaToolUseBlock)
			if !ok {
				continue
			}
			s.emit(ctx, jobID, "step", map[string]string{"tool": tu.Name})
			var text string
			var isErr bool
			if !allowed[tu.Name] {
				text, isErr = fmt.Sprintf("The tool %q isn't available in this job.", tu.Name), true
			} else {
				text, isErr = tc.call(tu.Name, json.RawMessage(tu.JSON.Input.Raw()))
				if !isErr && registry[tu.Name].kind == writeTool {
					wrote = true
				}
			}
			results = append(results, toolResult(tu.ID, text, isErr, tc.takeImages()))
		}
		if len(results) > 0 {
			if err := s.inStore(ctx, func(tx db.TenantTx) error {
				return appendMessages(ctx, tx, sess.ID, &jobID, anthropic.NewBetaUserMessage(results...))
			}); err != nil {
				s.end(ctx, jobID, "failed", "", "The job's progress couldn't be saved.")
				return
			}
			s.emit(ctx, jobID, "changeset", map[string]any{"changeset_id": tc.csID})
		}

		// Router state for the next call.
		switch {
		case tc.lastValidationFailed:
			hist.ValidationFailures++
			s.meterValidationFailure(ctx, jobID)
		case wrote:
			hist.ValidationFailures, hist.Escalations = 0, 0 // a new step
			if d.Tier == aiconfig.Deep && job.turns >= 1 {
				hist.PlanDone = true
			}
		}

		if tc.asked != "" {
			s.emit(ctx, jobID, "question", map[string]string{"question": tc.asked})
			s.end(ctx, jobID, "waiting", tc.asked, "")
			return
		}
		done := tc.finished != "" || resp.Message.StopReason != anthropic.BetaStopReasonToolUse
		if done && resp.Message.StopReason == anthropic.BetaStopReasonMaxTokens && tc.finished == "" {
			if err := s.inStore(ctx, func(tx db.TenantTx) error {
				return appendMessages(ctx, tx, sess.ID, &jobID, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("Your answer was cut off. Continue, and finish with the finish tool.")))
			}); err != nil {
				return
			}
			continue
		}
		if done {
			// A fast reviewer reads new copy once: Arabic quality and claims
			// the regexes can't see. A low score gets one rewrite.
			if !reviewed && isContentTask(spec.Task) {
				reviewed = true
				if note := s.review(ctx, &job, tc, plan); note != "" {
					hist.Rewrite = true
					tc.finished = ""
					if err := s.inStore(ctx, func(tx db.TenantTx) error {
						return appendMessages(ctx, tx, sess.ID, &jobID, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(note)))
					}); err == nil {
						continue
					}
				}
			}
			summary := tc.finished
			if summary == "" {
				summary = finalText(resp.Message)
			}
			s.end(ctx, jobID, "finished", summary, "")
			return
		}
	}
}

func isContentTask(task string) bool {
	switch task {
	case router.ProductDescription, router.Content, router.BulkContent, router.Meta, router.AltText, router.SEOAudit:
		return true
	}
	return false
}

func (tc *toolCtx) takeImages() []imageRef {
	imgs := tc.images
	tc.images = nil
	return imgs
}

// toolResult is a tool_result block, with images the model should see.
func toolResult(id, text string, isErr bool, images []imageRef) anthropic.BetaContentBlockParamUnion {
	b := anthropic.NewBetaToolResultBlock(id, text, isErr)
	for _, img := range images {
		b.OfToolResult.Content = append(b.OfToolResult.Content, anthropic.BetaToolResultBlockParamContentUnion{
			OfImage: &anthropic.BetaImageBlockParam{Source: anthropic.BetaImageBlockParamSourceUnion{OfURL: &anthropic.BetaURLImageSourceParam{URL: img.URL}}}})
	}
	return b
}

func finalText(m anthropic.BetaMessage) string {
	var b strings.Builder
	for _, block := range m.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return truncate(b.String(), 4000)
}

func (s *Service) history(ctx context.Context, sessionID uuid.UUID) ([]anthropic.BetaMessageParam, error) {
	var out []anthropic.BetaMessageParam
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = loadMessages(ctx, tx, sessionID, historyTurns)
		return err
	})
	return out, err
}

func (s *Service) reload(ctx context.Context, id uuid.UUID) (Job, error) {
	var j Job
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		j, err = getJob(ctx, tx, id, false)
		return err
	})
	return j, err
}

// meter records a model call in the routing log and the job's totals.
func (s *Service) meter(ctx context.Context, c callRecord) {
	if err := s.inStore(context.WithoutCancel(ctx), func(tx db.TenantTx) error { return recordCall(ctx, tx, c) }); err != nil {
		s.Log.ErrorContext(ctx, "ai: metering", "job", c.JobID, "error", err)
	}
	s.Log.InfoContext(ctx, "ai: routed", "job", c.JobID, "tier", c.Tier, "model", c.Model, "reason", c.Reason, "outcome", c.Outcome,
		"input_tokens", c.Usage.Input, "output_tokens", c.Usage.Output, "cache_read", c.Usage.CacheRead, "cache_write", c.Usage.CacheWrite,
		"cost_usd", c.CostUSD)
}

func (s *Service) meterValidationFailure(ctx context.Context, jobID uuid.UUID) {
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE ai_jobs SET validation_failures = validation_failures + 1 WHERE id = $1`, jobID)
		return err
	})
}

// end closes a job (or pauses it for a question) and tells the panel.
func (s *Service) end(ctx context.Context, jobID uuid.UUID, status, summary, message string) {
	ctx = context.WithoutCancel(ctx)
	var csID *uuid.UUID
	var lines []string
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		if err := setJobStatus(ctx, tx, jobID, status, summary, message); err != nil {
			return err
		}
		j, err := getJob(ctx, tx, jobID, false)
		if err != nil {
			return err
		}
		csID = j.ChangesetID
		if csID != nil {
			if c, err := loadChangeset(ctx, tx, *csID, false); err == nil {
				lines = c.Summary
			}
		}
		return nil
	})
	data := map[string]any{"status": status, "summary": summary, "changeset_id": csID, "changes": lines}
	if message != "" {
		data["message"] = message
	}
	s.emit(ctx, jobID, "done", data)
}

// classifyWithModel asks the fast tier what kind of job this is, when the
// rules couldn't tell (brief section 5 step 1).
func (s *Service) classifyWithModel(ctx context.Context, job *Job, plan string) router.Job {
	fallback := router.Job{Task: router.Content, Complexity: "medium", Items: max(job.Items, 1), Language: "en"}
	d := router.Route(s.Config, router.Job{Task: router.ShortAnswer}, plan, router.History{})
	start := time.Now()
	resp, err := s.Model.Stream(ctx, llm.Request{Model: d.Model, MaxTokens: 512, Effort: "low",
		Stable:   "Classify a store owner's request to an AI store builder. Answer only with the JSON object.",
		Schema:   router.ClassifySchema(),
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(asData("request", job.Request)))}}, nil)
	cost := s.Config.Cost(d.Model, resp.Usage, false)
	outcome := "ok"
	if err != nil {
		outcome = "error"
	}
	s.meter(ctx, callRecord{JobID: job.ID, Tier: string(d.Tier), Model: d.Model, Reason: "classify", Outcome: outcome, Usage: resp.Usage,
		CostUSD: cost, Credits: s.Config.CreditsFor(cost), LatencyMS: int(time.Since(start).Milliseconds())})
	if err != nil {
		return fallback
	}
	var j router.Job
	if json.Unmarshal([]byte(finalText(resp.Message)), &j) != nil || !j.Valid() {
		return fallback
	}
	j.Items = max(j.Items, job.Items, 1)
	j.Async = j.Task == router.BulkContent
	return j
}

// review is the fast reviewer on content jobs: it scores the Arabic and
// looks for claims the regexes miss. It returns an instruction for one
// rewrite, or "".
func (s *Service) review(ctx context.Context, job *Job, tc *toolCtx, plan string) string {
	var c Changeset
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		c, err = loadChangeset(ctx, tx, tc.csID, false)
		return err
	}); err != nil {
		return ""
	}
	type entry struct {
		Ref    string `json:"ref"`
		Locale string `json:"locale"`
		Text   string `json:"text"`
	}
	var entries []entry
	for _, it := range c.Items {
		if it.Kind != "content" || !it.Accepted {
			continue
		}
		var after string
		_ = json.Unmarshal(it.After, &after)
		loc := "en"
		if it.Target.Locale != "" {
			loc = "ar"
		}
		entries = append(entries, entry{Ref: it.Target.Ref(), Locale: loc, Text: truncate(stripHTML(after), 1500)})
		if len(entries) == 30 {
			break
		}
	}
	if len(entries) == 0 {
		return ""
	}
	schema := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"arabic_score", "problems"},
		"properties": map[string]any{
			"arabic_score": map[string]any{"type": "integer", "description": "1-5; 0 when there is no Arabic"},
			"problems": map[string]any{"type": "array", "items": map[string]any{"type": "object", "additionalProperties": false,
				"required": []string{"ref", "issue"}, "properties": map[string]any{"ref": map[string]any{"type": "string"}, "issue": map[string]any{"type": "string"}}}},
		}}
	facts, _ := json.Marshal(tc.profile)
	d := router.Route(s.Config, router.Job{Task: router.Meta}, plan, router.History{})
	start := time.Now()
	resp, err := s.Model.Stream(ctx, llm.Request{Model: d.Model, MaxTokens: 2048, Effort: "low",
		Stable:   "You review store copy written by an AI for a Gulf merchant. Score the Arabic 1-5 for fluency and naturalness (5: reads as written by a native Gulf copywriter in Modern Standard Arabic; 3: understandable but translated-sounding; 1: broken). List problems only for: invented claims (reviews, ratings, sold counts, urgency, certifications, awards, guarantees), payment or delivery promises the store's facts don't support, brand names that aren't the store's, and Arabic that is unnatural. Answer only with the JSON object.",
		Dynamic:  "Store facts: " + string(facts),
		Schema:   schema,
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(asData("copy to review", entries)))}}, nil)
	cost := s.Config.Cost(d.Model, resp.Usage, false)
	s.meter(ctx, callRecord{JobID: job.ID, Tier: string(d.Tier), Model: d.Model, Reason: "review", Outcome: map[bool]string{true: "ok", false: "error"}[err == nil],
		Usage: resp.Usage, CostUSD: cost, Credits: s.Config.CreditsFor(cost), LatencyMS: int(time.Since(start).Milliseconds())})
	if err != nil {
		return ""
	}
	var r struct {
		ArabicScore int `json:"arabic_score"`
		Problems    []struct {
			Ref   string `json:"ref"`
			Issue string `json:"issue"`
		} `json:"problems"`
	}
	if json.Unmarshal([]byte(finalText(resp.Message)), &r) != nil {
		return ""
	}
	var b strings.Builder
	if r.ArabicScore > 0 && r.ArabicScore < 3 {
		fmt.Fprintf(&b, "A reviewer scored the Arabic %d/5: it reads as translated. Rewrite the Arabic fields natively (Modern Standard Arabic, natural Gulf-friendly tone), keeping the facts.\n", r.ArabicScore)
	}
	for i, p := range r.Problems {
		if i == 15 {
			break
		}
		fmt.Fprintf(&b, "- %s: %s\n", p.Ref, p.Issue)
	}
	if b.Len() == 0 {
		return ""
	}
	return "Review of your changes (fix these, then finish):\n" + b.String()
}

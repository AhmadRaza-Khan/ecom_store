package ai

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var (
	ErrSessionNotFound   = errs.NotFound("ai_session_not_found", "Conversation not found.")
	ErrJobNotFound       = errs.NotFound("ai_job_not_found", "AI job not found.")
	ErrChangesetNotFound = errs.NotFound("ai_changeset_not_found", "Changes not found.")
)

// ---------- sessions ----------

type Session struct {
	ID        uuid.UUID  `json:"id"`
	ThemeID   *uuid.UUID `json:"theme_id"`
	Title     string     `json:"title"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

func insertSession(ctx context.Context, tx db.TenantTx, themeID *uuid.UUID, userID, title string) (Session, error) {
	s := Session{ID: ids.New(), ThemeID: themeID, Title: title}
	err := tx.QueryRow(ctx, `INSERT INTO ai_sessions (store_id, id, theme_id, user_id, title) VALUES ($1, $2, $3, $4, $5)
		RETURNING created_at, updated_at`, tx.StoreID(), s.ID, themeID, userID, title).Scan(&s.CreatedAt, &s.UpdatedAt)
	return s, err
}

// getSession returns a session the user owns (conversations are private).
func getSession(ctx context.Context, tx db.TenantTx, id uuid.UUID, userID string, lock bool) (Session, error) {
	q := `SELECT id, theme_id, title, created_at, updated_at FROM ai_sessions WHERE id = $1 AND user_id = $2`
	if lock {
		q += ` FOR UPDATE`
	}
	var s Session
	err := tx.QueryRow(ctx, q, id, userID).Scan(&s.ID, &s.ThemeID, &s.Title, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrSessionNotFound
	}
	return s, err
}

func listSessions(ctx context.Context, tx db.TenantTx, userID string, limit int) ([]Session, error) {
	rows, err := tx.Query(ctx, `SELECT id, theme_id, title, created_at, updated_at FROM ai_sessions WHERE user_id = $1
		ORDER BY updated_at DESC LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Session, error) {
		var s Session
		return s, r.Scan(&s.ID, &s.ThemeID, &s.Title, &s.CreatedAt, &s.UpdatedAt)
	})
}

// ---------- messages (API form) ----------

func appendMessages(ctx context.Context, tx db.TenantTx, sessionID uuid.UUID, jobID *uuid.UUID, msgs ...anthropic.BetaMessageParam) error {
	var seq int
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(seq), 0) FROM ai_messages WHERE session_id = $1`, sessionID).Scan(&seq); err != nil {
		return err
	}
	for _, m := range msgs {
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		seq++
		if _, err := tx.Exec(ctx, `INSERT INTO ai_messages (store_id, session_id, seq, job_id, role, content) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), sessionID, seq, jobID, string(m.Role), raw); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE ai_sessions SET updated_at = now() WHERE id = $1`, sessionID)
	return err
}

// loadMessages is the conversation so far, oldest first (the last limit turns,
// starting at a user turn so the history stays well formed).
func loadMessages(ctx context.Context, tx db.TenantTx, sessionID uuid.UUID, limit int) ([]anthropic.BetaMessageParam, error) {
	rows, err := tx.Query(ctx, `SELECT content FROM (SELECT seq, content FROM ai_messages WHERE session_id = $1 ORDER BY seq DESC LIMIT $2) t ORDER BY seq`,
		sessionID, limit)
	if err != nil {
		return nil, err
	}
	raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, err
	}
	out := make([]anthropic.BetaMessageParam, 0, len(raws))
	for _, raw := range raws {
		var m anthropic.BetaMessageParam
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	for len(out) > 0 && (out[0].Role != anthropic.BetaMessageParamRoleUser || isToolResults(out[0])) {
		out = out[1:]
	}
	return out, nil
}

func isToolResults(m anthropic.BetaMessageParam) bool {
	for _, b := range m.Content {
		if b.OfToolResult != nil {
			return true
		}
	}
	return false
}

// ---------- jobs ----------

type Job struct {
	ID          uuid.UUID  `json:"id"`
	SessionID   uuid.UUID  `json:"session_id"`
	Request     string     `json:"request"`
	Task        string     `json:"task_type"`
	Items       int        `json:"items"`
	Status      string     `json:"status"`
	Summary     string     `json:"summary"`
	Error       string     `json:"error,omitempty"`
	Credits     float64    `json:"credits"`
	Feedback    *int       `json:"feedback"`
	CreatedAt   time.Time  `json:"created_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	ChangesetID *uuid.UUID `json:"changeset_id"`
	// internal
	tier, model               string
	turns, escalations, vfail int
	costUSD                   float64
	createdBy                 string
	batchID                   *string
}

const jobCols = `j.id, j.session_id, j.request, j.task_type, j.items, j.status, j.summary, j.error, j.credits::float8, j.feedback,
	j.created_at, j.finished_at, c.id, j.tier, j.model, j.turns, j.escalations, j.validation_failures, j.cost_usd::float8, j.created_by, j.batch_id`

func scanJob(r pgx.Row) (Job, error) {
	var j Job
	var fb *int16
	err := r.Scan(&j.ID, &j.SessionID, &j.Request, &j.Task, &j.Items, &j.Status, &j.Summary, &j.Error, &j.Credits, &fb,
		&j.CreatedAt, &j.FinishedAt, &j.ChangesetID, &j.tier, &j.model, &j.turns, &j.escalations, &j.vfail, &j.costUSD, &j.createdBy, &j.batchID)
	if fb != nil {
		v := int(*fb)
		j.Feedback = &v
	}
	return j, err
}

func getJob(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Job, error) {
	q := `SELECT ` + jobCols + ` FROM ai_jobs j LEFT JOIN ai_changesets c ON c.store_id = j.store_id AND c.job_id = j.id WHERE j.id = $1`
	if lock {
		q += ` FOR UPDATE OF j`
	}
	j, err := scanJob(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return j, ErrJobNotFound
	}
	return j, err
}

func sessionJobs(ctx context.Context, tx db.TenantTx, sessionID uuid.UUID) ([]Job, error) {
	rows, err := tx.Query(ctx, `SELECT `+jobCols+` FROM ai_jobs j LEFT JOIN ai_changesets c ON c.store_id = j.store_id AND c.job_id = j.id
		WHERE j.session_id = $1 ORDER BY j.created_at`, sessionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Job, error) { return scanJob(r) })
}

// runningJob is the store's job that is running or waiting for an answer.
func runningJob(ctx context.Context, tx db.TenantTx) (*Job, error) {
	j, err := scanJob(tx.QueryRow(ctx, `SELECT `+jobCols+` FROM ai_jobs j LEFT JOIN ai_changesets c ON c.store_id = j.store_id AND c.job_id = j.id
		WHERE j.status IN ('running', 'waiting') LIMIT 1`))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &j, err
}

func setJobStatus(ctx context.Context, tx db.TenantTx, id uuid.UUID, status, summary, errText string) error {
	finished := status == "finished" || status == "failed" || status == "cancelled" || status == "budget"
	_, err := tx.Exec(ctx, `UPDATE ai_jobs SET status = $2, summary = CASE WHEN $3 = '' THEN summary ELSE $3 END,
		error = $4, finished_at = CASE WHEN $5 THEN now() ELSE NULL END WHERE id = $1`, id, status, summary, errText, finished)
	return err
}

// callRecord is one model call for the routing log and metering.
type callRecord struct {
	JobID          uuid.UUID
	Tier, Model    string
	Reason         string
	Outcome        string
	Batch          bool
	Usage          aiconfig.Usage
	CostUSD        float64
	Credits        float64
	LatencyMS      int
	Escalated      bool
	ValidationFail int
}

func recordCall(ctx context.Context, tx db.TenantTx, c callRecord) error {
	if _, err := tx.Exec(ctx, `INSERT INTO ai_calls (store_id, id, job_id, tier, model, reason, outcome, batch, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens, cost_usd, latency_ms) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		tx.StoreID(), ids.New(), c.JobID, c.Tier, c.Model, c.Reason, c.Outcome, c.Batch, c.Usage.Input, c.Usage.Output,
		c.Usage.CacheRead, c.Usage.CacheWrite, c.CostUSD, c.LatencyMS); err != nil {
		return err
	}
	esc := 0
	if c.Escalated {
		esc = 1
	}
	_, err := tx.Exec(ctx, `UPDATE ai_jobs SET tier = $2, model = $3, turns = turns + CASE WHEN $4 THEN 0 ELSE 1 END,
		escalations = escalations + $5, validation_failures = validation_failures + $6,
		input_tokens = input_tokens + $7, output_tokens = output_tokens + $8, cache_read_tokens = cache_read_tokens + $9,
		cache_write_tokens = cache_write_tokens + $10, cost_usd = cost_usd + $11, credits = credits + $12 WHERE id = $1`,
		c.JobID, c.Tier, c.Model, c.Batch, esc, c.ValidationFail, c.Usage.Input, c.Usage.Output, c.Usage.CacheRead, c.Usage.CacheWrite, c.CostUSD, c.Credits)
	return err
}

func recordToolCall(ctx context.Context, tx db.TenantTx, jobID uuid.UUID, name string, input, result any, isErr bool) error {
	in, _ := json.Marshal(input)
	out, _ := json.Marshal(result)
	if len(out) > 32<<10 { // keep the log small; the model saw the whole result
		out, _ = json.Marshal(map[string]any{"truncated": true, "bytes": len(out)})
	}
	_, err := tx.Exec(ctx, `INSERT INTO ai_tool_calls (store_id, id, job_id, name, input, result, is_error) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		tx.StoreID(), ids.New(), jobID, name, redactJSON(in), redactJSON(out), isErr)
	return err
}

// creditsUsed sums the credits a store used since a time.
func creditsUsed(ctx context.Context, tx db.TenantTx, since time.Time) (float64, error) {
	var n float64
	// AI Builder jobs and one-shot requests (drafts, translations, the assistant).
	err := tx.QueryRow(ctx, `SELECT (SELECT coalesce(sum(credits), 0) FROM ai_jobs WHERE created_at >= $1)
		+ (SELECT coalesce(sum(credits), 0) FROM ai_requests WHERE created_at >= $1)`, since).Scan(&n)
	return n, err
}

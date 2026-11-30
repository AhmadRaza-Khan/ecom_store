package flows

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound = errs.NotFound("workflow_not_found", "Workflow not found.")
	ErrChanged  = errs.Conflict("workflow_changed", "The workflow was changed meanwhile. Reload it and try again.")
	ErrPlan     = errs.Forbidden("workflow_plan_limit", "Your plan's workflows are all in use. Turn one off, or upgrade your plan.")
)

type Workflow struct {
	ID           uuid.UUID  `json:"id"`
	Name         string     `json:"name"`
	Status       string     `json:"status"`
	Template     string     `json:"template"`
	Definition   Definition `json:"definition"`
	VersionNo    int        `json:"version_number"`
	PausedReason *string    `json:"paused_reason"`
	ActivatedBy  *uuid.UUID `json:"activated_by"`
	NextRunAt    *time.Time `json:"next_run_at"`
	Runs30d      int        `json:"runs_30d"`
	Failed30d    int        `json:"failed_30d"`
	LastRunAt    *time.Time `json:"last_run_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	Version      int        `json:"version"`
}

type Input struct {
	Name       string     `json:"name"`
	Definition Definition `json:"definition"`
	Template   string     `json:"template"`
	Version    int        `json:"version"`
}

func (s *Service) inStoreTx(ctx context.Context, fn func(tx db.TenantTx) error) error {
	sc, _ := tenancy.FromContext(ctx)
	return s.tdb.WithStore(ctx, sc.ID, fn)
}

const wfCols = `w.id, w.name, w.status, w.template, coalesce(v.definition, '{}'), coalesce(v.number, 0), w.paused_reason, w.activated_by, w.next_run_at,
	(SELECT count(*) FROM workflow_runs r WHERE r.workflow_id = w.id AND NOT r.test),
	(SELECT count(*) FROM workflow_runs r WHERE r.workflow_id = w.id AND NOT r.test AND r.status = 'failed'),
	(SELECT max(started_at) FROM workflow_runs r WHERE r.workflow_id = w.id AND NOT r.test), w.created_at, w.updated_at, w.version`

func scanWF(r pgx.CollectableRow) (Workflow, error) {
	var w Workflow
	var raw []byte
	if err := r.Scan(&w.ID, &w.Name, &w.Status, &w.Template, &raw, &w.VersionNo, &w.PausedReason, &w.ActivatedBy, &w.NextRunAt, &w.Runs30d,
		&w.Failed30d, &w.LastRunAt, &w.CreatedAt, &w.UpdatedAt, &w.Version); err != nil {
		return w, err
	}
	_ = json.Unmarshal(raw, &w.Definition)
	if w.Definition.Steps == nil {
		w.Definition.Steps = []Step{}
	}
	return w, nil
}

func (s *Service) List(ctx context.Context) ([]Workflow, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return nil, err
	}
	var out []Workflow
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+wfCols+` FROM workflows w LEFT JOIN workflow_versions v ON v.store_id = w.store_id AND v.id = w.current_version_id
			ORDER BY w.status = 'active' DESC, w.updated_at DESC`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanWF)
		return err
	})
	if out == nil {
		out = []Workflow{}
	}
	return out, err
}

func (s *Service) getIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Workflow, error) {
	q := `SELECT ` + wfCols + ` FROM workflows w LEFT JOIN workflow_versions v ON v.store_id = w.store_id AND v.id = w.current_version_id WHERE w.id = $1`
	if lock {
		q += ` FOR UPDATE OF w`
	}
	rows, err := tx.Query(ctx, q, id)
	if err != nil {
		return Workflow{}, err
	}
	w, err := pgx.CollectExactlyOneRow(rows, scanWF)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrNotFound
	}
	return w, err
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (Workflow, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return Workflow{}, err
	}
	var w Workflow
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		var err error
		w, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return w, err
}

func (in *Input) clean() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 200 {
		return fieldErr("name", "required", "Name the workflow.")
	}
	if in.Definition.Trigger.Type == "" {
		return fieldErr("definition.trigger.type", "required", "Choose what starts the workflow.")
	}
	return nil
}

// Create saves a new workflow as a draft (its first version).
func (s *Service) Create(ctx context.Context, in Input) (Workflow, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return Workflow{}, err
	}
	if err := in.clean(); err != nil {
		return Workflow{}, err
	}
	e, _ := authz.FromContext(ctx)
	var w Workflow
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO workflows (store_id, id, name, template, created_by) VALUES ($1, $2, $3, $4, $5)`,
			tx.StoreID(), id, in.Name, clip(in.Template, 60), e.UserID); err != nil {
			return err
		}
		if err := s.newVersion(ctx, tx, id, in.Definition, e.UserID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "workflow.created", ResourceType: "workflow", ResourceID: id.String(),
			Metadata: map[string]any{"name": in.Name, "trigger": in.Definition.Trigger.Type}}); err != nil {
			return err
		}
		var err error
		w, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return w, err
}

func (s *Service) newVersion(ctx context.Context, tx db.TenantTx, workflowID uuid.UUID, def Definition, by uuid.UUID) error {
	raw, _ := json.Marshal(def)
	vid := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO workflow_versions (store_id, id, workflow_id, number, definition, created_by)
		VALUES ($1, $2, $3, coalesce((SELECT max(number) FROM workflow_versions WHERE workflow_id = $3), 0) + 1, $4, $5)`,
		tx.StoreID(), vid, workflowID, raw, by); err != nil {
		return err
	}
	var next *time.Time
	if def.Trigger.Type == "schedule" && def.Validate() == nil {
		n := nextRun(def.Trigger, s.now(), storeLocation(ctx))
		next = &n
	}
	_, err := tx.Exec(ctx, `UPDATE workflows SET current_version_id = $2, trigger_key = $3, next_run_at = $4 WHERE id = $1`,
		workflowID, vid, def.Trigger.Type, next)
	return err
}

// Update saves a new version. An active workflow must stay valid; runs
// already going finish on the version they started on.
func (s *Service) Update(ctx context.Context, id uuid.UUID, in Input) (Workflow, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return Workflow{}, err
	}
	if err := in.clean(); err != nil {
		return Workflow{}, err
	}
	e, _ := authz.FromContext(ctx)
	var w Workflow
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		cur, err := s.getIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrChanged
		}
		if cur.Status == "active" {
			if err := in.Definition.Validate(); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE workflows SET name = $2, version = version + 1 WHERE id = $1`, id, in.Name); err != nil {
			return err
		}
		if err := s.newVersion(ctx, tx, id, in.Definition, e.UserID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "workflow.updated", ResourceType: "workflow", ResourceID: id.String(),
			Metadata: map[string]any{"name": in.Name}}); err != nil {
			return err
		}
		w, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return w, err
}

// SetStatus turns a workflow on (it then acts with the permissions of
// whoever turned it on) or pauses it.
func (s *Service) SetStatus(ctx context.Context, id uuid.UUID, status string) (Workflow, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return Workflow{}, err
	}
	if status != "active" && status != "paused" {
		return Workflow{}, fieldErr("status", "invalid", "Turn it on or pause it.")
	}
	e, _ := authz.FromContext(ctx)
	var w Workflow
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		cur, err := s.getIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if status == "active" {
			if err := cur.Definition.Validate(); err != nil {
				return err
			}
			if cur.Status != "active" {
				if err := s.checkPlan(ctx, tx); err != nil {
					return err
				}
			}
			var next *time.Time
			if cur.Definition.Trigger.Type == "schedule" {
				n := nextRun(cur.Definition.Trigger, s.now(), storeLocation(ctx))
				next = &n
			}
			if _, err := tx.Exec(ctx, `UPDATE workflows SET status = 'active', activated_by = $2, paused_reason = NULL, next_run_at = $3,
				seen_until = CASE WHEN status = 'active' THEN seen_until ELSE now() END, version = version + 1 WHERE id = $1`, id, e.UserID, next); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `UPDATE workflows SET status = 'paused', paused_reason = 'staff', version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "workflow." + map[string]string{"active": "activated", "paused": "paused"}[status],
			ResourceType: "workflow", ResourceID: id.String()}); err != nil {
			return err
		}
		w, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return w, err
}

// checkPlan: the plan's active workflows (29).
func (s *Service) checkPlan(ctx context.Context, tx db.TenantTx) error {
	if s.billing == nil {
		return nil
	}
	limit, err := s.billing.Limit(ctx, tx.StoreID(), "workflows")
	if err != nil || limit <= 0 {
		return err
	}
	var n int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workflows WHERE status = 'active'`).Scan(&n); err != nil {
		return err
	}
	if n >= limit {
		return ErrPlan
	}
	return nil
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return err
	}
	return s.inStoreTx(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM workflows WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "workflow.deleted", ResourceType: "workflow", ResourceID: id.String()})
	})
}

// RunOn runs a workflow now on records: a manual workflow on selected
// orders, products or customers (the lists' "Run workflow"), or a test run
// of any workflow on one record (conditions are checked, actions only shown).
func (s *Service) RunOn(ctx context.Context, id uuid.UUID, resource string, recordIDs []uuid.UUID, test bool) ([]uuid.UUID, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return nil, err
	}
	if len(recordIDs) == 0 && resource != "none" {
		return nil, fieldErr("ids", "required", "Choose the records to run it on.")
	}
	if len(recordIDs) > 250 {
		return nil, fieldErr("ids", "too_many", "Run it on 250 records at most at a time.")
	}
	e, _ := authz.FromContext(ctx)
	var out []uuid.UUID
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		w, err := s.getIn(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if err := w.Definition.Validate(); err != nil {
			return err
		}
		t, _ := triggerDef(w.Definition.Trigger.Type)
		want := t.Resource
		if w.Definition.Trigger.Type == "manual" {
			want = w.Definition.Trigger.Resource
			if !test && w.Status != "active" {
				return errs.Conflict("workflow_not_active", "Turn the workflow on first.")
			}
		} else if !test {
			return errs.Conflict("workflow_not_manual", "This workflow runs on its trigger. Choose \"Run manually\" as its trigger to run it on selected records.")
		}
		if test && w.ActivatedBy == nil {
			// A test acts as the tester (nothing is done: actions are shown only).
			if _, err := tx.Exec(ctx, `UPDATE workflows SET activated_by = $2 WHERE id = $1 AND activated_by IS NULL`, id, e.UserID); err != nil {
				return err
			}
		}
		if resource != want && (want != "none" || resource != "") {
			return fieldErr("resource", "invalid", "This workflow runs on "+strings.ReplaceAll(want, "_", " ")+" records.")
		}
		var vid uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT current_version_id FROM workflows WHERE id = $1`, id).Scan(&vid); err != nil {
			return err
		}
		if len(recordIDs) == 0 {
			recordIDs = []uuid.UUID{uuid.Nil}
		}
		for _, rid := range recordIDs {
			res := ""
			if rid != uuid.Nil {
				res = rid.String()
			}
			runID, err := s.startRun(ctx, tx, id, vid, w.Definition.Trigger.Type, firstNonEmpty(want, "none"), res, nil, 0, test, nil)
			if err != nil {
				return err
			}
			if runID != uuid.Nil {
				out = append(out, runID)
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: map[bool]string{true: "workflow.tested", false: "workflow.run_manually"}[test],
			ResourceType: "workflow", ResourceID: id.String(), Metadata: map[string]any{"records": len(recordIDs)}})
	})
	if out == nil {
		out = []uuid.UUID{}
	}
	return out, err
}

type Run struct {
	ID           uuid.UUID      `json:"id"`
	WorkflowID   uuid.UUID      `json:"workflow_id"`
	VersionNo    int            `json:"version_number"`
	Trigger      string         `json:"trigger"`
	ResourceType string         `json:"resource_type"`
	ResourceID   string         `json:"resource_id"`
	Status       string         `json:"status"`
	Test         bool           `json:"test"`
	Depth        int            `json:"depth"`
	Error        *string        `json:"error"`
	StartedAt    time.Time      `json:"started_at"`
	FinishedAt   *time.Time     `json:"finished_at"`
	WakeAt       *time.Time     `json:"wake_at"`
	Steps        []RunStep      `json:"steps,omitempty"`
	Context      map[string]any `json:"context,omitempty"`
}

type RunStep struct {
	Seq    int            `json:"seq"`
	StepID string         `json:"step_id"`
	Kind   string         `json:"kind"`
	Name   string         `json:"name"`
	Status string         `json:"status"`
	Input  map[string]any `json:"input"`
	Output map[string]any `json:"output"`
	Error  *string        `json:"error"`
	At     time.Time      `json:"at"`
}

const runCols = `r.id, r.workflow_id, v.number, r.trigger_key, r.resource_type, r.resource_id, r.status, r.test, r.depth, r.error, r.started_at, r.finished_at, r.wake_at`

func scanRun(r pgx.CollectableRow) (Run, error) {
	var x Run
	return x, r.Scan(&x.ID, &x.WorkflowID, &x.VersionNo, &x.Trigger, &x.ResourceType, &x.ResourceID, &x.Status, &x.Test, &x.Depth, &x.Error,
		&x.StartedAt, &x.FinishedAt, &x.WakeAt)
}

// Runs lists a workflow's runs (last 30 days), newest first.
func (s *Service) Runs(ctx context.Context, workflowID uuid.UUID, status string, limit int) ([]Run, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []Run
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+runCols+` FROM workflow_runs r JOIN workflow_versions v ON v.store_id = r.store_id AND v.id = r.workflow_version_id
			WHERE r.workflow_id = $1 AND ($2 = '' OR r.status = $2) ORDER BY r.started_at DESC LIMIT $3`, workflowID, status, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanRun)
		return err
	})
	if out == nil {
		out = []Run{}
	}
	return out, err
}

// RunDetail is a run with its step-by-step log (inputs and outputs).
func (s *Service) RunDetail(ctx context.Context, runID uuid.UUID) (Run, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return Run{}, err
	}
	var out Run
	err := s.inStoreTx(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+runCols+` FROM workflow_runs r JOIN workflow_versions v ON v.store_id = r.store_id AND v.id = r.workflow_version_id
			WHERE r.id = $1`, runID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectExactlyOneRow(rows, scanRun)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		srows, err := tx.Query(ctx, `SELECT seq, step_id, kind, name, status, input, output, error, at FROM workflow_run_steps WHERE run_id = $1 ORDER BY seq`, runID)
		if err != nil {
			return err
		}
		out.Steps, err = pgx.CollectRows(srows, func(r pgx.CollectableRow) (RunStep, error) {
			var st RunStep
			var in, o []byte
			if err := r.Scan(&st.Seq, &st.StepID, &st.Kind, &st.Name, &st.Status, &in, &o, &st.Error, &st.At); err != nil {
				return st, err
			}
			_ = json.Unmarshal(in, &st.Input)
			_ = json.Unmarshal(o, &st.Output)
			return st, nil
		})
		return err
	})
	if out.Steps == nil {
		out.Steps = []RunStep{}
	}
	return out, err
}

// CancelRun stops a waiting or running run.
func (s *Service) CancelRun(ctx context.Context, runID uuid.UUID) error {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return err
	}
	return s.inStoreTx(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE workflow_runs SET status = 'cancelled', finished_at = now(), wake_at = NULL WHERE id = $1 AND status IN ('running', 'waiting')`, runID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("run_finished", "This run has already finished.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "workflow.run_cancelled", ResourceType: "workflow_run", ResourceID: runID.String()})
	})
}

// Catalog is the editor's palette: triggers with their fields, actions with
// their inputs, comparisons, and the templates.
type Catalog struct {
	Triggers   []TriggerDef `json:"triggers"`
	Actions    []ActionDef  `json:"actions"`
	Ops        []string     `json:"ops"`
	Templates  []Template   `json:"templates"`
	ListFields []Field      `json:"line_fields"`
}

func (s *Service) Catalog(ctx context.Context) (Catalog, error) {
	if err := authz.Require(ctx, authz.AutomationManage); err != nil {
		return Catalog{}, err
	}
	out := Catalog{Actions: Actions, Ops: Ops, Templates: Templates, ListFields: lineFields}
	for _, t := range Triggers {
		t.Fields = fieldsFor(Trigger{Type: t.Key})
		out.Triggers = append(out.Triggers, t)
	}
	return out, nil
}

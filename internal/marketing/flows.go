package marketing

// Marketing automations (27 §2): a trigger, then steps in order — wait,
// condition (stops the run when false), send an email, add a customer tag,
// issue a single-use discount code, notify staff. Each customer runs a flow
// once per trigger (welcome once, thank-you once per order…); automation
// emails go only to subscribed customers and at most one every 12 hours.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Trigger types.
const (
	TriggerSubscribed = "customer_subscribed"
	TriggerFirstOrder = "first_order"
	TriggerOrder      = "order_placed"
	TriggerFulfilled  = "order_fulfilled"
	TriggerWinBack    = "win_back" // Days without an order
	TriggerBirthday   = "birthday" // customer metafield facts.birth_date
)

var triggerTypes = []string{TriggerSubscribed, TriggerFirstOrder, TriggerOrder, TriggerFulfilled, TriggerWinBack, TriggerBirthday}

// Step types and conditions.
const (
	StepWait          = "wait"
	StepCondition     = "condition"
	StepSendEmail     = "send_email"
	StepAddTag        = "add_tag"
	StepIssueDiscount = "issue_discount"
	StepNotifyStaff   = "notify_staff"
)

var (
	stepTypes  = []string{StepWait, StepCondition, StepSendEmail, StepAddTag, StepIssueDiscount, StepNotifyStaff}
	conditions = []string{"not_ordered_since_start", "ordered_since_start", "is_subscribed", "orders_count_gte", "total_spent_gte", "has_tag", "not_has_tag"}
)

// frequencyCap: at most one automation email per customer in this window.
const frequencyCap = 12 * time.Hour

type Trigger struct {
	Type string `json:"type"`
	Days int    `json:"days,omitempty"`
}

type Step struct {
	Type      string   `json:"type"`
	Hours     int      `json:"hours,omitempty"`
	Condition string   `json:"condition,omitempty"`
	Value     string   `json:"value,omitempty"`
	Subject   string   `json:"subject,omitempty"`
	Preheader string   `json:"preheader,omitempty"`
	Content   *Content `json:"content,omitempty"`
	Percent   int      `json:"percent,omitempty"`
	Days      int      `json:"days,omitempty"`
	Title     string   `json:"title,omitempty"`
}

type FlowStats struct {
	Runs    int   `json:"runs"`
	Active  int   `json:"active"`
	Sent    int   `json:"sent"`
	Opened  int   `json:"opened"`
	Clicked int   `json:"clicked"`
	Orders  int   `json:"orders"`
	Sales   int64 `json:"sales"`
}

type Flow struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Recipe    string    `json:"recipe"`
	Status    string    `json:"status"`
	Trigger   Trigger   `json:"trigger"`
	Steps     []Step    `json:"steps"`
	Stats     FlowStats `json:"stats"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Version   int       `json:"version"`
}

type FlowInput struct {
	Name    string  `json:"name"`
	Recipe  string  `json:"recipe"`
	Trigger Trigger `json:"trigger"`
	Steps   []Step  `json:"steps"`
	Version int     `json:"version"`
}

var errFlowIncomplete = errs.Invalid("flow_incomplete", "Finish the steps before turning the automation on.")

func (in *FlowInput) validate(strict bool) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 {
		return fieldErr("name", "invalid", "Enter a name up to 120 characters.")
	}
	if !slices.Contains(triggerTypes, in.Trigger.Type) {
		return fieldErr("trigger.type", "invalid", "Choose what starts the automation.")
	}
	if in.Trigger.Type == TriggerWinBack && (in.Trigger.Days < 14 || in.Trigger.Days > 730) {
		return fieldErr("trigger.days", "invalid", "Choose 14 to 730 days.")
	}
	if len(in.Steps) > 20 {
		return fieldErr("steps", "too_many", "Use at most 20 steps.")
	}
	actions := 0
	for i := range in.Steps {
		st := &in.Steps[i]
		f := "steps." + strconv.Itoa(i)
		if !slices.Contains(stepTypes, st.Type) {
			return fieldErr(f+".type", "invalid", "Unknown step.")
		}
		switch st.Type {
		case StepWait:
			if st.Hours < 1 || st.Hours > 24*90 {
				return fieldErr(f+".hours", "invalid", "Wait 1 hour to 90 days.")
			}
		case StepCondition:
			if !slices.Contains(conditions, st.Condition) {
				return fieldErr(f+".condition", "invalid", "Choose a condition.")
			}
			switch st.Condition {
			case "orders_count_gte", "total_spent_gte":
				if n, err := strconv.ParseFloat(st.Value, 64); err != nil || n < 0 {
					return fieldErr(f+".value", "invalid", "Enter a number.")
				}
			case "has_tag", "not_has_tag":
				if st.Value = strings.TrimSpace(st.Value); st.Value == "" {
					return fieldErr(f+".value", "required", "Enter a tag.")
				}
			}
		case StepSendEmail:
			actions++
			st.Subject = strings.TrimSpace(st.Subject)
			if utf8.RuneCountInString(st.Subject) > 200 || utf8.RuneCountInString(st.Preheader) > 200 {
				return fieldErr(f+".subject", "too_long", "Keep the subject under 200 characters.")
			}
			if st.Content == nil {
				st.Content = &Content{Blocks: []Block{}}
			}
			if err := st.Content.Validate(f + ".content"); err != nil {
				return err
			}
			if strict && (st.Subject == "" || len(st.Content.Blocks) == 0) {
				return fieldErr(f+".subject", "required", "Add a subject and content to every email.")
			}
		case StepAddTag:
			actions++
			if st.Value = strings.TrimSpace(st.Value); st.Value == "" || utf8.RuneCountInString(st.Value) > 255 {
				return fieldErr(f+".value", "required", "Enter a tag.")
			}
		case StepIssueDiscount:
			if st.Percent < 1 || st.Percent > 90 {
				return fieldErr(f+".percent", "invalid", "Choose 1 to 90 percent.")
			}
			if st.Days < 1 || st.Days > 365 {
				return fieldErr(f+".days", "invalid", "Choose 1 to 365 days.")
			}
		case StepNotifyStaff:
			actions++
			if st.Title = strings.TrimSpace(st.Title); st.Title == "" || utf8.RuneCountInString(st.Title) > 200 {
				return fieldErr(f+".title", "required", "Enter what staff should see.")
			}
		}
	}
	if strict && actions == 0 {
		return errFlowIncomplete
	}
	return nil
}

const flowCols = `id, name, recipe, status, trigger, steps, created_at, updated_at, version`

func scanFlow(r pgx.CollectableRow) (Flow, error) {
	var f Flow
	err := r.Scan(&f.ID, &f.Name, &f.Recipe, &f.Status, &f.Trigger, &f.Steps, &f.CreatedAt, &f.UpdatedAt, &f.Version)
	if f.Steps == nil {
		f.Steps = []Step{}
	}
	return f, err
}

func (s *Service) flowStats(ctx context.Context, tx db.TenantTx, list []Flow) error {
	if len(list) == 0 {
		return nil
	}
	idx := map[uuid.UUID]int{}
	fids := make([]uuid.UUID, len(list))
	for i, f := range list {
		idx[f.ID], fids[i] = i, f.ID
	}
	rows, err := tx.Query(ctx, `SELECT flow_id, count(*), count(*) FILTER (WHERE status = 'waiting') FROM marketing_flow_runs
		WHERE flow_id = ANY($1) GROUP BY flow_id`, fids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var runs, active int
		if err := rows.Scan(&id, &runs, &active); err != nil {
			rows.Close()
			return err
		}
		list[idx[id]].Stats.Runs, list[idx[id]].Stats.Active = runs, active
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT flow_id, count(*) FILTER (WHERE status = 'sent'), count(opened_at), count(clicked_at), count(attributed_order_id),
		coalesce(sum(attributed_total), 0) FROM marketing_messages WHERE flow_id = ANY($1) GROUP BY flow_id`, fids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var st FlowStats
		if err := rows.Scan(&id, &st.Sent, &st.Opened, &st.Clicked, &st.Orders, &st.Sales); err != nil {
			return err
		}
		cur := &list[idx[id]].Stats
		cur.Sent, cur.Opened, cur.Clicked, cur.Orders, cur.Sales = st.Sent, st.Opened, st.Clicked, st.Orders, st.Sales
	}
	return rows.Err()
}

func (s *Service) Flows(ctx context.Context) ([]Flow, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return nil, err
	}
	var out []Flow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+flowCols+` FROM marketing_flows ORDER BY created_at`)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, scanFlow); err != nil {
			return err
		}
		return s.flowStats(ctx, tx, out)
	})
	if out == nil {
		out = []Flow{}
	}
	return out, err
}

func (s *Service) flowIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Flow, error) {
	q := `SELECT ` + flowCols + ` FROM marketing_flows WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	rows, err := tx.Query(ctx, q, id)
	if err != nil {
		return Flow{}, err
	}
	f, err := pgx.CollectExactlyOneRow(rows, scanFlow)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	if err != nil {
		return f, err
	}
	list := []Flow{f}
	err = s.flowStats(ctx, tx, list)
	return list[0], err
}

func (s *Service) Flow(ctx context.Context, id uuid.UUID) (Flow, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return Flow{}, err
	}
	var f Flow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		f, err = s.flowIn(ctx, tx, id, false)
		return err
	})
	return f, err
}

// CreateFlow makes a draft from a recipe (by key) or the input.
func (s *Service) CreateFlow(ctx context.Context, in FlowInput) (Flow, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Flow{}, err
	}
	if in.Recipe != "" && in.Recipe != "custom" {
		r, ok := recipe(in.Recipe, current(ctx).PrimaryLocale)
		if !ok {
			return Flow{}, fieldErr("recipe", "invalid", "Unknown recipe.")
		}
		if in.Name == "" {
			in.Name = r.Name
		}
		in.Trigger, in.Steps = r.Trigger, r.Steps
	}
	if in.Recipe == "" {
		in.Recipe = "custom"
	}
	if in.Steps == nil {
		in.Steps = []Step{}
	}
	if err := in.validate(false); err != nil {
		return Flow{}, err
	}
	var f Flow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO marketing_flows (store_id, id, name, recipe, trigger, steps) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), id, in.Name, in.Recipe, in.Trigger, in.Steps); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "marketing_flow.created", ResourceType: "marketing_flow", ResourceID: id.String(),
			Metadata: map[string]any{"recipe": in.Recipe}}); err != nil {
			return err
		}
		var err error
		f, err = s.flowIn(ctx, tx, id, false)
		return err
	})
	return f, err
}

func (s *Service) UpdateFlow(ctx context.Context, id uuid.UUID, in FlowInput) (Flow, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Flow{}, err
	}
	var f Flow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.flowIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrVersionConflict
		}
		if err := in.validate(cur.Status == "active"); err != nil {
			return err
		}
		// Runs in progress keep their place; removing steps under them ends them.
		if _, err := tx.Exec(ctx, `UPDATE marketing_flows SET name = $2, trigger = $3, steps = $4, version = version + 1 WHERE id = $1`,
			id, in.Name, in.Trigger, in.Steps); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "marketing_flow.updated", ResourceType: "marketing_flow", ResourceID: id.String()}); err != nil {
			return err
		}
		f, err = s.flowIn(ctx, tx, id, false)
		return err
	})
	return f, err
}

// SetFlowStatus turns an automation on (active) or off (paused).
func (s *Service) SetFlowStatus(ctx context.Context, id uuid.UUID, status string, version int) (Flow, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Flow{}, err
	}
	if status != "active" && status != "paused" {
		return Flow{}, fieldErr("status", "invalid", "Choose active or paused.")
	}
	var f Flow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.flowIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != version {
			return ErrVersionConflict
		}
		if status == "active" {
			in := FlowInput{Name: cur.Name, Trigger: cur.Trigger, Steps: cur.Steps}
			if err := in.validate(true); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE marketing_flows SET status = $2, version = version + 1 WHERE id = $1`, id, status); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "marketing_flow." + status, ResourceType: "marketing_flow", ResourceID: id.String()}); err != nil {
			return err
		}
		f, err = s.flowIn(ctx, tx, id, false)
		return err
	})
	return f, err
}

func (s *Service) DeleteFlow(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM marketing_flows WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "marketing_flow.deleted", ResourceType: "marketing_flow", ResourceID: id.String()})
	})
}

// flowEmail is an automation email step's content.
type flowEmail struct {
	Subject, Preheader, UTM string
	Content                 Content
}

func (s *Service) flowStepContent(ctx context.Context, tx db.TenantTx, flowID uuid.UUID, step int) (flowEmail, error) {
	var name string
	var steps []Step
	if err := tx.QueryRow(ctx, `SELECT name, steps FROM marketing_flows WHERE id = $1`, flowID).Scan(&name, &steps); err != nil {
		return flowEmail{}, err
	}
	if step < 0 || step >= len(steps) || steps[step].Type != StepSendEmail || steps[step].Content == nil {
		return flowEmail{Content: Content{}, UTM: "flow-" + slug(name)}, nil
	}
	st := steps[step]
	return flowEmail{Subject: st.Subject, Preheader: st.Preheader, Content: *st.Content, UTM: "flow-" + slug(name)}, nil
}

// ---------- triggers ----------

// startRuns starts every active flow with this trigger for the customer
// (once per ref).
func (s *Service) startRuns(ctx context.Context, tx db.TenantTx, trigger string, customerID uuid.UUID, ref string) error {
	rows, err := tx.Query(ctx, `SELECT id, trigger FROM marketing_flows WHERE status = 'active' AND trigger->>'type' = $1`, trigger)
	if err != nil {
		return err
	}
	type fl struct {
		id uuid.UUID
		t  Trigger
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (fl, error) {
		var f fl
		return f, r.Scan(&f.id, &f.t)
	})
	if err != nil {
		return err
	}
	for _, f := range list {
		if _, err := tx.Exec(ctx, `INSERT INTO marketing_flow_runs (store_id, id, flow_id, customer_id, trigger_ref, context)
			VALUES ($1, $2, $3, $4, $5, jsonb_build_object('started_at', now())) ON CONFLICT DO NOTHING`, tx.StoreID(), ids.New(), f.id, customerID, ref); err != nil {
			return err
		}
	}
	return nil
}

// customerSubscribed starts welcome flows for a newly subscribed customer.
func (s *Service) customerSubscribed(ctx context.Context, tx db.TenantTx, customerID uuid.UUID) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT email_marketing_state = 'subscribed' AND email IS NOT NULL AND deleted_at IS NULL
		AND coalesce(email_consent_updated_at, created_at) > now() - interval '1 day' FROM customers WHERE id = $1`, customerID).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !ok) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.startRuns(ctx, tx, TriggerSubscribed, customerID, "subscribed")
}

// orderPlaced starts thank-you and first order flows, and attributes the
// sale to a clicked email.
func (s *Service) orderPlaced(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	if err := s.attribute(ctx, tx, orderID); err != nil {
		return err
	}
	var customerID *uuid.UUID
	var first bool
	err := tx.QueryRow(ctx, `SELECT o.customer_id, NOT EXISTS (SELECT 1 FROM orders p WHERE p.store_id = o.store_id AND p.customer_id = o.customer_id
		AND p.id <> o.id AND p.created_at < o.created_at) FROM orders o WHERE o.id = $1`, orderID).Scan(&customerID, &first)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && customerID == nil) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.startRuns(ctx, tx, TriggerOrder, *customerID, orderID.String()); err != nil {
		return err
	}
	if first {
		return s.startRuns(ctx, tx, TriggerFirstOrder, *customerID, orderID.String())
	}
	return nil
}

func (s *Service) orderFulfilled(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	var customerID *uuid.UUID
	err := tx.QueryRow(ctx, `SELECT customer_id FROM orders WHERE id = $1`, orderID).Scan(&customerID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && customerID == nil) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.startRuns(ctx, tx, TriggerFulfilled, *customerID, orderID.String())
}

// dailyTriggers starts win-back and birthday runs (idempotent per day).
func (s *Service) dailyTriggers(ctx context.Context, tx db.TenantTx) error {
	rows, err := tx.Query(ctx, `SELECT id, trigger FROM marketing_flows WHERE status = 'active' AND trigger->>'type' IN ('win_back', 'birthday')`)
	if err != nil {
		return err
	}
	type fl struct {
		id uuid.UUID
		t  Trigger
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (fl, error) {
		var f fl
		return f, r.Scan(&f.id, &f.t)
	})
	if err != nil {
		return err
	}
	tz := current(ctx).Timezone
	if tz == "" {
		tz = "UTC"
	}
	for _, f := range list {
		var q string
		var args []any
		switch f.t.Type {
		case TriggerWinBack:
			// crossed the threshold in the last week: one run per last order
			q = `INSERT INTO marketing_flow_runs (store_id, id, flow_id, customer_id, trigger_ref, context)
				SELECT c.store_id, gen_random_uuid(), $1, c.id, 'win_back:' || to_char(c.last_order_at, 'YYYY-MM-DD'), jsonb_build_object('started_at', now())
				FROM customers c WHERE c.deleted_at IS NULL AND NOT c.is_sample AND c.orders_count > 0 AND c.email IS NOT NULL
				  AND c.last_order_at < now() - make_interval(days => $2) AND c.last_order_at > now() - make_interval(days => $2 + 7)
				ON CONFLICT DO NOTHING`
			args = []any{f.id, f.t.Days}
		case TriggerBirthday:
			q = `INSERT INTO marketing_flow_runs (store_id, id, flow_id, customer_id, trigger_ref, context)
				SELECT c.store_id, gen_random_uuid(), $1, c.id, 'birthday:' || to_char(now() AT TIME ZONE $2, 'YYYY'), jsonb_build_object('started_at', now())
				FROM customers c JOIN metafields m ON m.store_id = c.store_id AND m.owner_type = 'customer' AND m.owner_id = c.id
				  AND m.namespace = 'facts' AND m.key = 'birth_date'
				WHERE c.deleted_at IS NULL AND NOT c.is_sample AND c.email IS NOT NULL AND jsonb_typeof(m.value) = 'string'
				  AND (m.value #>> '{}') ~ '^\d{4}-\d{2}-\d{2}'
				  AND substr(m.value #>> '{}', 6, 5) = to_char(now() AT TIME ZONE $2, 'MM-DD')
				ON CONFLICT DO NOTHING`
			args = []any{f.id, tz}
		default:
			continue
		}
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			return err
		}
	}
	return nil
}

// ---------- the engine ----------

type run struct {
	ID         uuid.UUID
	FlowID     uuid.UUID
	CustomerID uuid.UUID
	Step       int
	Context    map[string]any
	CreatedAt  time.Time
}

// sweepFlows runs the steps that are due, and the daily triggers.
func (s *Service) sweepFlows(ctx context.Context, pool *pgxpool.Pool) {
	rows, err := pool.Query(ctx, `SELECT DISTINCT r.store_id FROM marketing_flow_runs r JOIN marketing_flows f ON f.store_id = r.store_id AND f.id = r.flow_id
		WHERE r.status = 'waiting' AND r.next_run_at <= now() AND f.status = 'active'
		UNION SELECT DISTINCT store_id FROM marketing_flows WHERE status = 'active' AND trigger->>'type' IN ('win_back', 'birthday')`)
	if err != nil {
		s.log.WarnContext(ctx, "flow sweep", slog.Any("error", err))
		return
	}
	stores, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	for _, id := range stores {
		if err := s.runFlows(ctx, id); err != nil {
			s.log.WarnContext(ctx, "flows", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
}

// RunFlowsNow runs a store's due automation steps (tests, admin).
func (s *Service) RunFlowsNow(ctx context.Context, storeID uuid.UUID) error {
	return s.runFlows(ctx, storeID)
}

func (s *Service) runFlows(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = system(ctx)
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error { return s.dailyTriggers(ctx, tx) }); err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT r.id, r.flow_id, r.customer_id, r.step_index, r.context, r.created_at
			FROM marketing_flow_runs r JOIN marketing_flows f ON f.store_id = r.store_id AND f.id = r.flow_id
			WHERE r.status = 'waiting' AND r.next_run_at <= now() AND f.status = 'active'
			ORDER BY r.next_run_at LIMIT 500 FOR UPDATE OF r SKIP LOCKED`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (run, error) {
			var x run
			return x, r.Scan(&x.ID, &x.FlowID, &x.CustomerID, &x.Step, &x.Context, &x.CreatedAt)
		})
		if err != nil {
			return err
		}
		flows := map[uuid.UUID]Flow{}
		for _, r := range list {
			f, ok := flows[r.FlowID]
			if !ok {
				if f, err = s.flowIn(ctx, tx, r.FlowID, false); err != nil {
					return err
				}
				flows[r.FlowID] = f
			}
			if err := s.advance(ctx, tx, f, r); err != nil {
				// one bad run doesn't stop the rest
				s.log.WarnContext(ctx, "flow run", slog.String("run", r.ID.String()), slog.Any("error", err))
				if _, err := tx.Exec(ctx, `UPDATE marketing_flow_runs SET status = 'failed', error = $2 WHERE id = $1`, r.ID, err.Error()); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// advance runs a flow's steps from where the run is until it waits or ends.
func (s *Service) advance(ctx context.Context, tx db.TenantTx, f Flow, r run) error {
	if r.Context == nil {
		r.Context = map[string]any{}
	}
	var cu struct {
		Email, FirstName, Locale, Consent string
		Orders                            int
		Spent                             int64
	}
	err := tx.QueryRow(ctx, `SELECT coalesce(email::text, ''), first_name, locale, email_marketing_state, orders_count, total_spent
		FROM customers WHERE id = $1 AND deleted_at IS NULL AND erased_at IS NULL AND NOT is_sample`, r.CustomerID).
		Scan(&cu.Email, &cu.FirstName, &cu.Locale, &cu.Consent, &cu.Orders, &cu.Spent)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = tx.Exec(ctx, `UPDATE marketing_flow_runs SET status = 'stopped', error = 'customer deleted' WHERE id = $1`, r.ID)
		return err
	}
	if err != nil {
		return err
	}
	finish := func(status, reason string) error {
		ctxJSON, _ := json.Marshal(r.Context)
		_, err := tx.Exec(ctx, `UPDATE marketing_flow_runs SET status = $2, step_index = $3, error = $4, context = $5 WHERE id = $1`,
			r.ID, status, r.Step, reason, ctxJSON)
		return err
	}
	for r.Step < len(f.Steps) {
		st := f.Steps[r.Step]
		switch st.Type {
		case StepWait:
			r.Step++
			ctxJSON, _ := json.Marshal(r.Context)
			_, err := tx.Exec(ctx, `UPDATE marketing_flow_runs SET step_index = $2, next_run_at = now() + make_interval(hours => $3), context = $4 WHERE id = $1`,
				r.ID, r.Step, st.Hours, ctxJSON)
			return err
		case StepCondition:
			ok, err := s.condition(ctx, tx, st, r, cu.Consent, cu.Orders, cu.Spent)
			if err != nil {
				return err
			}
			if !ok {
				return finish("stopped", "condition not met: "+st.Condition)
			}
		case StepSendEmail:
			if cu.Email == "" || cu.Consent != "subscribed" || st.Content == nil {
				break // not subscribed: skip the email, go on
			}
			var recent *time.Time
			if err := tx.QueryRow(ctx, `SELECT max(created_at) FROM marketing_messages WHERE customer_id = $1 AND flow_id IS NOT NULL`, r.CustomerID).
				Scan(&recent); err != nil {
				return err
			}
			if recent != nil && recent.After(s.now().Add(-frequencyCap)) {
				// frequency cap: try again once the window passes
				_, err := tx.Exec(ctx, `UPDATE marketing_flow_runs SET step_index = $2, next_run_at = $3 WHERE id = $1`, r.ID, r.Step, recent.Add(frequencyCap))
				return err
			}
			vars := map[string]string{}
			if code, ok := r.Context["discount_code"].(string); ok {
				vars["discount_code"] = code
			}
			if err := s.newMessage(ctx, tx, f.ID, r.Step, r.CustomerID, cu.Email, firstNonEmpty(baseLangOrEmpty(cu.Locale), current(ctx).PrimaryLocale), vars); err != nil {
				return err
			}
		case StepAddTag:
			if _, err := tx.Exec(ctx, `INSERT INTO customer_tags (store_id, customer_id, tag) SELECT $1, $2, $3
				WHERE NOT EXISTS (SELECT 1 FROM customer_tags WHERE customer_id = $2 AND lower(tag) = lower($3))`, tx.StoreID(), r.CustomerID, st.Value); err != nil {
				return err
			}
		case StepIssueDiscount:
			code, err := s.discounts.IssueCode(ctx, tx, "flow_"+f.ID.String()+"_"+strconv.Itoa(st.Percent), f.Name+" ("+strconv.Itoa(st.Percent)+"%)",
				st.Percent, time.Duration(st.Days)*24*time.Hour, "")
			if err != nil {
				return err
			}
			r.Context["discount_code"] = code
		case StepNotifyStaff:
			name := firstNonEmpty(cu.FirstName, cu.Email, "a customer")
			title := strings.ReplaceAll(st.Title, "{{first_name}}", name)
			if err := s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "marketing_staff", Title: title, Body: f.Name,
				Link: "/customers/" + r.CustomerID.String(), Permission: authz.CustomersView}); err != nil {
				return err
			}
		}
		r.Step++
	}
	return finish("done", "")
}

func baseLangOrEmpty(l string) string {
	if l == "" {
		return ""
	}
	return baseLang(l)
}

func (s *Service) condition(ctx context.Context, tx db.TenantTx, st Step, r run, consent string, orders int, spent int64) (bool, error) {
	started := r.CreatedAt
	switch st.Condition {
	case "not_ordered_since_start", "ordered_since_start":
		var ordered bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM orders WHERE customer_id = $1 AND created_at > $2 AND cancelled_at IS NULL)`,
			r.CustomerID, started).Scan(&ordered); err != nil {
			return false, err
		}
		return ordered == (st.Condition == "ordered_since_start"), nil
	case "is_subscribed":
		return consent == "subscribed", nil
	case "orders_count_gte":
		n, _ := strconv.Atoi(st.Value)
		return orders >= n, nil
	case "total_spent_gte":
		// the value is in the store currency; total_spent in minor units
		m, err := money.Parse(strings.TrimSpace(st.Value), current(ctx).Currency)
		if err != nil {
			return false, nil //nolint:nilerr // an unreadable amount never matches
		}
		return spent >= m.Amount, nil
	case "has_tag", "not_has_tag":
		var has bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM customer_tags WHERE customer_id = $1 AND lower(tag) = lower($2))`, r.CustomerID, st.Value).
			Scan(&has); err != nil {
			return false, err
		}
		return has == (st.Condition == "has_tag"), nil
	}
	return false, nil
}

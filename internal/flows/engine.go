package flows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	StorefrontURL func(handle string) string
	AdminURL      string
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	platform  *pgxpool.Pool // the sweeps (across stores)
	stores    *tenancy.Resolver
	authz     *authz.Service
	ids       *identity.Service
	orders    *orders.Service
	customers *customers.Service
	catalog   *catalog.Service
	inventory *inventory.Service
	discounts *discounts.Service
	notify    *notify.Service
	billing   *billing.Service
	jobs      *jobs.Client
	http      *netsafe.Client
	log       *slog.Logger
	now       func() time.Time
}

func NewService(cfg Config, tdb *db.TenantDB, platform *pgxpool.Pool, stores *tenancy.Resolver, az *authz.Service, idsvc *identity.Service,
	ord *orders.Service, cust *customers.Service, cat *catalog.Service, inv *inventory.Service, disc *discounts.Service, n *notify.Service,
	bill *billing.Service, jc *jobs.Client, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, platform: platform, stores: stores, authz: az, ids: idsvc, orders: ord, customers: cust, catalog: cat,
		inventory: inv, discounts: disc, notify: n, billing: bill, jobs: jc, log: log, now: time.Now,
		http: netsafe.New(netsafe.Options{Timeout: 10 * time.Second, NoRedirects: true})}
}

// SetClock and SetHTTP are for tests.
func (s *Service) SetClock(now func() time.Time) { s.now = now }
func (s *Service) SetHTTP(c *netsafe.Client)     { s.http = c }

// ---------- starting runs ----------

// RunArgs runs (or resumes) one workflow run.
type RunArgs struct {
	jobs.Store
	RunID uuid.UUID `json:"run_id"`
}

func (RunArgs) Kind() string { return "flows.run" }
func (RunArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3}
}

// Register adds the run worker.
func (s *Service) Register(workers *river.Workers) {
	jobs.AddStoreWorker(workers, s.tdb, func(ctx context.Context, tx db.TenantTx, job *river.Job[RunArgs]) error {
		return s.execute(ctx, tx.StoreID(), job.Args.RunID)
	})
}

// actorDepth: how deep in a chain of workflows an event is (an event a
// workflow's own action caused carries "workflow"/"<id>:<depth>").
func actorDepth(a outbox.Actor) (uuid.UUID, int) {
	if a.Type != "workflow" {
		return uuid.Nil, 0
	}
	id, d, _ := strings.Cut(a.ID, ":")
	n, _ := strconv.Atoi(d)
	wid, _ := uuid.Parse(id)
	return wid, n + 1
}

// Subscribe starts the workflows triggered by the store's events.
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("flows.trigger", "*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		var keys []string
		for _, t := range Triggers {
			for _, ev := range t.Events {
				if ev == e.Type {
					keys = append(keys, t.Key)
				}
			}
		}
		if len(keys) == 0 {
			return nil
		}
		if sample, err := e.SampleWork(ctx, tx); err != nil || sample {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, current_version_id, trigger_key, name FROM workflows WHERE status = 'active' AND trigger_key = ANY($1)
			AND current_version_id IS NOT NULL`, keys)
		if err != nil {
			return err
		}
		type wf struct {
			id, version uuid.UUID
			key, name   string
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (wf, error) {
			var w wf
			return w, r.Scan(&w.id, &w.version, &w.key, &w.name)
		})
		if err != nil || len(list) == 0 {
			return err
		}
		_, depth := actorDepth(e.Actor)
		evData := map[string]any{}
		_ = json.Unmarshal(e.Data, &evData)
		for _, w := range list {
			if depth > maxRunDepth {
				// A chain of workflows triggering each other: stop it here.
				if err := s.guardTripped(ctx, tx, w.id, w.name, "loop"); err != nil {
					return err
				}
				continue
			}
			eventID := e.ID
			if _, err := s.startRun(ctx, tx, w.id, w.version, w.key, e.Resource.Type, e.Resource.ID, &eventID, depth, false, evData); err != nil {
				return err
			}
		}
		return nil
	})
}

var errLimit = errors.New("flows: limit")

// startRun records a run and queues it, once per (version, event). The
// workflow's rate (100 a minute) and the plan's monthly runs are checked
// first.
func (s *Service) startRun(ctx context.Context, tx db.TenantTx, workflowID, versionID uuid.UUID, trigger, resType, resID string, eventID *uuid.UUID,
	depth int, test bool, evData map[string]any) (uuid.UUID, error) {
	if !test {
		var recent int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE workflow_id = $1 AND started_at > now() - interval '1 minute' AND NOT test`,
			workflowID).Scan(&recent); err != nil {
			return uuid.Nil, err
		}
		if recent >= maxRunsMinute {
			var name string
			_ = tx.QueryRow(ctx, `SELECT name FROM workflows WHERE id = $1`, workflowID).Scan(&name)
			return uuid.Nil, s.guardTripped(ctx, tx, workflowID, name, "rate")
		}
		if ok, err := s.withinPlan(ctx, tx); err != nil || !ok {
			return uuid.Nil, err
		}
	}
	id := ids.New()
	ctxRaw, _ := json.Marshal(map[string]any{"event": evData})
	tag, err := tx.Exec(ctx, `INSERT INTO workflow_runs (store_id, id, workflow_id, workflow_version_id, event_id, trigger_key, resource_type, resource_id, depth, test, context)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) ON CONFLICT DO NOTHING`, tx.StoreID(), id, workflowID, versionID, eventID, trigger, resType, resID,
		depth, test, ctxRaw)
	if err != nil {
		return uuid.Nil, err
	}
	if tag.RowsAffected() == 0 {
		return uuid.Nil, nil // already ran for this event
	}
	if _, err := jobs.InsertForStore(ctx, s.jobs, tx, RunArgs{Store: jobs.Store{ID: tx.StoreID()}, RunID: id}, nil); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// withinPlan: the month's runs are within the plan's limit (none started
// beyond it; the staff are told once).
func (s *Service) withinPlan(ctx context.Context, tx db.TenantTx) (bool, error) {
	if s.billing == nil {
		return true, nil
	}
	limit, err := s.billing.Limit(ctx, tx.StoreID(), "workflow_runs")
	if err != nil || limit <= 0 {
		return err == nil, err
	}
	var n int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE started_at >= date_trunc('month', now()) AND NOT test`).Scan(&n); err != nil {
		return false, err
	}
	if n < limit {
		return true, nil
	}
	if n == limit {
		_ = s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "workflow_limit", Title: "Workflows paused for this month",
			Body: "Your plan's workflow runs for the month are used up. Workflows start again next month, or upgrade your plan.",
			Link: s.cfg.AdminURL, Severity: "warning", Permission: authz.AutomationManage})
	}
	return false, nil
}

// guardTripped pauses a workflow that loops or runs away, and tells the staff.
func (s *Service) guardTripped(ctx context.Context, tx db.TenantTx, workflowID uuid.UUID, name, reason string) error {
	tag, err := tx.Exec(ctx, `UPDATE workflows SET status = 'paused', paused_reason = $2 WHERE id = $1 AND status = 'active'`, workflowID, reason)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	body := "It kept starting itself through its own changes (more than 3 in a row), so it was paused. Check its steps, then turn it on again."
	if reason == "rate" {
		body = "It ran more than 100 times in a minute, so it was paused. Check its trigger and steps, then turn it on again."
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "workflow.paused_by_guard", ResourceType: "workflow", ResourceID: workflowID.String(),
		Metadata: map[string]any{"reason": reason}}); err != nil {
		return err
	}
	return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "workflow_paused", Title: "Workflow paused: " + name, Body: body,
		Link: s.cfg.AdminURL + "/workflows/" + workflowID.String(), Severity: "critical", Permission: authz.AutomationManage})
}

// ---------- running ----------

type runRow struct {
	id, workflowID, versionID uuid.UUID
	trigger, resType, resID   string
	depth                     int
	test                      bool
	status                    string
	cursor                    []int
	context                   map[string]any
	def                       Definition
	name                      string
	activatedBy               *uuid.UUID
	seq                       int
}

// Execute runs a queued run now (the run job; tests call it directly).
func (s *Service) Execute(ctx context.Context, storeID, runID uuid.UUID) error {
	return s.execute(ctx, storeID, runID)
}

// execute runs a run from its cursor until it ends, fails or waits.
func (s *Service) execute(ctx context.Context, storeID, runID uuid.UUID) error {
	var r runRow
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var raw, cur, ctxRaw []byte
		err := tx.QueryRow(ctx, `SELECT r.id, r.workflow_id, r.workflow_version_id, r.trigger_key, r.resource_type, r.resource_id, r.depth, r.test, r.status,
			r.cursor, r.context, v.definition, w.name, w.activated_by, coalesce((SELECT max(seq) FROM workflow_run_steps x WHERE x.run_id = r.id), 0)
			FROM workflow_runs r JOIN workflow_versions v ON v.store_id = r.store_id AND v.id = r.workflow_version_id
			JOIN workflows w ON w.store_id = r.store_id AND w.id = r.workflow_id WHERE r.id = $1 FOR UPDATE OF r`, runID).
			Scan(&r.id, &r.workflowID, &r.versionID, &r.trigger, &r.resType, &r.resID, &r.depth, &r.test, &r.status, &cur, &ctxRaw, &raw, &r.name,
				&r.activatedBy, &r.seq)
		if err != nil {
			return err
		}
		_ = json.Unmarshal(cur, &r.cursor)
		_ = json.Unmarshal(ctxRaw, &r.context)
		return json.Unmarshal(raw, &r.def)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.status != "running" {
		return nil // finished, cancelled, or still waiting
	}
	x := &runner{s: s, storeID: storeID, run: &r}
	actx, data, err := s.prepare(ctx, storeID, &r)
	if err != nil {
		return x.finish(ctx, "failed", err.Error())
	}
	x.ctx = actx
	x.outputs = outputs(data)
	status, err := x.steps(r.def.Steps, data, nil, r.cursor) //nolint:contextcheck // the runner carries the run's context (x.ctx)
	switch {
	case err != nil:
		return x.finish(ctx, "failed", err.Error())
	case status == "waiting":
		return x.wait(ctx)
	default:
		return x.finish(ctx, "succeeded", "")
	}
}

// prepare loads the run's data and the context its actions run in: as the
// workflow ("Workflow: name" in the audit log), with the permissions of the
// staff member who turned it on, checked now.
func (s *Service) prepare(ctx context.Context, storeID uuid.UUID, r *runRow) (context.Context, Data, error) {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, nil, err
	}
	ctx = tenancy.NewContext(ctx, sc)
	if r.activatedBy == nil {
		return ctx, nil, errors.New("the workflow has no one to act as: turn it on again")
	}
	eff, err := s.authz.Effective(ctx, storeID, *r.activatedBy)
	if err != nil {
		return ctx, nil, errors.New("the staff member who turned this workflow on is no longer in the store: turn it on again")
	}
	if !eff.Has(authz.AutomationManage) {
		return ctx, nil, errors.New("the staff member who turned this workflow on can't manage workflows any more: turn it on again")
	}
	eff.ActorName = "Workflow: " + r.name
	ctx = authz.WithEffective(ctx, eff)
	ctx = audit.WithActor(ctx, audit.Actor{Type: "workflow", ID: fmt.Sprintf("%s:%d", r.workflowID, r.depth), Name: "Workflow: " + r.name})
	data, err := s.load(ctx, storeID, r)
	return ctx, data, err
}

type runner struct {
	s       *Service
	ctx     context.Context
	storeID uuid.UUID
	run     *runRow
	cursor  []int // where a wait resumes
	wakeAt  time.Time
	outputs map[string]any
}

// steps runs a list of steps. path is where this list sits (for a wait's
// cursor); resume is where to start inside it (a resumed run).
func (x *runner) steps(list []Step, d Data, path, resume []int) (string, error) {
	start := 0
	if len(resume) > 0 {
		start = resume[0]
	}
	for i := start; i < len(list); i++ {
		st := list[i]
		here := append(append([]int{}, path...), i)
		switch st.Type {
		case "condition":
			branch := 0
			var inner []int
			if len(resume) > 2 && resume[0] == i {
				// Resuming inside this branch: it was already decided.
				branch, inner = resume[1], resume[2:]
			} else {
				ok := Eval(*st.If, d)
				if !ok {
					branch = 1
				}
				if err := x.record(st, "succeeded", map[string]any{"if": st.If}, map[string]any{"result": ok}, ""); err != nil {
					return "", err
				}
			}
			next := st.Then
			if branch == 1 {
				next = st.Else
			}
			status, err := x.steps(next, d, append(here, branch), inner)
			if err != nil || status == "waiting" {
				return status, err
			}
		case "wait":
			if len(resume) > 0 && resume[0] == i+1 {
				continue
			}
			if x.run.test {
				// A test shows the whole path at once.
				if err := x.record(st, "skipped", map[string]any{"minutes": st.Minutes, "until": st.Until},
					map[string]any{"test": "a test run doesn't wait"}, ""); err != nil {
					return "", err
				}
				continue
			}
			x.wakeAt = x.s.wakeTime(x.ctx, st)
			x.cursor = append(append([]int{}, path...), i+1)
			if err := x.record(st, "waiting", map[string]any{"minutes": st.Minutes, "until": st.Until}, map[string]any{"wake_at": x.wakeAt}, ""); err != nil {
				return "", err
			}
			return "waiting", nil
		case "foreach":
			v, _ := d.lookup(st.Over)
			items, _ := v.([]any)
			if len(items) > maxLoopItems {
				items = items[:maxLoopItems]
			}
			if err := x.record(st, "succeeded", map[string]any{"over": st.Over}, map[string]any{"items": len(items)}, ""); err != nil {
				return "", err
			}
			for _, item := range items {
				if _, err := x.steps(st.Do, d.with("item", item), append(here, -1), nil); err != nil {
					return "", err
				}
			}
		case "action":
			params := renderParams(st.Params, d)
			if x.run.test {
				if err := x.record(st, "skipped", params, map[string]any{"test": "a test run doesn't act"}, ""); err != nil {
					return "", err
				}
				continue
			}
			out, err := x.s.act(x.ctx, x.run, st.Action, params, d)
			if err != nil {
				_ = x.record(st, "failed", params, out, err.Error())
				return "", fmt.Errorf("%s: %w", firstNonEmpty(st.Name, st.Action), err)
			}
			if err := x.record(st, "succeeded", params, out, ""); err != nil {
				return "", err
			}
			outputs(d)[st.ID] = out
		}
		resume = nil
	}
	return "done", nil
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// wakeTime: after the wait's minutes, or the next time it's Until o'clock
// in the store's time zone.
func (s *Service) wakeTime(ctx context.Context, st Step) time.Time {
	now := s.now()
	if st.Until == "" {
		return now.Add(time.Duration(st.Minutes) * time.Minute)
	}
	loc := storeLocation(ctx)
	var h, m int
	_, _ = fmt.Sscanf(st.Until, "%d:%d", &h, &m)
	local := now.In(loc)
	at := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, loc)
	if !at.After(local) {
		at = at.AddDate(0, 0, 1)
	}
	return at
}

func storeLocation(ctx context.Context) *time.Location {
	sc, _ := tenancy.FromContext(ctx)
	if loc, err := time.LoadLocation(sc.Timezone); err == nil && sc.Timezone != "" {
		return loc
	}
	return time.UTC
}

func (x *runner) record(st Step, status string, in, out map[string]any, errText string) error {
	x.run.seq++
	inRaw, _ := json.Marshal(nonNilMap(in))
	outRaw, _ := json.Marshal(nonNilMap(out))
	var e *string
	if errText != "" {
		e = &errText
	}
	return x.s.tdb.WithStore(context.WithoutCancel(x.ctx), x.storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(x.ctx, `INSERT INTO workflow_run_steps (store_id, run_id, seq, step_id, kind, name, status, input, output, error)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, tx.StoreID(), x.run.id, x.run.seq, st.ID, st.Type, firstNonEmpty(st.Name, st.Action), status,
			inRaw, outRaw, e)
		return err
	})
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func (x *runner) finish(ctx context.Context, status, errText string) error {
	var e *string
	if errText != "" {
		e = &errText
	}
	return x.s.tdb.WithStore(context.WithoutCancel(ctx), x.storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE workflow_runs SET status = $2, error = $3, finished_at = now(), wake_at = NULL WHERE id = $1`, x.run.id, status, e)
		return err
	})
}

func (x *runner) wait(ctx context.Context) error {
	cur, _ := json.Marshal(x.cursor)
	// Earlier actions' outputs stay usable after the wait.
	x.run.context["steps"] = x.outputs
	raw, _ := json.Marshal(x.run.context)
	return x.s.tdb.WithStore(context.WithoutCancel(ctx), x.storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE workflow_runs SET status = 'waiting', cursor = $2, wake_at = $3, context = $4 WHERE id = $1`, x.run.id, cur, x.wakeAt, raw)
		return err
	})
}

// outputs: the actions' outputs so far ({{steps.<id>.<key>}}).
func outputs(d Data) map[string]any {
	m, ok := d["steps"].(map[string]any)
	if !ok {
		m = map[string]any{}
		d["steps"] = m
	}
	return m
}

// ---------- data ----------

// load gives the run its data: the trigger's record as it is now, the shop,
// the time, and the event's own details.
func (s *Service) load(ctx context.Context, storeID uuid.UUID, r *runRow) (Data, error) {
	sc, _ := tenancy.FromContext(ctx)
	d := Data{"shop": map[string]any{"name": sc.Name, "currency": sc.Currency, "handle": sc.Handle}, "now": s.now().UTC().Format(time.RFC3339)}
	if ev, ok := r.context["event"].(map[string]any); ok {
		d["event"] = ev
	}
	if prev, ok := r.context["steps"].(map[string]any); ok {
		d["steps"] = prev
	}
	if r.resType == "" || r.resType == "none" {
		return d, nil
	}
	id, perr := uuid.Parse(r.resID)
	if perr != nil {
		return d, nil //nolint:nilerr // a run without a record (schedule, manual on nothing)
	}
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		switch r.resType {
		case "order":
			return s.loadOrder(ctx, tx, id, d)
		case "return":
			var orderID uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT order_id FROM returns WHERE id = $1`, id).Scan(&orderID); err != nil {
				return err
			}
			return s.loadOrder(ctx, tx, orderID, d)
		case "customer":
			c, err := s.customers.Get(ctx, id)
			if err != nil {
				return err
			}
			d["customer"] = toData(c)
		case "product":
			p, err := s.catalog.Get(ctx, id)
			if err != nil {
				return err
			}
			pd := toData(p)
			total := 0.0
			if vs, ok := pd["variants"].([]any); ok {
				for _, v := range vs {
					if n, ok := v.(map[string]any)["inventory_quantity"].(float64); ok {
						total += n
					}
				}
			}
			pd["total_inventory"] = total
			d["product"] = pd
		case "inventory_item":
			inv := map[string]any{}
			var sku, product, variant string
			var productID uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT v.sku, p.title, v.title, p.id FROM inventory_items i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
				JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id WHERE i.id = $1`, id).Scan(&sku, &product, &variant, &productID); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT l.id, l.name, lv.available FROM inventory_levels lv JOIN locations l ON l.store_id = lv.store_id AND l.id = lv.location_id
				WHERE lv.inventory_item_id = $1 ORDER BY l.position, l.name`, id)
			if err != nil {
				return err
			}
			var levels []any
			total := 0
			for rows.Next() {
				var lid uuid.UUID
				var name string
				var avail int
				if err := rows.Scan(&lid, &name, &avail); err != nil {
					rows.Close()
					return err
				}
				total += avail
				levels = append(levels, map[string]any{"location_id": lid.String(), "name": name, "available": float64(avail)})
			}
			rows.Close()
			inv["sku"], inv["product_title"], inv["variant_title"], inv["product_id"] = sku, product, variant, productID.String()
			inv["available"], inv["locations"], inv["inventory_item_id"] = float64(total), levels, id.String()
			d["inventory"] = inv
			// Product actions work on the item's product.
			if p, err := s.catalog.Get(ctx, productID); err == nil {
				d["product"] = toData(p)
			}
		case "checkout":
			var email, phone, token, currency string
			var total int64
			var items int
			if err := tx.QueryRow(ctx, `SELECT coalesce(email, ''), coalesce(phone, ''), token, currency, total, jsonb_array_length(line_items)
				FROM checkouts WHERE id = $1`, id).Scan(&email, &phone, &token, &currency, &total, &items); err != nil {
				return err
			}
			link := ""
			if s.cfg.StorefrontURL != nil {
				link = storelinks.For(sc, s.cfg.StorefrontURL(sc.Handle)).HostedURL("/checkouts/" + token)
			}
			d["checkout"] = map[string]any{"email": email, "phone": phone, "currency": currency, "total": decimalString(total, currency),
				"items": float64(items), "recovery_url": link, "id": id.String()}
		}
		return nil
	})
	return d, err
}

func (s *Service) loadOrder(ctx context.Context, tx db.TenantTx, id uuid.UUID, d Data) error {
	o, err := s.orders.LoadSystem(ctx, tx, id)
	if err != nil {
		return err
	}
	od := toData(o)
	d["order"] = od
	if ev, ok := d["event"].(map[string]any); ok {
		if fid, ok := ev["fulfillment_id"].(string); ok {
			if fs, ok := od["fulfillments"].([]any); ok {
				for _, f := range fs {
					if fm, ok := f.(map[string]any); ok && fm["id"] == fid {
						d["fulfillment"] = fm
					}
				}
			}
		}
	}
	if cid := o.CustomerID(); cid != nil {
		if c, err := s.customers.Get(ctx, *cid); err == nil {
			d["customer"] = toData(c)
		}
	}
	return nil
}

func decimalString(v int64, currency string) string {
	dec := 2
	switch currency {
	case "KWD", "BHD", "OMR", "JOD", "TND", "LYD", "IQD":
		dec = 3
	}
	p := int64(1)
	for i := 0; i < dec; i++ {
		p *= 10
	}
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	return fmt.Sprintf("%s%d.%0*d", sign, v/p, dec, v%p)
}

// ---------- sweeps ----------

// SweepArgs: every minute, resume runs whose wait is over, start scheduled
// workflows, pick up abandoned checkouts, and drop runs older than 30 days.
type SweepArgs struct{}

func (SweepArgs) Kind() string { return "flows.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Flows *Service
}

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	return w.Flows.Sweep(ctx)
}

func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true})
}

// Sweep does the minute's work (tests call it directly).
func (s *Service) Sweep(ctx context.Context) error {
	// Waits that are over.
	rows, err := s.platform.Query(ctx, `SELECT store_id, id FROM workflow_runs WHERE status = 'waiting' AND wake_at <= now() ORDER BY wake_at LIMIT 1000`)
	if err != nil {
		return err
	}
	type pair struct{ store, id uuid.UUID }
	due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		return p, r.Scan(&p.store, &p.id)
	})
	if err != nil {
		return err
	}
	for _, p := range due {
		if err := s.tdb.WithStore(ctx, p.store, func(tx db.TenantTx) error {
			tag, err := tx.Exec(ctx, `UPDATE workflow_runs SET status = 'running', wake_at = NULL WHERE id = $1 AND status = 'waiting'`, p.id)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			_, err = jobs.InsertForStore(ctx, s.jobs, tx, RunArgs{Store: jobs.Store{ID: p.store}, RunID: p.id}, nil)
			return err
		}); err != nil {
			s.log.WarnContext(ctx, "workflow resume", slog.Any("error", err))
		}
	}
	// Scheduled workflows that are due, and abandoned checkouts.
	rows, err = s.platform.Query(ctx, `SELECT DISTINCT store_id FROM workflows WHERE status = 'active'
		AND ((trigger_key = 'schedule' AND next_run_at <= now()) OR trigger_key = 'checkout_abandoned')`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, st := range stores {
		if err := s.sweepStore(ctx, st); err != nil {
			s.log.WarnContext(ctx, "workflow sweep", slog.String("store", st.String()), slog.Any("error", err))
		}
	}
	// Runs are kept 30 days.
	_, err = s.platform.Exec(ctx, `DELETE FROM workflow_runs WHERE started_at < now() - interval '30 days' AND status NOT IN ('running', 'waiting')`)
	return err
}

func (s *Service) sweepStore(ctx context.Context, storeID uuid.UUID) error {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(ctx, sc)
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT w.id, w.current_version_id, w.trigger_key, v.definition, w.seen_until FROM workflows w
			JOIN workflow_versions v ON v.store_id = w.store_id AND v.id = w.current_version_id
			WHERE w.status = 'active' AND ((w.trigger_key = 'schedule' AND w.next_run_at <= now()) OR w.trigger_key = 'checkout_abandoned')
			FOR UPDATE OF w SKIP LOCKED`)
		if err != nil {
			return err
		}
		type wf struct {
			id, version uuid.UUID
			key         string
			def         Definition
			seen        *time.Time
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (wf, error) {
			var w wf
			var raw []byte
			if err := r.Scan(&w.id, &w.version, &w.key, &raw, &w.seen); err != nil {
				return w, err
			}
			return w, json.Unmarshal(raw, &w.def)
		})
		if err != nil {
			return err
		}
		for _, w := range list {
			if w.key == "schedule" {
				if _, err := s.startRun(ctx, tx, w.id, w.version, "schedule", "none", "", nil, 0, false, nil); err != nil && !errors.Is(err, errLimit) {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE workflows SET next_run_at = $2 WHERE id = $1`, w.id, nextRun(w.def.Trigger, s.now(), storeLocation(ctx))); err != nil {
					return err
				}
				continue
			}
			// Checkouts abandoned since the last look (the first look starts now).
			since := s.now()
			if w.seen != nil {
				since = *w.seen
			}
			crow, err := tx.Query(ctx, `SELECT id, abandoned_at FROM checkouts WHERE abandoned_at > $1 AND status = 'open' ORDER BY abandoned_at LIMIT 200`, since)
			if err != nil {
				return err
			}
			type co struct {
				id uuid.UUID
				at time.Time
			}
			cos, err := pgx.CollectRows(crow, func(r pgx.CollectableRow) (co, error) {
				var c co
				return c, r.Scan(&c.id, &c.at)
			})
			if err != nil {
				return err
			}
			seen := since
			for _, c := range cos {
				// One run per checkout and version: the checkout's id is the "event".
				cid := c.id
				if _, err := s.startRun(ctx, tx, w.id, w.version, "checkout_abandoned", "checkout", c.id.String(), &cid, 0, false, nil); err != nil {
					return err
				}
				seen = c.at
			}
			if _, err := tx.Exec(ctx, `UPDATE workflows SET seen_until = $2 WHERE id = $1`, w.id, seen); err != nil {
				return err
			}
		}
		return nil
	})
}

// nextRun: the next time a schedule fires after now.
func nextRun(t Trigger, now time.Time, loc *time.Location) time.Time {
	local := now.In(loc)
	if t.Every == "hour" {
		return local.Truncate(time.Hour).Add(time.Hour)
	}
	var h, m int
	_, _ = fmt.Sscanf(t.At, "%d:%d", &h, &m)
	at := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, loc)
	if t.Every == "week" {
		at = at.AddDate(0, 0, (t.Weekday-int(at.Weekday())+7)%7)
		if !at.After(local) {
			at = at.AddDate(0, 0, 7)
		}
		return at
	}
	if !at.After(local) {
		at = at.AddDate(0, 0, 1)
	}
	return at
}

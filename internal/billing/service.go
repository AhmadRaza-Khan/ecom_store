// Package billing is how Sooquna gets paid (specs 29). This stage implements plans,
// limits and trials; charging (gateway, invoices, dunning) arrives in phase 4.
package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/billing/billingdb"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/clock"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

const (
	DefaultTrialDays = 30 // one month (business decision 2026-11-01)
	planCacheTTL     = 5 * time.Minute
	// Stores created before billing existed get this plan's limits.
	fallbackPlan = "basic"
	// TrialPlan is the only plan with a free trial: every new store (and a
	// development store handed to its client) starts on it, whichever plan
	// the sign-up link named. Grow and Advanced are paid from day one; a
	// trialing store can move to them any time by paying.
	TrialPlan = "basic"
	devPlan   = "development"
)

var ErrTooManyTrials = errs.Forbidden("trial_limit",
	"You already have 3 stores on a free trial. Choose a plan for one of them or contact support.")

// Plan is a plan with its features and limits.
type Plan struct {
	ID         uuid.UUID        `json:"id"`
	Key        string           `json:"key"`
	Name       string           `json:"name"`
	Interval   string           `json:"interval"`
	PriceMinor int64            `json:"price_minor"`
	Currency   string           `json:"currency"`
	Features   map[string]bool  `json:"features"`
	Limits     map[string]int64 `json:"limits"`
}

func toPlan(p billingdb.Plan) Plan {
	out := Plan{ID: p.ID, Key: p.Key, Name: p.Name, Interval: p.Interval, PriceMinor: p.PriceMinor, Currency: p.Currency,
		Features: map[string]bool{}, Limits: map[string]int64{}}
	_ = json.Unmarshal(p.Features, &out.Features)
	_ = json.Unmarshal(p.Limits, &out.Limits)
	return out
}

// Notifier tells the store's staff about billing events (module 23).
type Notifier interface {
	NotifyOwner(ctx context.Context, storeID uuid.UUID, typ string, vars map[string]string) error
}

type Service struct {
	pool      *pgxpool.Pool // sooquna_platform
	rc        redis.Cmdable
	clock     clock.Clock
	log       *slog.Logger
	TrialDays int
	notifier  Notifier
	cfg       Config
	gw        Gateway // fixed gateway (tests); otherwise src
	src       *gatewaySource
	stores    StoreCache
	pdf       PDFRenderer
}

func NewService(pool *pgxpool.Pool, rc redis.Cmdable, log *slog.Logger) *Service {
	return &Service{pool: pool, rc: rc, clock: clock.Real{}, log: log, TrialDays: DefaultTrialDays, cfg: Config{}.withDefaults()}
}

func (s *Service) SetNotifier(n Notifier) { s.notifier = n }

func (s *Service) PublicPlans(ctx context.Context) ([]Plan, error) {
	rows, err := billingdb.New(s.pool).ListPublicPlans(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Plan, len(rows))
	for i, r := range rows {
		out[i] = toPlan(r)
	}
	return out, nil
}

// ErrPlanUnavailable: a plan that isn't on sale (unknown, retired, internal).
var ErrPlanUnavailable = errs.Invalid("invalid_plan", "This plan isn't available. Choose another plan.",
	errs.FieldError{Field: "plan", Code: "unavailable"})

// CheckPlan reports whether a new store can start on planKey (store creation
// checks before it queues provisioning).
func (s *Service) CheckPlan(ctx context.Context, planKey string) error {
	p, err := billingdb.New(s.pool).GetPlanByKey(ctx, planKey)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!p.Active || !p.VisiblePublic)) {
		return ErrPlanUnavailable
	}
	return err
}

// Subscription is a store's plan and trial state.
type Subscription struct {
	Status        string     `json:"status"`
	Plan          Plan       `json:"plan"`
	TrialEndsAt   *time.Time `json:"trial_ends_at,omitempty"`
	TrialDaysLeft *int       `json:"trial_days_left,omitempty"`
	PeriodEnd     time.Time  `json:"current_period_end"`
	Version       int32      `json:"version"`
}

// CanStartTrial enforces max concurrent trials per organization (specs 06 §7).
func (s *Service) CanStartTrial(ctx context.Context, q *billingdb.Queries, orgID uuid.UUID) error {
	if err := q.LockOrgForTrial(ctx, orgID); err != nil {
		return err
	}
	n, err := q.CountActiveTrialsOfOrg(ctx, &orgID)
	if err != nil {
		return err
	}
	plan, err := q.GetPlanByKey(ctx, fallbackPlan)
	if err != nil {
		return err
	}
	if n >= toPlan(plan).Limits["concurrent_trials"] {
		return ErrTooManyTrials
	}
	return nil
}

// StartSubscription opens the store's subscription in tx (idempotent: an
// existing subscription is returned unchanged). Development stores get the
// free development plan; others a trial of the chosen plan.
func (s *Service) StartSubscription(ctx context.Context, tx pgx.Tx, storeID uuid.UUID, planKey string, development bool) error {
	q := billingdb.New(tx)
	if development {
		planKey = devPlan
	}
	if planKey == "" {
		planKey = fallbackPlan
	}
	plan, err := q.GetPlanByKey(ctx, planKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.Invalid("invalid_plan", "Unknown plan.")
	}
	if err != nil {
		return err
	}
	// The plan comes from the signup link (the website's pricing page): only
	// plans on sale can start a trial, never e.g. the development plan.
	if !development && (!plan.Active || !plan.VisiblePublic) {
		return ErrPlanUnavailable
	}
	now := s.clock.Now()
	status := billingdb.SubscriptionStatusTrialing
	end := now.AddDate(0, 0, s.TrialDays)
	trialEnd := &end
	if development {
		status, trialEnd, end = billingdb.SubscriptionStatusActive, nil, now.AddDate(100, 0, 0)
	}
	_, err = q.InsertSubscription(ctx, billingdb.InsertSubscriptionParams{
		ID: ids.New(), StoreID: storeID, PlanID: plan.ID, Status: status,
		CurrentPeriodStart: now, CurrentPeriodEnd: end, TrialEndsAt: trialEnd,
	})
	if err != nil {
		return fmt.Errorf("billing: start subscription: %w", err)
	}
	return s.rc.Del(ctx, planKeyFor(storeID)).Err()
}

// ConvertDevelopment moves a transferred development store onto a trial of
// TrialPlan (05 §4); the plan named in the transfer can be chosen, and paid
// for, from the trial.
func (s *Service) ConvertDevelopment(ctx context.Context, tx pgx.Tx, storeID uuid.UUID, _ string) error {
	q := billingdb.New(tx)
	plan, err := q.GetPlanByKey(ctx, TrialPlan)
	if err != nil {
		return errs.Invalid("invalid_plan", "Unknown plan.")
	}
	now := s.clock.Now()
	end := now.AddDate(0, 0, s.TrialDays)
	if _, err := q.ChangeSubscriptionPlan(ctx, billingdb.ChangeSubscriptionPlanParams{StoreID: storeID, PlanID: plan.ID,
		Status: billingdb.SubscriptionStatusTrialing, TrialEndsAt: &end, CurrentPeriodStart: now, CurrentPeriodEnd: end}); err != nil {
		return err
	}
	return s.rc.Del(ctx, planKeyFor(storeID)).Err()
}

// InvalidatePlan drops the cached plan; call it after the transaction that
// changed the subscription commits (a reader could re-cache the old plan
// between an in-transaction delete and the commit).
func (s *Service) InvalidatePlan(ctx context.Context, storeID uuid.UUID) {
	_ = s.rc.Del(ctx, planKeyFor(storeID)).Err()
}

func (s *Service) Subscription(ctx context.Context, storeID uuid.UUID) (Subscription, error) {
	q := billingdb.New(s.pool)
	sub, err := q.GetSubscriptionByStore(ctx, storeID)
	if errors.Is(err, pgx.ErrNoRows) {
		p, err := s.PlanFor(ctx, storeID)
		return Subscription{Status: "active", Plan: p}, err
	}
	if err != nil {
		return Subscription{}, err
	}
	plan, err := q.GetPlan(ctx, sub.PlanID)
	if err != nil {
		return Subscription{}, err
	}
	out := Subscription{Status: string(sub.Status), Plan: toPlan(plan), TrialEndsAt: sub.TrialEndsAt, PeriodEnd: sub.CurrentPeriodEnd, Version: sub.Version}
	if sub.Status == billingdb.SubscriptionStatusTrialing && sub.TrialEndsAt != nil {
		days := int(time.Until(*sub.TrialEndsAt).Hours()/24 + 0.999)
		days = max(days, 0)
		out.TrialDaysLeft = &days
	}
	return out, nil
}

func planKeyFor(storeID uuid.UUID) string { return cache.ForStore(storeID).Key("plan") }

// PlanFor returns the store's plan (cached; limits are checked on hot paths).
func (s *Service) PlanFor(ctx context.Context, storeID uuid.UUID) (Plan, error) {
	if raw, err := s.rc.Get(ctx, planKeyFor(storeID)).Bytes(); err == nil {
		var p Plan
		if json.Unmarshal(raw, &p) == nil {
			return p, nil
		}
	}
	q := billingdb.New(s.pool)
	var row billingdb.Plan
	sub, err := q.GetSubscriptionByStore(ctx, storeID)
	switch {
	case err == nil:
		row, err = q.GetPlan(ctx, sub.PlanID)
	case errors.Is(err, pgx.ErrNoRows):
		row, err = q.GetPlanByKey(ctx, fallbackPlan)
	}
	if err != nil {
		return Plan{}, err
	}
	p := toPlan(row)
	if raw, err := json.Marshal(p); err == nil {
		_ = s.rc.Set(ctx, planKeyFor(storeID), raw, planCacheTTL).Err()
	}
	return p, nil
}

// Has reports a plan feature (e.g. "custom_roles").
func (s *Service) Has(ctx context.Context, storeID uuid.UUID, feature string) (bool, error) {
	p, err := s.PlanFor(ctx, storeID)
	return p.Features[feature], err
}

// Limit returns a numeric plan limit (e.g. "staff_seats").
func (s *Service) Limit(ctx context.Context, storeID uuid.UUID, key string) (int64, error) {
	p, err := s.PlanFor(ctx, storeID)
	return p.Limits[key], err
}

// ---------- adapters for other modules ----------

// CustomRolesAllowed implements authz.PlanFeatures.
func (s *Service) CustomRolesAllowed(ctx context.Context, storeID uuid.UUID) (bool, error) {
	return s.Has(ctx, storeID, "custom_roles")
}

// StaffSeats implements authz.PlanFeatures (staff accounts besides the owner).
func (s *Service) StaffSeats(ctx context.Context, storeID uuid.UUID) (int, error) {
	n, err := s.Limit(ctx, storeID, "staff_seats")
	return int(n), err
}

// StorageBytes implements media.Quotas.
func (s *Service) StorageBytes(ctx context.Context, storeID uuid.UUID) (int64, error) {
	gb, err := s.Limit(ctx, storeID, "files_gb")
	return gb << 30, err
}

// ---------- trial reminders (worker) ----------

type TrialRemindersArgs struct{}

func (TrialRemindersArgs) Kind() string { return "billing.trial_reminders" }

// TrialRemindersWorker emails/notifies owners 3 days and 1 day before a trial
// ends, and when it ends. Freezing after the trial is a business switch that
// needs paid plans (phase 4), so the store keeps working meanwhile.
type TrialRemindersWorker struct {
	river.WorkerDefaults[TrialRemindersArgs]
	Billing *Service
}

func (w *TrialRemindersWorker) Work(ctx context.Context, _ *river.Job[TrialRemindersArgs]) error {
	s := w.Billing
	q := billingdb.New(s.pool)
	rows, err := q.TrialsNeedingAction(ctx)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	for _, r := range rows {
		step, typ := int32(1), "trial_ending"
		switch {
		case !r.TrialEndsAt.After(now):
			step, typ = 3, "trial_ended"
		case r.TrialEndsAt.Sub(now) <= 24*time.Hour:
			step = 2
		}
		if s.notifier != nil {
			days := fmt.Sprint(max(int(r.TrialEndsAt.Sub(now).Hours()/24+0.999), 0))
			if err := s.notifier.NotifyOwner(ctx, r.StoreID, typ, map[string]string{"store": r.StoreName, "days": days,
				"event": fmt.Sprintf("%s:%d", r.ID, step)}); err != nil {
				s.log.WarnContext(ctx, "trial reminder failed", slog.String("store_id", r.StoreID.String()), slog.Any("error", err))
				continue
			}
		}
		if err := q.SetTrialReminders(ctx, billingdb.SetTrialRemindersParams{ID: r.ID, TrialRemindersSent: step}); err != nil {
			return err
		}
	}
	return nil
}

func TrialRemindersJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return TrialRemindersArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// ---------- HTTP ----------

// PublicPlansHandler serves GET /public/v1/plans (marketing site, signup).
func (s *Service) PublicPlansHandler(w http.ResponseWriter, r *http.Request) {
	plans, err := s.PublicPlans(r.Context())
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": plans})
}

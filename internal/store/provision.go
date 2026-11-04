package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/store/storedb"
)

// ProvisionArgs runs the store.provision job (specs 06 §2).
type ProvisionArgs struct {
	jobs.Store
}

func (ProvisionArgs) Kind() string { return "store.provision" }
func (ProvisionArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// ProvisionParams is the wizard input kept with the provisioning record.
type ProvisionParams struct {
	ThemeKey    string     `json:"theme_key"`
	Color       string     `json:"color"`
	LogoAssetID *uuid.UUID `json:"logo_asset_id"`
	SeedDemo    bool       `json:"seed_demo"`
	Industry    string     `json:"industry"` // the sample data set (specs 32)
	Plan        string     `json:"plan"`
	Development bool       `json:"development"`
}

// Step is one idempotent provisioning step. Steps run in order; each is
// recorded when done, so a restarted job resumes where it stopped and never
// repeats completed work (specs 06 §8: kill-and-restart without duplicates).
type Step struct {
	Name string
	Run  func(ctx context.Context, st storedb.Store, p ProvisionParams) error
}

// RegisterStep adds a step contributed by a later module (theme install,
// default location, tax defaults, ...), before the final activation.
func (s *Service) RegisterStep(step Step) {
	s.steps = append(s.steps[:len(s.steps)-1], step, s.steps[len(s.steps)-1])
}

func (s *Service) defaultSteps() []Step {
	return []Step{
		{Name: "domain", Run: s.stepDomain},
		{Name: "subscription", Run: s.stepSubscription},
		{Name: "activate", Run: s.stepActivate}, // always last
	}
}

func (s *Service) stepDomain(ctx context.Context, st storedb.Store, _ ProvisionParams) error {
	host := s.StorefrontHost(st.Handle)
	if err := storedb.New(s.platform).InsertDomainIndex(ctx, storedb.InsertDomainIndexParams{Hostname: host, StoreID: st.ID, IsPrimary: true}); err != nil {
		return err
	}
	return s.stores.InvalidateHost(ctx, host)
}

// stepSubscription starts the store's free trial, always of billing.TrialPlan
// (Basic): the plan the sign-up link named is chosen, and paid for, from the
// trial. Development stores get the development plan.
func (s *Service) stepSubscription(ctx context.Context, st storedb.Store, _ ProvisionParams) error {
	return pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		return s.billing.StartSubscription(ctx, tx, st.ID, billing.TrialPlan, st.IsDevelopment)
	})
}

// stepActivate opens the store for its owner and sends the welcome.
func (s *Service) stepActivate(ctx context.Context, st storedb.Store, _ ProvisionParams) error {
	status := storedb.StoreStatusTrial
	if st.IsDevelopment {
		status = storedb.StoreStatusActive
	}
	if err := storedb.New(s.platform).SetStoreStatus(ctx, storedb.SetStoreStatusParams{ID: st.ID, Status: status}); err != nil {
		return err
	}
	_ = s.stores.InvalidateStore(ctx, st.ID)
	if s.notify != nil && !st.IsDevelopment {
		if err := s.notify.NotifyOwner(ctx, st.ID, "store_welcome", map[string]string{"event": st.ID.String()}); err != nil {
			s.log.WarnContext(ctx, "welcome notification failed", slog.Any("error", err))
		}
	}
	return nil
}

// ---------- worker ----------

type ProvisionWorker struct {
	river.WorkerDefaults[ProvisionArgs]
	Store *Service
}

func (w *ProvisionWorker) Timeout(*river.Job[ProvisionArgs]) time.Duration { return 5 * time.Minute }

func (w *ProvisionWorker) Work(ctx context.Context, job *river.Job[ProvisionArgs]) error {
	return w.Store.provision(ctx, job.Args.ID, job.Attempt)
}

type stepState struct {
	DoneAt *time.Time `json:"done_at,omitempty"`
	Error  string     `json:"error,omitempty"`
}

func (s *Service) provision(ctx context.Context, storeID uuid.UUID, attempt int) error {
	st, err := storedb.New(s.platform).GetStore(ctx, storeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var prov storedb.StoreProvisioning
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		prov, err = storedb.New(tx).GetProvisioning(ctx, storeID)
		return err
	}); err != nil {
		return err
	}
	if prov.FinishedAt != nil {
		return nil
	}
	var params ProvisionParams
	_ = json.Unmarshal(prov.Params, &params)
	done := map[string]stepState{}
	_ = json.Unmarshal(prov.Steps, &done)

	for i, step := range s.steps {
		if done[step.Name].DoneAt != nil {
			continue
		}
		s.publishStep(ctx, storeID, step.Name, "running", i)
		if err := step.Run(ctx, st, params); err != nil {
			_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
				return storedb.New(tx).MarkStepFailed(ctx, storedb.MarkStepFailedParams{Step: step.Name, Error: err.Error(), StoreID: storeID})
			})
			s.publishStep(ctx, storeID, step.Name, "failed", i)
			if attempt >= 3 {
				s.log.ErrorContext(ctx, "store provisioning failing", slog.String("store_id", storeID.String()),
					slog.String("step", step.Name), slog.Int("attempt", attempt), slog.Any("error", err), slog.Bool("ops_alert", true))
			}
			return fmt.Errorf("provision step %s: %w", step.Name, err)
		}
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			return storedb.New(tx).MarkStepDone(ctx, storedb.MarkStepDoneParams{Step: step.Name, StoreID: storeID})
		}); err != nil {
			return err
		}
		s.publishStep(ctx, storeID, step.Name, "done", i)
	}
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return storedb.New(tx).FinishProvisioning(ctx, storeID)
	}); err != nil {
		return err
	}
	_ = events.Publish(ctx, s.rc, storeID, "provisioning.finished", map[string]string{"store_id": storeID.String()})
	return nil
}

func (s *Service) publishStep(ctx context.Context, storeID uuid.UUID, step, state string, index int) {
	_ = events.Publish(ctx, s.rc, storeID, "provisioning.step", map[string]any{
		"step": step, "state": state, "index": index, "total": len(s.steps)})
}

// ProvisioningStatus is the progress screen's data (also streamed as events).
type ProvisioningStatus struct {
	Finished bool               `json:"finished"`
	Steps    []ProvisioningStep `json:"steps"`
}

type ProvisioningStep struct {
	Name  string `json:"name"`
	State string `json:"state"` // pending | done | failed
	Error string `json:"error,omitempty"`
}

func (s *Service) Provisioning(ctx context.Context) (ProvisioningStatus, error) {
	id := storeID(ctx)
	var prov storedb.StoreProvisioning
	err := s.tdb.WithStore(ctx, id, func(tx db.TenantTx) error {
		var err error
		prov, err = storedb.New(tx).GetProvisioning(ctx, id)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ProvisioningStatus{Finished: true}, nil // stores created before provisioning existed
	}
	if err != nil {
		return ProvisioningStatus{}, wrap(err)
	}
	done := map[string]stepState{}
	_ = json.Unmarshal(prov.Steps, &done)
	out := ProvisioningStatus{Finished: prov.FinishedAt != nil}
	for _, step := range s.steps {
		ps := ProvisioningStep{Name: step.Name, State: "pending"}
		switch st := done[step.Name]; {
		case st.DoneAt != nil:
			ps.State = "done"
		case st.Error != "":
			ps.State, ps.Error = "failed", "retrying"
		}
		out.Steps = append(out.Steps, ps)
	}
	return out, nil
}

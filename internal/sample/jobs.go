package sample

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
)

// ---------- jobs ----------

// SeedArgs adds a batch's data.
type SeedArgs struct {
	jobs.Store
	BatchID   uuid.UUID `json:"batch_id"`
	BatchKind string    `json:"kind"`
	Options   Options   `json:"options"`
}

func (SeedArgs) Kind() string { return "sample.seed" }
func (SeedArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type SeedWorker struct {
	river.WorkerDefaults[SeedArgs]
	Sample *Service
}

func (w *SeedWorker) Timeout(*river.Job[SeedArgs]) time.Duration { return 2 * time.Hour }

func (w *SeedWorker) Work(ctx context.Context, job *river.Job[SeedArgs]) error {
	a := job.Args
	err := w.Sample.seed(ctx, a.ID, a.BatchID, a.BatchKind, a.Options)
	if err != nil && job.Attempt >= job.MaxAttempts {
		// Out of tries: take back what was added and say so.
		w.Sample.fail(ctx, a.ID, a.BatchID, err)
	}
	return err
}

func (s *Service) fail(ctx context.Context, storeID, batch uuid.UUID, cause error) {
	wctx, _, err := s.workCtx(ctx, storeID)
	if err == nil {
		err = s.clear(wctx, batch, false)
	}
	if err != nil {
		s.log.ErrorContext(ctx, "sample data: cleanup after failure", slog.Any("error", err))
	}
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE seed_batches SET status = 'failed', error = $2, finished_at = now(), version = version + 1 WHERE id = $1`,
			batch, truncate(cause.Error(), 1000))
		return err
	})
}

// RemoveArgs removes a batch's data.
type RemoveArgs struct {
	jobs.Store
	BatchID    uuid.UUID `json:"batch_id"`
	KeepEdited bool      `json:"keep_edited"`
}

func (RemoveArgs) Kind() string { return "sample.remove" }
func (RemoveArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type RemoveWorker struct {
	river.WorkerDefaults[RemoveArgs]
	Sample *Service
}

func (w *RemoveWorker) Timeout(*river.Job[RemoveArgs]) time.Duration { return 2 * time.Hour }

func (w *RemoveWorker) Work(ctx context.Context, job *river.Job[RemoveArgs]) error {
	a := job.Args
	err := w.Sample.remove(ctx, a.ID, a.BatchID, a.KeepEdited)
	if err != nil && job.Attempt >= job.MaxAttempts {
		// Back to "ready": the banner offers removal again.
		_ = w.Sample.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
			_, uerr := tx.Exec(ctx, `UPDATE seed_batches SET status = 'ready', error = $2, version = version + 1 WHERE id = $1 AND status = 'removing'`,
				a.BatchID, truncate(err.Error(), 1000))
			return uerr
		})
	}
	return err
}

// ReportsArgs re-applies "show sample data in reports" to the sample orders.
type ReportsArgs struct {
	jobs.Store
}

func (ReportsArgs) Kind() string { return "sample.reports" }
func (ReportsArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 5, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable,
		rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled, rivertype.JobStateRetryable}}}
}

type ReportsWorker struct {
	river.WorkerDefaults[ReportsArgs]
	Sample *Service
}

func (w *ReportsWorker) Work(ctx context.Context, job *river.Job[ReportsArgs]) error {
	ctx, _, err := w.Sample.workCtx(ctx, job.Args.ID)
	if err != nil {
		return err
	}
	return w.Sample.tdb.WithStore(ctx, job.Args.ID, func(tx db.TenantTx) error { return w.Sample.analytics.SyncSampleOrders(ctx, tx) })
}

// Register adds the workers (worker process).
func (s *Service) Register(workers *river.Workers) {
	river.AddWorker(workers, &SeedWorker{Sample: s})
	river.AddWorker(workers, &RemoveWorker{Sample: s})
	river.AddWorker(workers, &ReportsWorker{Sample: s})
}

// ---------- store wizard ----------

// ProvisioningStep queues the sample data the wizard asked for ("Start
// with sample products", specs 06 step 3); seeding runs as its own job so
// the store opens without waiting for it.
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "sample_data", Run: func(ctx context.Context, st storedb.Store, p store.ProvisionParams) error {
		if !p.SeedDemo {
			return nil
		}
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			if b, err := liveBatch(ctx, tx); err != nil || b != nil {
				return err // a resumed provisioning: already queued
			}
			id := ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO seed_batches (store_id, id, kind, industry) VALUES ($1, $2, 'merchant', $3)`,
				st.ID, id, IndustryOf(p.Industry)); err != nil {
				return err
			}
			_, err := jobs.InsertForStore(ctx, s.jobs, tx, SeedArgs{Store: jobs.Store{ID: st.ID}, BatchID: id, BatchKind: KindMerchant,
				Options: Options{Industry: p.Industry}}, nil)
			return err
		})
	}}
}

// ---------- HTTP ----------

// StoreRoutes mounts /sample-data.
func (s *Service) StoreRoutes(rt *authz.Router) {
	manage := authz.Decl{Permission: authz.SettingsGeneral}
	rt.Get("/sample-data", authz.Decl{AnyMember: true, NoAudit: true, Why: "the admin shows badges and the Home banner"}, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Status(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/sample-data", manage, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Industry string `json:"industry"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 1<<12); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		id, err := s.Start(r.Context(), KindMerchant, Options{Industry: in.Industry})
		respond(w, r, http.StatusAccepted, map[string]any{"batch_id": id, "status": "seeding"}, err)
	})
	rt.Delete("/sample-data", manage, func(w http.ResponseWriter, r *http.Request) {
		id, err := s.Remove(r.Context(), r.URL.Query().Get("keep_edited") != "false")
		respond(w, r, http.StatusAccepted, map[string]any{"batch_id": id, "status": "removing"}, err)
	})
	rt.Put("/sample-data/settings", manage, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ShowInReports bool `json:"show_in_reports"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 1<<12); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if err := s.SetShowInReports(r.Context(), in.ShowInReports); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Status(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, v)
}

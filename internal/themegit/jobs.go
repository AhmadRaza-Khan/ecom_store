package themegit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/github"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

// SyncArgs syncs one connection. One job at a time per connection: edits
// made while it waits are picked up by it, and edits made while it runs make
// it run again.
type SyncArgs struct {
	jobs.Store
	Connection uuid.UUID `json:"connection_id"`
}

func (SyncArgs) Kind() string { return "themegit.sync" }
func (SyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled,
		rivertype.JobStateRetryable}}}
}

// editDelay gathers a burst of admin edits into one commit.
const editDelay = 3 * time.Second

func (s *Service) enqueue(ctx context.Context, tx db.TenantTx, conn uuid.UUID, delay time.Duration) error {
	if s.jobs == nil {
		return nil
	}
	var opts *river.InsertOpts
	if delay > 0 {
		o := SyncArgs{}.InsertOpts()
		o.ScheduledAt = time.Now().Add(delay)
		opts = &o
	}
	_, err := jobs.InsertForStore(ctx, s.jobs, tx, SyncArgs{Store: jobs.Store{ID: tx.StoreID()}, Connection: conn}, opts)
	return err
}

// Subscribe commits admin changes: every theme change (editor, code editor,
// CLI, API) of a connected theme queues a sync, except GitHub sync's own.
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("themegit.commit_back", "theme.updated", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		if !s.Available() || e.Actor.ID == ActorID {
			return nil
		}
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a theme id
		}
		var conn uuid.UUID
		err = tx.QueryRow(ctx, `SELECT id FROM theme_git_connections WHERE theme_id = $1 AND status <> 'disconnected'`, id).Scan(&conn)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.enqueue(ctx, tx, conn, editDelay)
	})
}

// SyncWorker runs syncs, one at a time per connection.
type SyncWorker struct {
	river.WorkerDefaults[SyncArgs]
	Git *Service
}

func (w *SyncWorker) Timeout(*river.Job[SyncArgs]) time.Duration { return 10 * time.Minute }

func (w *SyncWorker) Work(ctx context.Context, job *river.Job[SyncArgs]) error {
	conn, err := w.Git.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	key := job.Args.Connection.String()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 47))`, key).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return river.JobSnooze(5 * time.Second) // another sync of it is running
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 47))`, key)
	}()
	_, err = w.Git.Sync(ctx, job.Args.ID, job.Args.Connection)
	if errors.Is(err, github.ErrNotFastForward) {
		return river.JobSnooze(2 * time.Second) // the branch moved: read it again
	}
	if err != nil {
		return err
	}
	// The theme changed while this ran (a new job couldn't be queued): run
	// again. After this sync's own theme writes, that's one quick check.
	var again bool
	if err := conn.QueryRow(ctx, `SELECT t.version <> c.theme_version FROM theme_git_connections c JOIN themes t ON t.id = c.theme_id
		WHERE c.id = $1 AND (c.status = 'connected' OR c.failed_files <> '[]'::jsonb)`, job.Args.Connection).Scan(&again); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if again {
		return river.JobSnooze(editDelay)
	}
	return nil
}

// SweepArgs: every few minutes every connection is checked, in case a
// webhook was missed (a sync with nothing new costs one GitHub request).
type SweepArgs struct{}

func (SweepArgs) Kind() string { return "themegit.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Git *Service
}

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	if !w.Git.Available() {
		return nil
	}
	return w.Git.queueWhere(ctx, `status <> 'disconnected'`)
}

func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{})
}

// queueWhere queues syncs for connections across stores.
func (s *Service) queueWhere(ctx context.Context, where string, args ...any) error {
	// nosemgrep: sql-string-concat -- where is one of this package's fixed conditions; values are $n parameters
	rows, err := s.pool.Query(ctx, `SELECT store_id, id FROM theme_git_connections WHERE `+where, args...)
	if err != nil {
		return err
	}
	type pair struct{ store, id uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		return p, r.Scan(&p.store, &p.id)
	})
	if err != nil || len(list) == 0 || s.jobs == nil {
		return err
	}
	params := make([]river.InsertManyParams, 0, len(list))
	for _, p := range list {
		params = append(params, river.InsertManyParams{Args: SyncArgs{Store: jobs.Store{ID: p.store}, Connection: p.id}})
	}
	_, err = s.jobs.InsertMany(ctx, params)
	return err
}

// ---------- webhooks ----------

var ErrSignature = errors.New("github: bad webhook signature")

// Webhook handles GitHub's events: pushes queue syncs of the branch's
// connections; installations removed or suspended stop theirs.
func (s *Service) Webhook(ctx context.Context, event string, body []byte, signature string) error {
	if !s.Available() || !github.ValidSignature(s.cfg.WebhookSecret, body, signature) {
		return ErrSignature
	}
	var p struct {
		Action       string `json:"action"`
		Ref          string `json:"ref"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		RepositoriesRemoved []struct {
			FullName string `json:"full_name"`
		} `json:"repositories_removed"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil //nolint:nilerr // not ours to understand
	}
	inst := p.Installation.ID
	switch event {
	case "push":
		branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
		if !ok {
			return nil
		}
		return s.queueWhere(ctx, `installation_id = $1 AND lower(repo) = lower($2) AND branch = $3 AND status <> 'disconnected'`,
			inst, p.Repository.FullName, branch)
	case "installation":
		switch p.Action {
		case "deleted", "suspend":
			if _, err := s.pool.Exec(ctx, `UPDATE github_installations SET suspended = true WHERE installation_id = $1`, inst); err != nil {
				return err
			}
			_, err := s.pool.Exec(ctx, `UPDATE theme_git_connections SET status = 'disconnected',
				last_error = 'The Sooquna app was removed or suspended on GitHub. Install it again, then reconnect.' WHERE installation_id = $1`, inst)
			return err
		case "unsuspend":
			if _, err := s.pool.Exec(ctx, `UPDATE github_installations SET suspended = false WHERE installation_id = $1`, inst); err != nil {
				return err
			}
			if _, err := s.pool.Exec(ctx, `UPDATE theme_git_connections SET status = 'connected', last_error = '' WHERE installation_id = $1
				AND status = 'disconnected'`, inst); err != nil {
				return err
			}
			return s.queueWhere(ctx, `installation_id = $1`, inst)
		}
	case "installation_repositories":
		for _, r := range p.RepositoriesRemoved {
			if _, err := s.pool.Exec(ctx, `UPDATE theme_git_connections SET status = 'error',
				last_error = 'The Sooquna app no longer has access to this repository on GitHub.' WHERE installation_id = $1 AND lower(repo) = lower($2)`,
				inst, r.FullName); err != nil {
				return err
			}
		}
	}
	return nil
}

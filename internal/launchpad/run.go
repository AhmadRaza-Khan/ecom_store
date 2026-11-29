package launchpad

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Running an event. The start (and the end) is one transaction: every
// change, in order, each in a savepoint so a failure names its step. When
// one fails the whole transaction rolls back — the store never shows the
// new theme with the old prices — and the event is marked failed with
// that step, for the staff to retry it or skip it. After the commit the
// store's page cache is dropped at once and its top pages are fetched
// again.

const (
	phaseStart = "start"
	phaseEnd   = "end"
)

var (
	errNotDue  = errors.New("launchpad: not due")
	ErrNotLive = errs.Conflict("launch_event_not_live", "This event isn't live.")
)

// Schedule checks the event and, without errors, schedules it.
func (s *Service) Schedule(ctx context.Context, id uuid.UUID) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	var e Event
	refused := false
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadEvent(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Status != "draft" && cur.Status != "scheduled" {
			return ErrLocked
		}
		if len(cur.Actions) == 0 {
			return errs.Invalid("no_changes", "Add at least one change first.")
		}
		if !cur.StartsAt.After(s.now()) {
			return fieldErr("starts_at", "past", "The start time has passed. Choose a later time, or start the event now.")
		}
		pf, err := s.check(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(pf.Errors) > 0 {
			refused = true // the check's result is kept: the event page shows it
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE launch_events SET status = 'scheduled', version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "launch_event.scheduled", ResourceType: "launch_event", ResourceID: id.String(),
			Metadata: map[string]any{"starts_at": cur.StartsAt, "ends_at": cur.EndsAt}}); err != nil {
			return err
		}
		e, err = loadEvent(ctx, tx, id, false)
		return err
	})
	if err == nil && refused {
		return Event{}, errPreflight
	}
	return e, err
}

var errPreflight = errs.Conflict("preflight_failed", "Fix the problems the check found first.")

// Unschedule takes a scheduled event back to draft.
func (s *Service) Unschedule(ctx context.Context, id uuid.UUID) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	var e Event
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE launch_events SET status = 'draft', version = version + 1 WHERE id = $1 AND status = 'scheduled'`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if _, err := loadEvent(ctx, tx, id, false); err != nil {
				return err
			}
			return ErrLocked
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "launch_event.unscheduled", ResourceType: "launch_event", ResourceID: id.String()}); err != nil {
			return err
		}
		e, err = loadEvent(ctx, tx, id, false)
		return err
	})
	return e, err
}

// StartNow runs the start straight away (a draft or a scheduled event, or
// a retry after a failed start).
func (s *Service) StartNow(ctx context.Context, id uuid.UUID) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	refused := false
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadEvent(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if len(cur.Actions) == 0 {
			return errs.Invalid("no_changes", "Add at least one change first.")
		}
		if cur.Status == "draft" {
			pf, err := s.check(ctx, tx, id)
			if err != nil {
				return err
			}
			refused = len(pf.Errors) > 0
		}
		return nil
	}); err != nil {
		return Event{}, err
	}
	if refused {
		return Event{}, errPreflight
	}
	if err := s.run(ctx, current(ctx).ID, id, phaseStart, true); err != nil && !errors.Is(err, errNotDue) {
		var se *stepError
		if !errors.As(err, &se) {
			return Event{}, err
		}
	}
	return s.Event(ctx, id)
}

// EndNow reverts a live event now (or retries a failed end).
func (s *Service) EndNow(ctx context.Context, id uuid.UUID) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	if err := s.run(ctx, current(ctx).ID, id, phaseEnd, true); err != nil {
		var se *stepError
		switch {
		case errors.Is(err, errNotDue):
			return Event{}, ErrNotLive
		case !errors.As(err, &se):
			return Event{}, err
		}
	}
	return s.Event(ctx, id)
}

// Retry runs the failed phase again.
func (s *Service) Retry(ctx context.Context, id uuid.UUID) (Event, error) {
	e, err := s.Event(ctx, id)
	if err != nil {
		return e, err
	}
	if e.Status != "failed" || e.FailedPhase == nil {
		return e, errs.Conflict("launch_event_not_failed", "Nothing failed: there's nothing to retry.")
	}
	if *e.FailedPhase == phaseEnd {
		return s.EndNow(ctx, id)
	}
	return s.StartNow(ctx, id)
}

// Skip leaves one change out of the failed phase (then Retry runs the rest).
func (s *Service) Skip(ctx context.Context, id, actionID uuid.UUID) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	var e Event
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadEvent(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Status != "failed" || cur.FailedPhase == nil {
			return errs.Conflict("launch_event_not_failed", "Only a step of a failed event can be skipped.")
		}
		col := "start_status"
		if *cur.FailedPhase == phaseEnd {
			col = "end_status"
		}
		// nosemgrep: sql-string-concat -- col is one of two fixed names
		tag, err := tx.Exec(ctx, `UPDATE launch_event_actions SET `+col+` = 'skipped', error = NULL WHERE id = $1 AND event_id = $2 AND `+col+` <> 'done'`,
			actionID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.NotFound("launch_action_not_found", "Step not found.")
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "launch_event.step_skipped", ResourceType: "launch_event", ResourceID: id.String(),
			Metadata: map[string]any{"action_id": actionID, "phase": *cur.FailedPhase}}); err != nil {
			return err
		}
		e, err = loadEvent(ctx, tx, id, false)
		return err
	})
	return e, err
}

// run applies (start) or reverts (end) an event. manual: staff asked now,
// whatever the time.
func (s *Service) run(ctx context.Context, storeID, id uuid.UUID, phase string, manual bool) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	if !manual {
		ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "launchpad"})
	}
	// Claim it: running/reverting, so a second worker (or a click) waits.
	var name string
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		e, err := loadEvent(ctx, tx, id, true)
		if err != nil {
			return err
		}
		name = e.Name
		now := s.now()
		failed := e.Status == "failed" && e.FailedPhase != nil && *e.FailedPhase == phase
		switch phase {
		case phaseStart:
			due := e.Status == "scheduled" && (manual || !e.StartsAt.After(now))
			if !due && (!manual || (e.Status != "draft" && !failed)) {
				return errNotDue
			}
			_, err = tx.Exec(ctx, `UPDATE launch_events SET status = 'running', error = NULL, failed_phase = NULL WHERE id = $1`, id)
		case phaseEnd:
			due := e.Status == "live" && (manual || (e.EndsAt != nil && !e.EndsAt.After(now)))
			if !due && (!manual || !failed) {
				return errNotDue
			}
			_, err = tx.Exec(ctx, `UPDATE launch_events SET status = 'reverting', error = NULL, failed_phase = NULL WHERE id = $1`, id)
		}
		return err
	})
	if err != nil {
		return err
	}
	runErr := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error { return s.runIn(ctx, tx, id, phase) })
	if runErr == nil {
		s.afterRun(ctx, storeID)
		return nil
	}
	s.log.WarnContext(ctx, "launch event "+phase+" failed", slog.String("event_id", id.String()), slog.Any("error", runErr))
	if err := s.failed(ctx, storeID, id, name, phase, runErr); err != nil {
		return err
	}
	return runErr
}

// runIn does the phase's changes in tx.
func (s *Service) runIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, phase string) error {
	e, err := loadEvent(ctx, tx, id, true)
	if err != nil {
		return err
	}
	order := `position`
	if phase == phaseEnd {
		order = `position DESC`
	}
	// nosemgrep: sql-string-concat -- order is fixed
	rows, err := tx.Query(ctx, `SELECT id, kind, params, snapshot, start_status, end_status FROM launch_event_actions WHERE event_id = $1 ORDER BY `+order, id)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (actionRow, error) {
		var a actionRow
		err := r.Scan(&a.ID, &a.Kind, &a.Params, &a.Snapshot, &a.StartStatus, &a.EndStatus)
		return a, err
	})
	if err != nil {
		return err
	}
	for _, a := range list {
		if err := s.step(ctx, tx, a, phase); err != nil {
			return err
		}
	}
	status, topic, col := "live", "launch_event.started", "started_at"
	if phase == phaseEnd || e.EndsAt == nil {
		status = "completed"
	}
	if phase == phaseEnd {
		topic, col = "launch_event.ended", "ended_at"
	}
	// nosemgrep: sql-string-concat -- col is fixed
	if _, err := tx.Exec(ctx, `UPDATE launch_events SET status = $2, `+col+` = now(), error = NULL, failed_phase = NULL, version = version + 1
		WHERE id = $1`, id, status); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: topic, ResourceType: "launch_event", ResourceID: id.String(),
		Metadata: map[string]any{"name": e.Name, "changes": len(list)}}); err != nil {
		return err
	}
	return s.events.Emit(ctx, tx, topic, outbox.Resource{Type: "launch_event", ID: id.String()}, map[string]any{"name": e.Name})
}

// step applies or reverts one change, in a savepoint (idempotent: a done
// step isn't redone on a retry).
func (s *Service) step(ctx context.Context, tx db.TenantTx, a actionRow, phase string) error {
	status := a.StartStatus
	if phase == phaseEnd {
		status = a.EndStatus
		if a.StartStatus != "done" { // never applied: nothing to put back
			status = "skipped"
		}
	}
	if status == "done" || status == "skipped" {
		if phase == phaseEnd && a.EndStatus != status {
			_, err := tx.Exec(ctx, `UPDATE launch_event_actions SET end_status = $2 WHERE id = $1`, a.ID, status)
			return err
		}
		return nil
	}
	sp, err := tx.PgxTx().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	if phase == phaseStart {
		snap, err := s.apply(ctx, tx, a)
		if err != nil {
			return failStep(a, err)
		}
		raw, _ := json.Marshal(snap)
		if _, err := tx.Exec(ctx, `UPDATE launch_event_actions SET snapshot = $2, start_status = 'done', end_status = 'pending', error = NULL WHERE id = $1`,
			a.ID, raw); err != nil {
			return err
		}
	} else {
		if err := s.revert(ctx, tx, a); err != nil {
			return failStep(a, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE launch_event_actions SET end_status = 'done', error = NULL WHERE id = $1`, a.ID); err != nil {
			return err
		}
	}
	return sp.Commit(ctx)
}

// failed records a phase that rolled back, and alerts the staff.
func (s *Service) failed(ctx context.Context, storeID, id uuid.UUID, name, phase string, cause error) error {
	msg := "Something went wrong. Try again."
	var se *stepError
	if errors.As(cause, &se) {
		msg = se.msg
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE launch_events SET status = 'failed', failed_phase = $2, error = $3, version = version + 1 WHERE id = $1`,
			id, phase, msg); err != nil {
			return err
		}
		if se != nil {
			col := "start_status"
			if phase == phaseEnd {
				col = "end_status"
			}
			// nosemgrep: sql-string-concat -- col is fixed
			if _, err := tx.Exec(ctx, `UPDATE launch_event_actions SET `+col+` = 'failed', error = $2 WHERE id = $1`, se.action, msg); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "launch_event.failed", ResourceType: "launch_event", ResourceID: id.String(),
			Metadata: map[string]any{"phase": phase, "error": msg}}); err != nil {
			return err
		}
		title := `"` + name + `" didn't start: nothing was changed`
		if phase == phaseEnd {
			title = `"` + name + `" didn't end: its changes are still live`
		}
		if s.notify == nil {
			return nil
		}
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "launch_event_failed", Title: title, Body: msg,
			Link: "/launchpad/" + id.String(), Severity: "critical", Permission: authz.LaunchpadManage})
	})
}

// afterRun: the store's cached pages go at once, then the top pages are
// fetched again so the first visitors don't wait.
func (s *Service) afterRun(ctx context.Context, storeID uuid.UUID) {
	if s.rc != nil {
		if err := cache.ForStore(storeID).BumpEpoch(ctx, s.rc); err != nil {
			s.log.WarnContext(ctx, "launchpad: page cache purge failed", slog.Any("error", err))
		}
	}
	s.warm(ctx, storeID)
}

// Due runs what's due in one store: event starts and ends, and scheduled
// theme publishes.
func (s *Service) Due(ctx context.Context, storeID uuid.UUID) error {
	var starts, ends []uuid.UUID
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		// A run cut off (the worker restarted mid-way) rolled back with its
		// transaction: it's marked failed, for the staff to retry.
		if _, err := tx.Exec(ctx, `UPDATE launch_events SET status = 'failed', failed_phase = CASE status WHEN 'running' THEN 'start' ELSE 'end' END,
			error = 'The run was interrupted. Retry it.' WHERE status IN ('running', 'reverting') AND updated_at < $1`, s.now().Add(-10*time.Minute)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM launch_events WHERE status = 'scheduled' AND starts_at <= $1 ORDER BY starts_at`, s.now())
		if err != nil {
			return err
		}
		if starts, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT id FROM launch_events WHERE status = 'live' AND ends_at <= $1 ORDER BY ends_at`, s.now())
		if err != nil {
			return err
		}
		ends, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	}); err != nil {
		return err
	}
	for _, id := range ends { // an event ending frees what the next one starting may change
		if err := s.run(ctx, storeID, id, phaseEnd, false); err != nil && !errors.Is(err, errNotDue) {
			var se *stepError
			if !errors.As(err, &se) {
				return err
			}
		}
	}
	for _, id := range starts {
		if err := s.run(ctx, storeID, id, phaseStart, false); err != nil && !errors.Is(err, errNotDue) {
			var se *stepError
			if !errors.As(err, &se) {
				return err
			}
		}
	}
	return s.dueThemes(ctx, storeID)
}

// ---------- the sweep ----------

type SweepArgs struct{}

func (SweepArgs) Kind() string { return "launchpad.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Launchpad *Service
	Pool      *pgxpool.Pool // sooquna_platform: sees every store
}

func (w *SweepWorker) Timeout(*river.Job[SweepArgs]) time.Duration { return 10 * time.Minute }

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id FROM launch_events WHERE status = 'scheduled' AND starts_at <= now()
		UNION SELECT store_id FROM launch_events WHERE status = 'live' AND ends_at <= now()
		UNION SELECT store_id FROM theme_publish_schedules WHERE status = 'scheduled' AND publish_at <= now()
		UNION SELECT store_id FROM theme_publish_schedules WHERE status = 'published' AND revert_at <= now()
		UNION SELECT store_id FROM launch_events WHERE status IN ('running', 'reverting') AND updated_at < now() - interval '10 minutes'`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		if err := w.Launchpad.Due(ctx, id); err != nil {
			w.Launchpad.log.WarnContext(ctx, "launchpad sweep", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

// SweepJob runs every 15 seconds: an event goes live within seconds of its
// start (specs-v2/57 asks for 60).
func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(15*time.Second),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

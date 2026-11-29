package launchpad

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Scheduled theme publishing: an unpublished theme goes live at a time
// (the store's time zone is the admin's display; times are instants), and
// optionally the theme live before it comes back at another.

type ThemeSchedule struct {
	ID              uuid.UUID  `json:"id"`
	ThemeID         uuid.UUID  `json:"theme_id"`
	ThemeName       string     `json:"theme_name"`
	PublishAt       time.Time  `json:"publish_at"`
	RevertAt        *time.Time `json:"revert_at"`
	PreviousThemeID *uuid.UUID `json:"previous_theme_id"`
	Status          string     `json:"status"`
	Error           *string    `json:"error"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
}

type ThemeScheduleInput struct {
	ThemeID   uuid.UUID  `json:"theme_id"`
	PublishAt time.Time  `json:"publish_at"`
	RevertAt  *time.Time `json:"revert_at"`
}

const scheduleCols = `s.id, s.theme_id, t.name, s.publish_at, s.revert_at, s.previous_theme_id, s.status, s.error, s.created_by, s.created_at`

func scanSchedule(r pgx.Row) (ThemeSchedule, error) {
	var x ThemeSchedule
	err := r.Scan(&x.ID, &x.ThemeID, &x.ThemeName, &x.PublishAt, &x.RevertAt, &x.PreviousThemeID, &x.Status, &x.Error, &x.CreatedBy, &x.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrScheduleFound
	}
	return x, err
}

// ThemeSchedules lists what's scheduled, and the last 20 that ran.
func (s *Service) ThemeSchedules(ctx context.Context) ([]ThemeSchedule, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	out := []ThemeSchedule{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `(SELECT `+scheduleCols+` FROM theme_publish_schedules s JOIN themes t ON t.store_id = s.store_id AND t.id = s.theme_id
			WHERE s.status = 'scheduled' OR (s.status = 'published' AND s.revert_at IS NOT NULL))
			UNION ALL (SELECT `+scheduleCols+` FROM theme_publish_schedules s JOIN themes t ON t.store_id = s.store_id AND t.id = s.theme_id
			WHERE NOT (s.status = 'scheduled' OR (s.status = 'published' AND s.revert_at IS NOT NULL)) ORDER BY s.created_at DESC LIMIT 20)
			ORDER BY publish_at`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ThemeSchedule, error) { return scanSchedule(r) })
		out = append(out, list...)
		return err
	})
	return out, err
}

func loadSchedule(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (ThemeSchedule, error) {
	q := `SELECT ` + scheduleCols + ` FROM theme_publish_schedules s JOIN themes t ON t.store_id = s.store_id AND t.id = s.theme_id WHERE s.id = $1`
	if lock {
		q += ` FOR UPDATE OF s`
	}
	return scanSchedule(tx.QueryRow(ctx, q, id))
}

// ScheduleTheme schedules a theme to go live.
func (s *Service) ScheduleTheme(ctx context.Context, in ThemeScheduleInput) (ThemeSchedule, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return ThemeSchedule{}, err
	}
	if !in.PublishAt.After(s.now()) {
		return ThemeSchedule{}, fieldErr("publish_at", "past", "Choose a time in the future.")
	}
	if in.RevertAt != nil && !in.RevertAt.After(in.PublishAt) {
		return ThemeSchedule{}, fieldErr("revert_at", "before_publish", "Switch back after the theme goes live.")
	}
	var out ThemeSchedule
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := s.themes.ThemeIn(ctx, tx, in.ThemeID)
		if err != nil {
			return fieldErr("theme_id", "not_found", "Choose a theme.")
		}
		switch t.Role {
		case "main":
			return fieldErr("theme_id", "live", "This theme is already live.")
		case "development":
			return fieldErr("theme_id", "development", "A development theme can't be published.")
		}
		var open bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM theme_publish_schedules WHERE theme_id = $1 AND status IN ('scheduled', 'published'))`,
			in.ThemeID).Scan(&open); err != nil {
			return err
		}
		if open {
			return errs.Conflict("theme_already_scheduled", "This theme is already scheduled. Cancel that first.")
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO theme_publish_schedules (store_id, id, theme_id, publish_at, revert_at, created_by) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), id, in.ThemeID, in.PublishAt, in.RevertAt, audit.ActorFrom(ctx).Name); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "theme.publish_scheduled", ResourceType: "theme", ResourceID: in.ThemeID.String(),
			Metadata: map[string]any{"publish_at": in.PublishAt, "revert_at": in.RevertAt}}); err != nil {
			return err
		}
		out, err = loadSchedule(ctx, tx, id, false)
		return err
	})
	return out, err
}

// CancelThemeSchedule cancels a scheduled publish, or the switch back of
// one already live (the theme then stays).
func (s *Service) CancelThemeSchedule(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		x, err := loadSchedule(ctx, tx, id, true)
		if err != nil {
			return err
		}
		switch {
		case x.Status == "scheduled":
			_, err = tx.Exec(ctx, `UPDATE theme_publish_schedules SET status = 'cancelled' WHERE id = $1`, id)
		case x.Status == "published" && x.RevertAt != nil:
			_, err = tx.Exec(ctx, `UPDATE theme_publish_schedules SET revert_at = NULL WHERE id = $1`, id)
		default:
			return errs.Conflict("theme_schedule_done", "This has already happened.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.publish_schedule_cancelled", ResourceType: "theme", ResourceID: x.ThemeID.String()})
	})
}

// dueThemes publishes (and switches back) what's due.
func (s *Service) dueThemes(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "scheduled publishing"})
	type due struct {
		id     uuid.UUID
		revert bool
	}
	var list []due
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, false FROM theme_publish_schedules WHERE status = 'scheduled' AND publish_at <= $1
			UNION ALL SELECT id, true FROM theme_publish_schedules WHERE status = 'published' AND revert_at <= $1`, s.now())
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
			var d due
			err := r.Scan(&d.id, &d.revert)
			return d, err
		})
		return err
	}); err != nil {
		return err
	}
	changed := false
	for _, d := range list {
		var name, failure string
		err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			x, err := loadSchedule(ctx, tx, d.id, true)
			if err != nil {
				return err
			}
			name = x.ThemeName
			sp, err := tx.PgxTx().Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = sp.Rollback(ctx) }()
			if !d.revert {
				prev, err := s.themes.MainIn(ctx, tx)
				if err != nil {
					return err
				}
				if _, perr := s.themes.PublishIn(ctx, tx, x.ThemeID); perr != nil {
					failure = "The theme couldn't go live: " + message(perr)
				} else {
					if err := sp.Commit(ctx); err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `UPDATE theme_publish_schedules SET status = 'published', previous_theme_id = nullif($2, '00000000-0000-0000-0000-000000000000'::uuid)
						WHERE id = $1`, d.id, prev)
					return err
				}
			} else {
				if x.PreviousThemeID == nil {
					_, err = tx.Exec(ctx, `UPDATE theme_publish_schedules SET revert_at = NULL WHERE id = $1`, d.id)
					return err
				}
				if _, perr := s.themes.PublishIn(ctx, tx, *x.PreviousThemeID); perr != nil {
					failure = "The previous theme couldn't come back: " + message(perr)
				} else {
					if err := sp.Commit(ctx); err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `UPDATE theme_publish_schedules SET status = 'reverted' WHERE id = $1`, d.id)
					return err
				}
			}
			if err := sp.Rollback(ctx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE theme_publish_schedules SET status = 'failed', error = $2 WHERE id = $1`, d.id, failure); err != nil {
				return err
			}
			if s.notify == nil {
				return nil
			}
			return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "theme_schedule_failed", Title: `Scheduled publish of "` + name + `" failed`,
				Body: failure, Link: "/themes", Severity: "critical", Permission: authz.ThemesPublish})
		})
		if err != nil {
			s.log.WarnContext(ctx, "scheduled theme publish", slog.String("schedule", d.id.String()), slog.Any("error", err))
			continue
		}
		changed = changed || failure == ""
	}
	if changed {
		s.afterRun(ctx, storeID)
	}
	return nil
}

func message(err error) string {
	var fe *errs.Error
	if errors.As(err, &fe) {
		return fe.Message
	}
	return "something went wrong."
}

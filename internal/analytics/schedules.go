package analytics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Scheduled reports (spec 26 §3): a report emailed daily, weekly or
// monthly for the period that just ended, with its top rows and a link.

type Schedule struct {
	ID         uuid.UUID      `json:"id"`
	Report     string         `json:"report"`
	Period     string         `json:"period"` // yesterday | last_7_days | last_30_days | last_month
	GroupBy    string         `json:"group_by"`
	Frequency  string         `json:"frequency"`
	Recipients []string       `json:"recipients"`
	Locale     string         `json:"locale"`
	NextRunAt  time.Time      `json:"next_run_at"`
	LastRunAt  *time.Time     `json:"last_run_at"`
	CreatedBy  string         `json:"created_by"`
	Params     map[string]any `json:"-"`
}

var schedulePeriods = map[string]bool{"yesterday": true, "last_7_days": true, "last_30_days": true, "last_month": true}

// periodRange is the period that ended before now (store time zone).
func periodRange(period string, now time.Time) Range {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case "yesterday":
		return Range{From: today.AddDate(0, 0, -1), To: today.AddDate(0, 0, -1)}
	case "last_7_days":
		return Range{From: today.AddDate(0, 0, -7), To: today.AddDate(0, 0, -1)}
	case "last_month":
		first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		return Range{From: first.AddDate(0, -1, 0), To: first.AddDate(0, 0, -1)}
	}
	return Range{From: today.AddDate(0, 0, -30), To: today.AddDate(0, 0, -1)}
}

// nextRun is 07:00 store time on the next day, Monday or 1st.
func nextRun(freq string, now time.Time) time.Time {
	loc := now.Location()
	d := time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, loc)
	switch freq {
	case "weekly":
		for d.Before(now) || d.Weekday() != time.Monday {
			d = d.AddDate(0, 0, 1)
		}
	case "monthly":
		d = time.Date(now.Year(), now.Month(), 1, 7, 0, 0, 0, loc)
		if !d.After(now) {
			d = d.AddDate(0, 1, 0)
		}
	default:
		if !d.After(now) {
			d = d.AddDate(0, 0, 1)
		}
	}
	return d
}

func (s *Service) Schedules(ctx context.Context) ([]Schedule, error) {
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return nil, err
	}
	out := []Schedule{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, report, coalesce(params->>'period', 'last_7_days'), coalesce(params->>'group_by', ''), frequency, recipients,
			locale, next_run_at, last_run_at, created_by FROM report_schedules ORDER BY created_at`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Schedule, error) {
			var sc Schedule
			return sc, r.Scan(&sc.ID, &sc.Report, &sc.Period, &sc.GroupBy, &sc.Frequency, &sc.Recipients, &sc.Locale, &sc.NextRunAt, &sc.LastRunAt, &sc.CreatedBy)
		})
		return err
	})
	return out, err
}

func (s *Service) CreateSchedule(ctx context.Context, in Schedule) (Schedule, error) {
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return Schedule{}, err
	}
	d, ok := findReport(in.Report)
	if !ok {
		return Schedule{}, fieldErr("report", "invalid", "Choose a report.")
	}
	if err := authz.Require(ctx, d.Permission); err != nil {
		return Schedule{}, err
	}
	if in.Frequency != "daily" && in.Frequency != "weekly" && in.Frequency != "monthly" {
		return Schedule{}, fieldErr("frequency", "invalid", "Choose daily, weekly or monthly.")
	}
	if !schedulePeriods[in.Period] {
		return Schedule{}, fieldErr("period", "invalid", "Choose a period.")
	}
	if len(in.Recipients) == 0 || len(in.Recipients) > 10 {
		return Schedule{}, fieldErr("recipients", "invalid", "Add 1 to 10 email addresses.")
	}
	for i, r := range in.Recipients {
		r = strings.ToLower(strings.TrimSpace(r))
		if _, err := mail.ParseAddress(r); err != nil {
			return Schedule{}, fieldErr("recipients", "invalid", r+" isn't a valid email.")
		}
		in.Recipients[i] = r
	}
	if in.Locale != "ar" {
		in.Locale = "en"
	}
	loc := location(current(ctx).Timezone)
	in.ID = ids.New()
	in.NextRunAt = nextRun(in.Frequency, time.Now().In(loc))
	in.CreatedBy = audit.ActorFrom(ctx).Name
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO report_schedules (store_id, id, report, params, frequency, recipients, locale, next_run_at, created_by)
			VALUES ($1, $2, $3, jsonb_build_object('period', $4::text, 'group_by', $5::text), $6, $7, $8, $9, $10)`,
			tx.StoreID(), in.ID, in.Report, in.Period, in.GroupBy, in.Frequency, in.Recipients, in.Locale, in.NextRunAt, in.CreatedBy); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "report_schedule.created", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"report": in.Report, "frequency": in.Frequency, "recipients": len(in.Recipients)}})
	})
	return in, err
}

func (s *Service) DeleteSchedule(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM report_schedules WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "report_schedule.deleted", ResourceType: "store", ResourceID: tx.StoreID().String()})
	})
}

// ScheduleArgs sends due report emails (every 15 minutes).
type ScheduleArgs struct{}

func (ScheduleArgs) Kind() string { return "analytics.report_schedules" }

type ScheduleWorker struct {
	river.WorkerDefaults[ScheduleArgs]
	Analytics *Service
	Notify    *notify.Service
	Pool      *pgxpool.Pool
}

func (w *ScheduleWorker) Work(ctx context.Context, _ *river.Job[ScheduleArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id, id FROM report_schedules WHERE next_run_at <= now() ORDER BY next_run_at LIMIT 100`)
	if err != nil {
		return err
	}
	type due struct{ store, id uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.store, &d.id)
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		if err := w.run(ctx, d.store, d.id); err != nil {
			w.Analytics.log.WarnContext(ctx, "report schedule", slog.String("schedule", d.id.String()), slog.Any("error", err))
		}
	}
	return nil
}

func (w *ScheduleWorker) run(ctx context.Context, storeID, id uuid.UUID) error {
	s := w.Analytics
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	var sc Schedule
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT id, report, coalesce(params->>'period', 'last_7_days'), coalesce(params->>'group_by', ''), frequency, recipients, locale
			FROM report_schedules WHERE id = $1`, id).Scan(&sc.ID, &sc.Report, &sc.Period, &sc.GroupBy, &sc.Frequency, &sc.Recipients, &sc.Locale)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	loc := location(current(ctx).Timezone)
	now := time.Now().In(loc)
	rg := periodRange(sc.Period, now)
	// The platform runs it with full analytics access.
	rctx := authz.WithEffective(ctx, authz.Effective{StoreID: storeID, Kind: "system", ActorName: "Scheduled report",
		Permissions: []authz.Permission{authz.AnalyticsView, authz.ReportsFinancial, authz.ProductsCostView, authz.InventoryView}})
	res, err := s.RunReport(rctx, sc.Report, rg, sc.GroupBy, 50)
	if err != nil {
		return err
	}
	sum := &notify.Summary{}
	moneyCol, labelCol := -1, 0
	for i, c := range res.Report.Columns {
		if c.Type == "money" {
			moneyCol = i
		}
	}
	for _, r := range res.Rows {
		if len(sum.Lines) >= 20 {
			break
		}
		amount := ""
		if moneyCol >= 0 {
			amount = fmt.Sprintf("%s %v", res.Currency, r[moneyCol])
		}
		sum.Lines = append(sum.Lines, notify.SummaryLine{Title: fmt.Sprint(r[labelCol]), Quantity: 1, Amount: amount})
	}
	if moneyCol >= 0 && len(res.Totals) > moneyCol {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Total", Amount: fmt.Sprintf("%s %v", res.Currency, res.Totals[moneyCol]), Strong: true})
	}
	link := ""
	if s.cfg.AdminURL != "" {
		link = strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + current(ctx).Handle + "/analytics/reports/" + sc.Report +
			"?from=" + rg.From.Format("2006-01-02") + "&to=" + rg.To.Format("2006-01-02")
	}
	rangeText := rg.From.Format("2 Jan 2006")
	if !rg.From.Equal(rg.To) {
		rangeText += " – " + rg.To.Format("2 Jan 2006")
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		for _, to := range sc.Recipients {
			if err := w.Notify.Send(ctx, tx, notify.Email{Type: "report_scheduled", To: to, Locale: sc.Locale,
				EventID: "report:" + sc.ID.String() + ":" + rg.To.Format("20060102"), RelatedType: "report", RelatedID: sc.ID.String(),
				Link: link, Summary: sum, Vars: map[string]string{"report": strings.ReplaceAll(sc.Report, "_", " "), "range": rangeText}}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE report_schedules SET last_run_at = now(), next_run_at = $2 WHERE id = $1`, sc.ID, nextRun(sc.Frequency, now))
		return err
	})
}

func ScheduleJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(15*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return ScheduleArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

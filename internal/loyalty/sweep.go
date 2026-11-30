package loyalty

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// The hourly sweep: pending points that are due become available,
// birthdays, expiry reminders and expiry, tiers whose time is over, and
// (once a day) the ledger check.

type SweepArgs struct{}

func (SweepArgs) Kind() string { return "loyalty.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Loyalty *Service
}

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	return w.Loyalty.Sweep(ctx)
}

func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour), func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true})
}

// Sweep runs the hour's work for every store with a program on (tests call it).
func (s *Service) Sweep(ctx context.Context) error {
	rows, err := s.platform.Query(ctx, `SELECT store_id FROM loyalty_programs WHERE enabled`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		if err := s.sweepStore(ctx, id); err != nil {
			s.log.WarnContext(ctx, "loyalty sweep", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

func (s *Service) sweepStore(ctx context.Context, storeID uuid.UUID) error {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = system(tenancy.NewContext(ctx, sc), storeID)
	// Releases, one grant per transaction.
	var due []uuid.UUID
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM loyalty_transactions WHERE kind = 'pending' AND NOT released AND available_at <= $1
			ORDER BY available_at LIMIT 2000`, s.now())
		if err != nil {
			return err
		}
		due, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	}); err != nil {
		return err
	}
	released := map[uuid.UUID]int64{}
	for _, id := range due {
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			c, n, err := s.release(ctx, tx, id)
			released[c] += n
			return err
		}); err != nil {
			return err
		}
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		if err != nil {
			return err
		}
		loc := time.UTC
		if l, err := time.LoadLocation(sc.Timezone); err == nil && sc.Timezone != "" {
			loc = l
		}
		now := s.now().In(loc)
		// "Your points are available": one email per customer per sweep.
		for c, n := range released {
			if n <= 0 {
				continue
			}
			a, err := accountIn(ctx, tx, c, false)
			if err != nil {
				return err
			}
			next := ""
			for _, r := range p.available(a) {
				if r.Points <= a.Available {
					next = r.Title
				}
			}
			if err := s.email(ctx, tx, c, "loyalty_points_available", now.Format("2006-01-02T15"), map[string]string{"points": itoa(n),
				"balance": itoa(a.Available), "reward": next}); err != nil {
				return err
			}
		}
		if p.Earn.BirthdayBonus > 0 {
			if err := s.birthdays(ctx, tx, p, now); err != nil {
				return err
			}
		}
		if p.Expiry.InactiveMonths > 0 {
			if err := s.expire(ctx, tx, p); err != nil {
				return err
			}
		}
		// Tiers whose time is over move down to what the customer qualifies for.
		rows, err := tx.Query(ctx, `SELECT customer_id FROM loyalty_accounts WHERE tier <> '' AND tier_expires_at < $1 LIMIT 1000`, s.now())
		if err != nil {
			return err
		}
		ended, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, c := range ended {
			if err := s.updateTier(ctx, tx, c, false); err != nil {
				return err
			}
		}
		if now.Hour() == 3 {
			return s.checkLedger(ctx, tx)
		}
		return nil
	})
}

// birthdays grants the birthday bonus once a year, on the date the
// customer gave (customer metafield facts.birth_date, as marketing).
func (s *Service) birthdays(ctx context.Context, tx db.TenantTx, p Program, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT a.customer_id FROM loyalty_accounts a JOIN metafields m ON m.store_id = a.store_id AND m.owner_type = 'customer'
		AND m.owner_id = a.customer_id AND m.namespace = 'facts' AND m.key = 'birth_date'
		WHERE jsonb_typeof(m.value) = 'string' AND substr(m.value #>> '{}', 6, 5) = $1`, now.Format("01-02"))
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, c := range list {
		posted, err := s.post(ctx, tx, Txn{CustomerID: c, Kind: "earn", Bucket: "available", Points: p.Earn.BirthdayBonus, Source: "birthday",
			SourceKey: fmt.Sprintf("birthday:%d", now.Year())})
		if err != nil {
			return err
		}
		if posted {
			if err := s.email(ctx, tx, c, "loyalty_birthday", fmt.Sprintf("birthday:%d", now.Year()), map[string]string{"points": itoa(p.Earn.BirthdayBonus)}); err != nil {
				return err
			}
		}
	}
	return nil
}

// expire warns customers whose points are about to expire, then expires
// them after the program's months without activity.
func (s *Service) expire(ctx context.Context, tx db.TenantTx, p Program) error {
	cutoff := s.now().AddDate(0, -p.Expiry.InactiveMonths, 0)
	if p.Expiry.ReminderDays > 0 {
		warn := cutoff.AddDate(0, 0, p.Expiry.ReminderDays)
		rows, err := tx.Query(ctx, `SELECT customer_id, points_available, last_activity_at FROM loyalty_accounts WHERE points_available > 0
			AND last_activity_at < $1 AND last_activity_at >= $2 AND (expiry_warned_at IS NULL OR expiry_warned_at < last_activity_at) LIMIT 1000`, warn, cutoff)
		if err != nil {
			return err
		}
		type w struct {
			c    uuid.UUID
			pts  int64
			last time.Time
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (w, error) {
			var x w
			return x, r.Scan(&x.c, &x.pts, &x.last)
		})
		if err != nil {
			return err
		}
		for _, x := range list {
			on := x.last.AddDate(0, p.Expiry.InactiveMonths, 0)
			if err := s.email(ctx, tx, x.c, "loyalty_points_expiring", on.Format("2006-01-02"), map[string]string{"points": itoa(x.pts),
				"date": on.Format("2 January 2006")}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE loyalty_accounts SET expiry_warned_at = now() WHERE customer_id = $1`, x.c); err != nil {
				return err
			}
		}
	}
	rows, err := tx.Query(ctx, `SELECT customer_id, points_available, last_activity_at FROM loyalty_accounts WHERE points_available > 0
		AND last_activity_at < $1 LIMIT 1000`, cutoff)
	if err != nil {
		return err
	}
	type e struct {
		c    uuid.UUID
		pts  int64
		last time.Time
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (e, error) {
		var x e
		return x, r.Scan(&x.c, &x.pts, &x.last)
	})
	if err != nil {
		return err
	}
	for _, x := range list {
		if _, err := s.post(ctx, tx, Txn{CustomerID: x.c, Kind: "expire", Bucket: "available", Points: -x.pts, Source: "expiry",
			SourceKey: "expire:" + x.last.UTC().Format(time.RFC3339), Note: fmt.Sprintf("No activity since %s", x.last.Format("2 Jan 2006"))}); err != nil {
			return err
		}
	}
	return nil
}

// checkLedger compares the ledger with the balances (specs-v2/50 §5).
func (s *Service) checkLedger(ctx context.Context, tx db.TenantTx) error {
	rows, err := tx.Query(ctx, `SELECT a.customer_id, a.points_available, a.points_pending,
		coalesce(sum(t.points) FILTER (WHERE t.bucket = 'available'), 0), coalesce(sum(t.points) FILTER (WHERE t.bucket = 'pending'), 0)
		FROM loyalty_accounts a LEFT JOIN loyalty_transactions t ON t.store_id = a.store_id AND t.customer_id = a.customer_id
		GROUP BY a.customer_id, a.points_available, a.points_pending
		HAVING a.points_available <> coalesce(sum(t.points) FILTER (WHERE t.bucket = 'available'), 0)
		    OR a.points_pending <> coalesce(sum(t.points) FILTER (WHERE t.bucket = 'pending'), 0) LIMIT 100`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c uuid.UUID
		var av, pe, lav, lpe int64
		if err := rows.Scan(&c, &av, &pe, &lav, &lpe); err != nil {
			return err
		}
		s.log.ErrorContext(ctx, "loyalty: ledger and balance differ", slog.String("store", tx.StoreID().String()), slog.String("customer", c.String()),
			slog.Int64("available", av), slog.Int64("ledger_available", lav), slog.Int64("pending", pe), slog.Int64("ledger_pending", lpe))
	}
	return rows.Err()
}

// CheckLedger runs the ledger check for the current store (tests, ops).
func (s *Service) CheckLedger(ctx context.Context) (int, error) {
	n := 0
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT a.customer_id FROM loyalty_accounts a
			LEFT JOIN loyalty_transactions t ON t.store_id = a.store_id AND t.customer_id = a.customer_id
			GROUP BY a.customer_id, a.points_available, a.points_pending
			HAVING a.points_available <> coalesce(sum(t.points) FILTER (WHERE t.bucket = 'available'), 0)
			    OR a.points_pending <> coalesce(sum(t.points) FILTER (WHERE t.bucket = 'pending'), 0)) x`).Scan(&n)
	})
	return n, err
}

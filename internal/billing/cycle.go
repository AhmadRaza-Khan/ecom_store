package billing

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/tenancy"
)

// The billing cycle (specs 29 §5) runs every hour. Each step is idempotent
// and works on the clock's now, so tests travel in time by moving it.

type CycleArgs struct{}

func (CycleArgs) Kind() string { return "billing.cycle" }

type CycleWorker struct {
	river.WorkerDefaults[CycleArgs]
	Billing *Service
}

func (w *CycleWorker) Work(ctx context.Context, _ *river.Job[CycleArgs]) error {
	return w.Billing.RunCycle(ctx)
}

func CycleJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return CycleArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// webhookGrace: how long after a due date a charge may still arrive (the
// gateway retries webhooks for a day).
const webhookGrace = 48 * time.Hour

// gatewayCancelLead: a cancelled subscription is stopped at the gateway this
// long before its next charge.
const gatewayCancelLead = 48 * time.Hour

// RunCycle does one pass of the billing engine.
func (s *Service) RunCycle(ctx context.Context) error {
	steps := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"checkouts", s.cycleCheckouts}, {"replaced", s.cycleReplaced}, {"trials", s.cycleTrials}, {"overdue", s.cycleOverdue},
		{"dunning", s.cycleDunning}, {"cancellations", s.cycleCancellations}, {"usage", s.cycleUsage},
	}
	var errsOut []error
	for _, st := range steps {
		if err := st.fn(ctx); err != nil {
			s.log.ErrorContext(ctx, "billing cycle step failed", slog.String("step", st.name), slog.Any("error", err))
			errsOut = append(errsOut, err)
		}
	}
	return errors.Join(errsOut...)
}

// storeIDs runs a query returning store ids.
func (s *Service) storeIDs(ctx context.Context, sql string, args ...any) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// cycleCheckouts settles checkouts whose return page and webhook both went
// missing, and expires abandoned ones (their draft invoices go: never issued).
func (s *Service) cycleCheckouts(ctx context.Context) error {
	now := s.clock.Now()
	ids, err := s.storeIDs(ctx, `SELECT id FROM billing_checkouts WHERE status = 'pending' AND gateway_ref IS NOT NULL
		AND created_at < $1 AND created_at > $2 ORDER BY created_at LIMIT 200`, now.Add(-5*time.Minute), now.Add(-24*time.Hour))
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.SyncCheckout(ctx, id); err != nil {
			s.log.WarnContext(ctx, "billing: checkout sync failed", slog.String("checkout_id", id.String()), slog.Any("error", err))
		}
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE billing_checkouts SET status = 'expired', completed_at = $1 WHERE status = 'pending' AND created_at <= $2`,
			now, now.Add(-24*time.Hour)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `WITH gone AS (UPDATE billing_checkouts c SET invoice_id = NULL FROM platform_invoices i
			WHERE i.id = c.invoice_id AND i.status = 'draft' AND c.status IN ('expired', 'failed', 'cancelled') RETURNING i.id)
			DELETE FROM platform_invoices WHERE id IN (SELECT id FROM gone)`)
		return err
	})
}

// cycleReplaced retries stopping recurring subscriptions a plan change replaced.
func (s *Service) cycleReplaced(ctx context.Context) error {
	if s.gateway(ctx) == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id, replaces_ref FROM billing_checkouts WHERE status = 'paid' AND replaces_ref IS NOT NULL AND replaced_cancelled_at IS NULL LIMIT 100`)
	if err != nil {
		return err
	}
	type rr struct {
		ID  uuid.UUID
		Ref string
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rr])
	if err != nil {
		return err
	}
	for _, r := range list {
		s.cancelReplaced(ctx, r.ID, r.Ref)
	}
	return nil
}

// cycleTrials: a trial that ended without a plan goes into dunning (when
// the business requires payment after the trial).
func (s *Service) cycleTrials(ctx context.Context) error {
	if !s.cfg.RequirePaymentAfterTrial {
		return nil
	}
	now := s.clock.Now()
	ids, err := s.storeIDs(ctx, `SELECT su.store_id FROM subscriptions su JOIN stores st ON st.id = su.store_id
		WHERE su.status = 'trialing' AND su.trial_ends_at <= $1 AND NOT st.is_development AND su.cancel_requested_at IS NULL LIMIT 500`, now)
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			x, err := s.loadSub(ctx, tx, id, true)
			if err != nil || x.Status != "trialing" {
				return err
			}
			// Dunning counts from now: a trial that ended long ago (before
			// billing was switched on) still gets the full grace period.
			if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'past_due', past_due_since = $2, dunning_step = 0, version = version + 1 WHERE id = $1`, x.ID, now); err != nil {
				return err
			}
			return s.event(ctx, tx, id, "trial_expired", "", map[string]any{"trial_ended_at": x.TrialEndsAt})
		})
		if err != nil {
			return err
		}
		s.refresh(ctx, id, false)
	}
	return nil
}

// cycleOverdue: a period whose charge never arrived. Card subscriptions get
// the gateway's webhook retries as grace; bank-transfer ones are invoiced a
// week ahead and due on the period's start.
func (s *Service) cycleOverdue(ctx context.Context) error {
	now := s.clock.Now()
	ids, err := s.storeIDs(ctx, `SELECT store_id FROM subscriptions WHERE status = 'active' AND (
		  (gateway = 'skipcash' AND current_period_end < $1)
		  OR (gateway IN ('bank_transfer', 'manual') AND current_period_end < $2)) AND cancel_requested_at IS NULL LIMIT 500`,
		now.Add(-webhookGrace), now.Add(7*24*time.Hour))
	if err != nil {
		return err
	}
	for _, id := range ids {
		var x sub
		var number string
		var opened bool
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			var err error
			if x, err = s.loadSub(ctx, tx, id, true); err != nil || x.Status != "active" {
				return err
			}
			var invID uuid.UUID
			if invID, number, err = s.openRenewal(ctx, tx, x); err != nil {
				return err
			}
			var status string
			if err := tx.QueryRow(ctx, `SELECT status::text FROM platform_invoices WHERE id = $1`, invID).Scan(&status); err != nil || status != "open" {
				return err
			}
			grace := webhookGrace
			if str(x.Gateway) != "skipcash" {
				grace = 0
			}
			if now.Before(x.PeriodEnd.Add(grace)) {
				return nil // bank transfer invoiced ahead; not due yet
			}
			opened = true
			if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'past_due', past_due_since = current_period_end, version = version + 1 WHERE id = $1`, x.ID); err != nil {
				return err
			}
			return s.event(ctx, tx, id, "payment_missing", "", map[string]any{"invoice": number, "due_at": x.PeriodEnd})
		})
		if err != nil {
			return err
		}
		if opened {
			s.refresh(ctx, id, false)
			s.notify(ctx, id, "billing_payment_failed", map[string]string{"amount": money(x.PriceMinor+tax(x.PriceMinor, s.cfg.TaxRateBP), x.Currency),
				"days": itoa(s.cfg.FreezeAfterDays), "event": "missing:" + x.PeriodEnd.Format(time.DateOnly)})
		}
	}
	return nil
}

// cycleDunning sends reminders, freezes the store on day FreezeAfterDays and
// closes it on day CloseAfterDays (both counted from the first unpaid date).
func (s *Service) cycleDunning(ctx context.Context) error {
	now := s.clock.Now()
	gw := s.gateway(ctx)
	ids, err := s.storeIDs(ctx, `SELECT store_id FROM subscriptions WHERE status IN ('past_due', 'frozen') AND past_due_since IS NOT NULL LIMIT 1000`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		var x sub
		var note, notifyDays string
		var storeChanged bool
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			var err error
			if x, err = s.loadSub(ctx, tx, id, true); err != nil || x.PastDueSince == nil {
				return err
			}
			freezeAt, closeAt := s.due(*x.PastDueSince)
			switch {
			case !now.Before(closeAt) && x.Status != "cancelled":
				if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'cancelled', cancelled_at = $2, version = version + 1 WHERE id = $1`, x.ID, now); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET status = 'uncollectible' WHERE subscription_id = $1 AND status = 'open'`, x.ID); err != nil {
					return err
				}
				if storeChanged, err = s.setStoreStatus(ctx, tx, x, tenancy.StatusClosed); err != nil {
					return err
				}
				note = "billing_store_closed"
				return s.event(ctx, tx, id, "closed_unpaid", "", map[string]any{"past_due_since": x.PastDueSince})
			case !now.Before(freezeAt) && x.Status == "past_due":
				if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'frozen', frozen_at = $2, version = version + 1 WHERE id = $1`, x.ID, now); err != nil {
					return err
				}
				if storeChanged, err = s.setStoreStatus(ctx, tx, x, tenancy.StatusFrozen); err != nil {
					return err
				}
				note = "billing_store_frozen"
				return s.event(ctx, tx, id, "frozen_unpaid", "", map[string]any{"past_due_since": x.PastDueSince})
			case x.Status == "past_due":
				days := int(now.Sub(*x.PastDueSince) / (24 * time.Hour))
				step := 0
				for i, d := range dunningDays {
					if days >= d {
						step = i + 1
					}
				}
				if step <= x.DunningStep {
					return nil
				}
				if _, err := tx.Exec(ctx, `UPDATE subscriptions SET dunning_step = $2 WHERE id = $1`, x.ID, step); err != nil {
					return err
				}
				note, notifyDays = "billing_payment_reminder", itoa(max(int(freezeAt.Sub(now).Hours()/24+0.999), 1))
				return s.event(ctx, tx, id, "reminder_sent", "", map[string]any{"step": step, "days_left": notifyDays})
			}
			return nil
		})
		if err != nil {
			return err
		}
		if note == "" {
			continue
		}
		s.refresh(ctx, id, storeChanged)
		if storeChanged && note == "billing_store_closed" && gw != nil && x.GatewayRef != nil && x.GatewayCancelledAt == nil {
			if err := gw.CancelRecurring(ctx, *x.GatewayRef); err == nil {
				_, _ = s.pool.Exec(ctx, `UPDATE subscriptions SET gateway_cancelled_at = $2 WHERE id = $1`, x.ID, now)
			}
		}
		s.notify(ctx, id, note, map[string]string{"days": notifyDays, "amount": money(x.PriceMinor+tax(x.PriceMinor, s.cfg.TaxRateBP), x.Currency),
			"event": note + ":" + x.PastDueSince.Format(time.RFC3339) + ":" + notifyDays})
	}
	return nil
}

// cycleCancellations stops the gateway before the next charge of a
// cancelled subscription, and ends it (closing the store) at period end.
func (s *Service) cycleCancellations(ctx context.Context) error {
	now := s.clock.Now()
	gw := s.gateway(ctx)
	ids, err := s.storeIDs(ctx, `SELECT store_id FROM subscriptions WHERE cancel_requested_at IS NOT NULL AND status <> 'cancelled' AND (
		  (gateway_cancelled_at IS NULL AND gateway_subscription_ref IS NOT NULL AND current_period_end <= $1)
		  OR coalesce(CASE WHEN status = 'trialing' THEN trial_ends_at END, current_period_end) <= $2) LIMIT 500`, now.Add(gatewayCancelLead), now)
	if err != nil {
		return err
	}
	for _, id := range ids {
		var x sub
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			var err error
			x, err = s.loadSub(ctx, tx, id, false)
			return err
		})
		if err != nil {
			return err
		}
		if x.GatewayRef != nil && x.GatewayCancelledAt == nil && gw != nil {
			if err := gw.CancelRecurring(ctx, *x.GatewayRef); err != nil {
				s.log.WarnContext(ctx, "billing: gateway cancel failed", slog.String("store_id", id.String()), slog.Any("error", err))
				continue // retried next hour, before the charge date
			}
			if _, err := s.pool.Exec(ctx, `UPDATE subscriptions SET gateway_cancelled_at = $2 WHERE id = $1`, x.ID, now); err != nil {
				return err
			}
		}
		end := x.PeriodEnd
		if x.Status == "trialing" && x.TrialEndsAt != nil {
			end = *x.TrialEndsAt
		}
		if now.Before(end) {
			continue
		}
		var storeChanged bool
		err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			x, err := s.loadSub(ctx, tx, id, true)
			if err != nil || x.Status == "cancelled" {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'cancelled', cancelled_at = $2, version = version + 1 WHERE id = $1`, x.ID, now); err != nil {
				return err
			}
			if storeChanged, err = s.setStoreStatus(ctx, tx, x, tenancy.StatusClosed); err != nil {
				return err
			}
			return s.event(ctx, tx, id, "subscription_ended", "", nil)
		})
		if err != nil {
			return err
		}
		s.refresh(ctx, id, storeChanged)
		s.notify(ctx, id, "billing_store_closed", map[string]string{"event": "ended:" + end.Format(time.RFC3339)})
	}
	return nil
}

// cycleUsage records each live store's usage once a day (meters' history).
func (s *Service) cycleUsage(ctx context.Context) error {
	today := s.clock.Now().In(doha).Format(time.DateOnly)
	var done bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM usage_records WHERE period_day = $1)`, today).Scan(&done); err != nil || done {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO usage_records (store_id, metric, period_day, quantity)
		SELECT st.id, m.metric, $1::date, m.quantity FROM stores st CROSS JOIN LATERAL (VALUES
		  ('staff_seats', (SELECT count(*) FROM store_members WHERE store_id = st.id AND kind = 'staff')),
		  ('locations', (SELECT count(*) FROM locations WHERE store_id = st.id AND is_active)),
		  ('locales', (SELECT count(*) FROM store_locales WHERE store_id = st.id)),
		  ('files_bytes', coalesce((SELECT bytes_used FROM storage_usage WHERE store_id = st.id), 0)),
		  ('products', (SELECT count(*) FROM products WHERE store_id = st.id))
		) AS m(metric, quantity)
		WHERE st.status IN ('trial', 'active', 'paused', 'frozen')
		ON CONFLICT (store_id, metric, period_day) DO UPDATE SET quantity = excluded.quantity`, today)
	return err
}

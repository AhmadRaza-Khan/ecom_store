package inventory

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/inventory/inventorydb"
	"github.com/ecom-platform/ecom/internal/outbox"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
)

func newEmitter(jc *jobs.Client) outbox.Emitter { return outbox.Emitter{Jobs: jc} }

// verifySQL finds (item, location, state) where the ledger sum differs from
// the level column (specs 09 §8). $1 = store id. Append a final SELECT.
const verifySQL = `WITH ledger AS (
  SELECT inventory_item_id, location_id, state, sum(delta)::bigint AS total
  FROM inventory_adjustments WHERE store_id = $1 GROUP BY 1, 2, 3
), levels AS (
  SELECT l.inventory_item_id, l.location_id, s.state, s.qty::bigint AS qty
  FROM inventory_levels l
  CROSS JOIN LATERAL (VALUES ('available'::inventory_state, l.available), ('committed', l.committed), ('reserved', l.reserved),
    ('incoming', l.incoming), ('damaged', l.damaged), ('safety_stock', l.safety_stock), ('quality_control', l.quality_control)) AS s(state, qty)
  WHERE l.store_id = $1
), mismatches AS (
  SELECT coalesce(lv.inventory_item_id, lg.inventory_item_id) AS item, coalesce(lv.location_id, lg.location_id) AS location,
    coalesce(lv.state, lg.state) AS state, coalesce(lv.qty, 0) AS level, coalesce(lg.total, 0) AS ledger
  FROM levels lv FULL JOIN ledger lg USING (inventory_item_id, location_id, state)
  WHERE coalesce(lv.qty, 0) <> coalesce(lg.total, 0)
    -- Items deleted with their variant keep ledger history but no level row.
    AND (lv.inventory_item_id IS NOT NULL OR EXISTS (SELECT 1 FROM inventory_items i WHERE i.id = lg.inventory_item_id))
)`

// ---------- reservation expiry ----------

type ExpireReservationsArgs struct{}

func (ExpireReservationsArgs) Kind() string { return "inventory.expire_reservations" }

type ExpireReservationsWorker struct {
	river.WorkerDefaults[ExpireReservationsArgs]
	Inventory *Service
}

func (w *ExpireReservationsWorker) Work(ctx context.Context, _ *river.Job[ExpireReservationsArgs]) error {
	s := w.Inventory
	rows, err := inventorydb.New(s.pool).ExpiredCheckouts(ctx)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "reservation expiry"})
	for _, r := range rows {
		err := s.tdb.WithStore(ctx, r.StoreID, func(tx db.TenantTx) error {
			// Re-check under lock: the checkout may have completed meanwhile.
			res, err := inventorydb.New(tx).ReservationsOfCheckout(ctx, r.CheckoutID)
			if err != nil || len(res) == 0 || res[0].ExpiresAt.After(time.Now()) {
				return err
			}
			return s.Release(ctx, tx, r.CheckoutID)
		})
		if err != nil {
			s.log.WarnContext(ctx, "releasing expired reservation failed", slog.String("checkout_id", r.CheckoutID.String()), slog.Any("error", err))
		}
	}
	return nil
}

func ExpireReservationsJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return ExpireReservationsArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// ---------- nightly ledger verification ----------

type VerifyArgs struct{}

func (VerifyArgs) Kind() string { return "inventory.verify_ledger" }

type VerifyWorker struct {
	river.WorkerDefaults[VerifyArgs]
	Inventory *Service
}

func (w *VerifyWorker) Timeout(*river.Job[VerifyArgs]) time.Duration { return time.Hour }

func (w *VerifyWorker) Work(ctx context.Context, _ *river.Job[VerifyArgs]) error {
	s := w.Inventory
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT store_id FROM inventory_levels`)
	if err != nil {
		return err
	}
	var stores []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		stores = append(stores, id)
	}
	rows.Close()
	for _, id := range stores {
		var n int
		var sample string
		if err := s.pool.QueryRow(ctx, verifySQL+` SELECT count(*), coalesce(string_agg(item || '@' || location || ' ' || state || ': level ' || level || ' ledger ' || ledger, '; '), '')
			FROM (SELECT * FROM mismatches LIMIT 20) m`, id).Scan(&n, &sample); err != nil {
			return err
		}
		if n > 0 {
			s.log.ErrorContext(ctx, "inventory ledger mismatch", slog.String("store_id", id.String()), slog.Int("mismatches", n),
				slog.String("sample", sample), slog.Bool("ops_alert", true))
		}
	}
	return nil
}

func VerifyJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return VerifyArgs{}, nil }, nil)
}

// ---------- daily low-stock digest ----------

// Notifier is the notifications module (23).
type Notifier interface {
	NotifyOwner(ctx context.Context, storeID uuid.UUID, typ string, vars map[string]string) error
}

type DigestArgs struct{}

func (DigestArgs) Kind() string { return "inventory.low_stock_digest" }

type DigestWorker struct {
	river.WorkerDefaults[DigestArgs]
	Inventory *Service
	Notify    Notifier
}

func (w *DigestWorker) Work(ctx context.Context, _ *river.Job[DigestArgs]) error {
	s := w.Inventory
	rows, err := s.pool.Query(ctx, `SELECT store_id FROM inventory_settings WHERE low_stock_digest`)
	if err != nil {
		return err
	}
	var stores []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		stores = append(stores, id)
	}
	rows.Close()
	day := time.Now().UTC().Format("2006-01-02")
	for _, id := range stores {
		var count int
		var names string
		err := s.tdb.WithStore(ctx, id, func(tx db.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT count(*), coalesce(string_agg(name, ', ') FILTER (WHERE rn <= 10), '') FROM (
				SELECT p.title || CASE WHEN v.title <> 'Default Title' THEN ' (' || v.title || ')' ELSE '' END || ': ' || sum(l.available) AS name,
				  row_number() OVER (ORDER BY sum(l.available), p.title) AS rn
				FROM inventory_items i
				JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
				JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id AND p.deleted_at IS NULL AND p.status = 'active'
				JOIN inventory_levels l ON l.store_id = i.store_id AND l.inventory_item_id = i.id
				JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id AND loc.is_active
				LEFT JOIN inventory_settings st ON st.store_id = i.store_id
				WHERE i.tracked
				GROUP BY i.id, p.title, v.title, i.low_stock_threshold, st.low_stock_threshold
				HAVING sum(l.available) <= coalesce(i.low_stock_threshold, st.low_stock_threshold, 5)) low`).Scan(&count, &names)
		})
		if err != nil {
			s.log.WarnContext(ctx, "low stock digest failed", slog.String("store_id", id.String()), slog.Any("error", err))
			continue
		}
		if count == 0 || w.Notify == nil {
			continue
		}
		if err := w.Notify.NotifyOwner(ctx, id, "inventory_low_stock", map[string]string{"count": fmt.Sprint(count),
			"items": strings.TrimSpace(names), "event": day}); err != nil {
			s.log.WarnContext(ctx, "low stock notification failed", slog.String("store_id", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

func DigestJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return DigestArgs{}, nil }, nil)
}

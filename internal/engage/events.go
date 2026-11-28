package engage

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Subscribe connects the features to what happens in the store (worker).
func (s *Service) Subscribe(bus *outbox.Bus) {
	cod := func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a resource id we handle
		}
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err // sample data has no outside effects (specs 32)
		}
		// A post-purchase offer is on screen (specs-v2/61): ask once it's
		// settled, with the final total (order.receipt_released).
		if s.orders.ReceiptHeld(ctx, tx, id) {
			return nil
		}
		ctx, err = s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.startCOD(system(ctx, "Sooquna"), tx, id)
	}
	bus.Subscribe("engage.cod", "order.created", cod)
	bus.Subscribe("engage.cod_after_offer", "order.receipt_released", cod)
	// Back-in-stock conversions (specs-v2/49): an order within 7 days of an alert.
	bus.Subscribe("engage.stock_conversions", "order.created", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a resource id we handle
		}
		ctx, err = s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.stockConversions(ctx, tx, id)
	})
	bus.Subscribe("engage.review_requests", "order.fulfilled", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a resource id we handle
		}
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err // sample data has no outside effects (specs 32)
		}
		return s.scheduleReviewRequest(ctx, tx, id)
	})
	// Review requests follow delivery when the carrier reports it (specs-v2/48).
	bus.Subscribe("engage.review_delivered", "fulfillment_event.created", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		var d struct {
			Status string `json:"status"`
		}
		if err != nil || json.Unmarshal(e.Data, &d) != nil || d.Status != "delivered" {
			return nil //nolint:nilerr // not a delivery
		}
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err
		}
		ctx, err = s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.delivered(ctx, tx, id)
	})
	bus.Subscribe("engage.back_in_stock", "inventory_level.updated", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a resource id we handle
		}
		ctx, err = s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.restocked(ctx, tx, id)
	})
}

// ---------- periodic work ----------

// SweepArgs runs the timed parts: COD reminders and cancellations, review
// requests that are due, bestseller ranks.
type SweepArgs struct{}

func (SweepArgs) Kind() string { return "engage.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Engage *Service
	Pool   *pgxpool.Pool // sooquna_platform: sees every store
}

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	s := w.Engage
	stores := func(q string) []uuid.UUID {
		rows, err := w.Pool.Query(ctx, q)
		if err != nil {
			s.log.WarnContext(ctx, "engage sweep", slog.Any("error", err))
			return nil
		}
		list, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return list
	}
	for _, id := range stores(`SELECT DISTINCT store_id FROM orders WHERE cod_status = 'pending' AND cancelled_at IS NULL`) {
		if err := s.sweepCOD(ctx, id); err != nil {
			s.log.WarnContext(ctx, "cod sweep", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	rows, err := w.Pool.Query(ctx, `SELECT store_id, id FROM review_requests WHERE sent_at IS NULL AND send_at <= now() ORDER BY send_at LIMIT 500`)
	if err == nil {
		type due struct{ store, id uuid.UUID }
		list, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
			var d due
			return d, r.Scan(&d.store, &d.id)
		})
		for _, d := range list {
			if err := s.sendReviewRequest(ctx, d.store, d.id); err != nil {
				s.log.WarnContext(ctx, "review request", slog.String("store", d.store.String()), slog.Any("error", err))
			}
		}
	}
	// Later back-in-stock batches while stock remains (specs-v2/49).
	for _, id := range stores(`SELECT DISTINCT store_id FROM stock_notifications WHERE status = 'waiting'`) {
		if err := s.rebatchStock(ctx, id); err != nil {
			s.log.WarnContext(ctx, "back in stock batches", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	// Ranks once a day per store (stores with recent orders).
	for _, id := range stores(`SELECT DISTINCT o.store_id FROM orders o WHERE o.processed_at > now() - interval '365 days'
		AND NOT EXISTS (SELECT 1 FROM product_sales_ranks r WHERE r.store_id = o.store_id AND r.updated_at > now() - interval '20 hours')`) {
		if err := s.rankBestsellers(ctx, id); err != nil {
			s.log.WarnContext(ctx, "bestsellers", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

// SweepJob runs every 10 minutes.
func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(10*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// rankBestsellers ranks products by units sold over the store's window
// (product badges); only the top ones are kept.
func (s *Service) rankBestsellers(ctx context.Context, storeID uuid.UUID) error {
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		set := s.set(ctx, tx)
		days, top := set.Int(features.ProductBadges, "bestseller_days"), set.Int(features.ProductBadges, "bestseller_count")
		if _, err := tx.Exec(ctx, `DELETE FROM product_sales_ranks`); err != nil {
			return err
		}
		if !set.On(features.ProductBadges) {
			// keep a marker row-free table; the sweep checks again tomorrow
			return nil
		}
		_, err := tx.Exec(ctx, `INSERT INTO product_sales_ranks (store_id, product_id, units, rank)
			SELECT $1, product_id, units, rank FROM (
			  SELECT l.product_id, sum(l.quantity - l.refunded_quantity)::int AS units,
			         rank() OVER (ORDER BY sum(l.quantity - l.refunded_quantity) DESC)::int AS rank
			  FROM order_lines l JOIN orders o ON o.store_id = l.store_id AND o.id = l.order_id
			  WHERE o.cancelled_at IS NULL AND o.processed_at > now() - make_interval(days => $2) AND l.product_id IS NOT NULL AND NOT l.gift_card
			  GROUP BY l.product_id HAVING sum(l.quantity - l.refunded_quantity) > 0) ranked
			WHERE rank <= $3`, storeID, int(days), int(top))
		return err
	})
}

// RankNow recomputes a store's bestsellers (tests, and after the setting changes).
func (s *Service) RankNow(ctx context.Context, storeID uuid.UUID) error {
	return s.rankBestsellers(ctx, storeID)
}

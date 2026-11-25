package analytics

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Order facts are rebuilt from the order tables on every order event, so
// they always match them (spec: reports reconcile exactly). Definitions
// (Sooquna's): gross = price × quantity as sold; discounts = line discounts;
// returns = refunded line value (on the refund's day); net = gross −
// discounts − returns, without tax when prices include it; total = what was
// charged minus what was refunded.

// Subscribe keeps facts and rollups current (worker).
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("analytics.facts", "order.*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an order id: nothing to record
		}
		ctx, err = s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.SyncOrder(ctx, tx, id)
	})
}

// SyncOrder rebuilds one order's facts and the rollups of the days it touches.
func (s *Service) SyncOrder(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	tz := current(ctx).Timezone
	if tz == "" {
		tz = "UTC"
	}
	var exists, hidden bool
	if err := tx.QueryRow(ctx, `SELECT true, o.is_sample AND NOT coalesce((SELECT sample_in_reports FROM store_settings), false)
		FROM orders o WHERE o.id = $1`, orderID).Scan(&exists, &hidden); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !exists {
		return dropOrderFacts(ctx, tx, orderID) // deleted (sample data removal)
	}
	// Sample orders stay out of reports unless the store shows them (specs 32).
	if hidden {
		return dropOrderFacts(ctx, tx, orderID)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO fact_orders (store_id, order_id, processed_at, day, name, source, customer_id, first_order, currency, gross, discounts, returns, net,
		  shipping, tax, total, refunded, units, payment_method, financial_status, fulfilled_at, delivered_at, cancelled, country, city, session_id, channel,
		  utm_source, utm_medium, utm_campaign, discount_codes, staff, courier, updated_at)
		SELECT o.store_id, o.id, o.processed_at, (o.processed_at AT TIME ZONE $2)::date, o.name, o.source, o.customer_id,
		  o.customer_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM orders p WHERE p.customer_id = o.customer_id AND p.cancelled_at IS NULL
		    AND (p.processed_at, p.id) < (o.processed_at, o.id)),
		  o.currency, l.gross, l.discounts, coalesce(r.lines, 0),
		  l.gross - l.discounts - coalesce(r.lines, 0) - CASE WHEN o.taxes_included THEN l.tax - coalesce(r.tax, 0) ELSE 0 END,
		  o.total_shipping - coalesce(r.shipping, 0), o.total_tax - coalesce(r.tax, 0), o.total - coalesce(r.amount, 0), coalesce(r.amount, 0),
		  l.units, o.payment_method, o.financial_status::text,
		  (SELECT min(f.created_at) FROM fulfillments f WHERE f.order_id = o.id AND f.status = 'success'),
		  (SELECT max(f.updated_at) FROM fulfillments f WHERE f.order_id = o.id AND f.status = 'success' AND f.shipment_status = 'delivered'),
		  o.cancelled_at IS NOT NULL, coalesce(o.shipping_address->>'country_code', o.billing_address->>'country_code', ''),
		  coalesce(o.shipping_address->>'city', ''), a.id, CASE WHEN o.conversation_id IS NOT NULL AND coalesce(a.channel, 'direct') = 'direct' THEN 'whatsapp'
		    ELSE coalesce(a.channel, CASE WHEN o.source IN ('web', 'sample') THEN 'direct' ELSE o.source END) END,
		  coalesce(a.utm_source, ''), coalesce(a.utm_medium, ''), coalesce(a.utm_campaign, ''), o.discount_codes,
		  coalesce((SELECT e.author_name FROM order_events e WHERE e.order_id = o.id AND e.kind = 'placed' AND e.author_type = 'user' LIMIT 1), ''),
		  coalesce((SELECT sh.carrier FROM shipments sh WHERE sh.order_id = o.id ORDER BY sh.created_at LIMIT 1), ''), now()
		FROM orders o
		CROSS JOIN LATERAL (SELECT coalesce(sum(price * quantity), 0) AS gross, coalesce(sum(total_discount), 0) AS discounts,
		  coalesce(sum(tax), 0) AS tax, coalesce(sum(quantity), 0)::int AS units FROM order_lines WHERE order_id = o.id) l
		LEFT JOIN LATERAL (SELECT sum(rf.amount) AS amount, sum(rf.shipping_amount) AS shipping,
		  (SELECT sum(rl.subtotal) FROM refund_lines rl JOIN refunds x ON x.store_id = rl.store_id AND x.id = rl.refund_id WHERE x.order_id = o.id) AS lines,
		  (SELECT sum(rl.tax) FROM refund_lines rl JOIN refunds x ON x.store_id = rl.store_id AND x.id = rl.refund_id WHERE x.order_id = o.id) AS tax
		  FROM refunds rf WHERE rf.order_id = o.id) r ON true
		LEFT JOIN checkouts c ON c.store_id = o.store_id AND c.id = o.checkout_id
		LEFT JOIN analytics_sessions a ON a.store_id = o.store_id AND a.id = c.analytics_session
		WHERE o.id = $1
		ON CONFLICT (store_id, order_id) DO UPDATE SET day = excluded.day, gross = excluded.gross, discounts = excluded.discounts, returns = excluded.returns,
		  net = excluded.net, shipping = excluded.shipping, tax = excluded.tax, total = excluded.total, refunded = excluded.refunded, units = excluded.units,
		  payment_method = excluded.payment_method, financial_status = excluded.financial_status, fulfilled_at = excluded.fulfilled_at,
		  delivered_at = excluded.delivered_at, cancelled = excluded.cancelled, country = excluded.country, city = excluded.city,
		  session_id = excluded.session_id, channel = excluded.channel, utm_source = excluded.utm_source, utm_medium = excluded.utm_medium,
		  utm_campaign = excluded.utm_campaign, discount_codes = excluded.discount_codes, courier = excluded.courier, updated_at = now()`,
		orderID, tz); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO fact_order_lines (store_id, order_id, line_id, day, product_id, variant_id, title, variant, sku, vendor, product_type, quantity, refunded,
		  gross, discount, returns, net, tax, cost, cancelled)
		SELECT l.store_id, l.order_id, l.id, f.day, l.product_id, l.variant_id, l.title, l.variant_title, l.sku, l.vendor,
		  coalesce((SELECT p.product_type FROM products p WHERE p.id = l.product_id), ''), l.quantity, l.refunded_quantity,
		  l.price * l.quantity, l.total_discount, coalesce(r.subtotal, 0),
		  l.price * l.quantity - l.total_discount - coalesce(r.subtotal, 0) - CASE WHEN o.taxes_included THEN l.tax - coalesce(r.tax, 0) ELSE 0 END,
		  l.tax - coalesce(r.tax, 0), (SELECT v.cost FROM variants v WHERE v.id = l.variant_id) * (l.quantity - l.refunded_quantity), f.cancelled
		FROM order_lines l JOIN orders o ON o.store_id = l.store_id AND o.id = l.order_id
		JOIN fact_orders f ON f.store_id = l.store_id AND f.order_id = l.order_id
		LEFT JOIN LATERAL (SELECT sum(rl.subtotal) AS subtotal, sum(rl.tax) AS tax FROM refund_lines rl WHERE rl.order_line_id = l.id) r ON true
		WHERE l.order_id = $1
		ON CONFLICT (store_id, order_id, line_id) DO UPDATE SET day = excluded.day, refunded = excluded.refunded, returns = excluded.returns,
		  net = excluded.net, tax = excluded.tax, cost = excluded.cost, cancelled = excluded.cancelled`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO fact_refunds (store_id, refund_id, order_id, day, amount, lines, shipping, units)
		SELECT rf.store_id, rf.id, rf.order_id, (rf.created_at AT TIME ZONE $2)::date, rf.amount,
		  coalesce((SELECT sum(subtotal) FROM refund_lines WHERE refund_id = rf.id), 0), rf.shipping_amount,
		  coalesce((SELECT sum(quantity) FROM refund_lines WHERE refund_id = rf.id), 0)::int
		FROM refunds rf WHERE rf.order_id = $1
		ON CONFLICT (store_id, refund_id) DO NOTHING`, orderID, tz); err != nil {
		return err
	}
	// The session converted.
	if _, err := tx.Exec(ctx, `UPDATE analytics_sessions a SET converted = true, order_id = $1 FROM fact_orders f
		WHERE f.order_id = $1 AND a.id = f.session_id AND NOT a.converted`, orderID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT day FROM fact_orders WHERE order_id = $1 UNION SELECT day FROM fact_refunds WHERE order_id = $1`, orderID)
	if err != nil {
		return err
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return err
	}
	for _, d := range days {
		if err := rollupSales(ctx, tx, d); err != nil {
			return err
		}
		if err := rollupProductSales(ctx, tx, d); err != nil {
			return err
		}
	}
	return nil
}

// dropOrderFacts removes an order's facts and rebuilds the days they counted in.
func dropOrderFacts(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT day FROM fact_orders WHERE order_id = $1 UNION SELECT day FROM fact_refunds WHERE order_id = $1`, orderID)
	if err != nil {
		return err
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(days) == 0 {
		return err
	}
	for _, q := range []string{`DELETE FROM fact_order_lines WHERE order_id = $1`, `DELETE FROM fact_refunds WHERE order_id = $1`,
		`DELETE FROM fact_orders WHERE order_id = $1`} {
		if _, err := tx.Exec(ctx, q, orderID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE analytics_sessions SET converted = false, order_id = NULL WHERE order_id = $1`, orderID); err != nil {
		return err
	}
	for _, d := range days {
		if err := rollupSales(ctx, tx, d); err != nil {
			return err
		}
		if err := rollupProductSales(ctx, tx, d); err != nil {
			return err
		}
	}
	return nil
}

// SyncSampleOrders re-applies the "show sample data in reports" choice to
// every sample order (after the setting changes, or sample orders were
// backdated).
func (s *Service) SyncSampleOrders(ctx context.Context, tx db.TenantTx) error {
	rows, err := tx.Query(ctx, `SELECT id FROM orders WHERE is_sample ORDER BY processed_at`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range list {
		if err := s.SyncOrder(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// rollupSales rebuilds one day's sales: orders by their day (as charged),
// refunds by the refund's day; total = charged − refunded, exactly.
func rollupSales(ctx context.Context, tx db.TenantTx, day time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO rollup_daily_sales (store_id, day, orders, gross, discounts, returns, net, shipping, tax, total, units, customers, new_customers)
		SELECT $1, $2::date, coalesce(o.orders, 0), coalesce(o.gross, 0), coalesce(o.discounts, 0), coalesce(r.lines, 0),
		  coalesce(o.gross, 0) - coalesce(o.discounts, 0) - coalesce(r.lines, 0)
		    - (coalesce(o.incl_tax, 0) - coalesce(r.incl_tax, 0)),
		  coalesce(o.shipping, 0) - coalesce(r.shipping, 0), coalesce(o.tax, 0) - coalesce(r.tax, 0), coalesce(o.charged, 0) - coalesce(r.amount, 0),
		  coalesce(o.units, 0), coalesce(o.customers, 0), coalesce(o.new_customers, 0)
		FROM (SELECT count(*)::int AS orders, sum(f.gross) AS gross, sum(f.discounts) AS discounts, sum(x.total_shipping) AS shipping,
		        sum(x.total_tax) AS tax, sum(x.total) AS charged, sum(f.units)::int AS units, count(DISTINCT f.customer_id)::int AS customers,
		        count(*) FILTER (WHERE f.first_order)::int AS new_customers,
		        sum(CASE WHEN x.taxes_included THEN x.total_tax ELSE 0 END) AS incl_tax
		      FROM fact_orders f JOIN orders x ON x.store_id = f.store_id AND x.id = f.order_id
		      WHERE f.day = $2::date AND NOT f.cancelled) o,
		     (SELECT sum(rf.amount) AS amount, sum(rf.lines) AS lines, sum(rf.shipping) AS shipping,
		        sum(greatest(rf.amount - rf.lines - rf.shipping, 0)) AS tax,
		        sum(CASE WHEN x.taxes_included THEN (SELECT coalesce(sum(rl.tax), 0) FROM refund_lines rl WHERE rl.refund_id = rf.refund_id) ELSE 0 END) AS incl_tax
		      FROM fact_refunds rf JOIN orders x ON x.store_id = rf.store_id AND x.id = rf.order_id WHERE rf.day = $2::date AND x.cancelled_at IS NULL) r
		ON CONFLICT (store_id, day) DO UPDATE SET orders = excluded.orders, gross = excluded.gross, discounts = excluded.discounts,
		  returns = excluded.returns, net = excluded.net, shipping = excluded.shipping, tax = excluded.tax, total = excluded.total,
		  units = excluded.units, customers = excluded.customers, new_customers = excluded.new_customers`, tx.StoreID(), day)
	return err
}

func rollupProductSales(ctx context.Context, tx db.TenantTx, day time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE rollup_product_daily SET orders = 0, units = 0, sales = 0 WHERE day = $1::date`, day); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO rollup_product_daily (store_id, day, product_id, orders, units, sales)
		SELECT $1, $2::date, product_id, count(DISTINCT order_id)::int, sum(quantity - refunded)::int, sum(net)
		FROM fact_order_lines WHERE day = $2::date AND product_id IS NOT NULL AND NOT cancelled GROUP BY product_id
		ON CONFLICT (store_id, day, product_id) DO UPDATE SET orders = excluded.orders, units = excluded.units, sales = excluded.sales`, tx.StoreID(), day)
	return err
}

// rollupTraffic rebuilds a day's sessions and product views/adds from the
// collected events (job, for today and yesterday).
func rollupTraffic(ctx context.Context, tx db.TenantTx, day time.Time, tz string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO rollup_daily_traffic (store_id, day, sessions, visitors, pageviews, added_to_cart, reached_checkout, converted, returning_sessions)
		SELECT $1, $2::date, count(*)::int, count(DISTINCT coalesce(visitor_id, id))::int, coalesce(sum(pageviews), 0)::int,
		  count(*) FILTER (WHERE added_to_cart)::int, count(*) FILTER (WHERE reached_checkout)::int, count(*) FILTER (WHERE converted)::int,
		  count(*) FILTER (WHERE is_returning)::int
		FROM analytics_sessions WHERE day = $2::date
		ON CONFLICT (store_id, day) DO UPDATE SET sessions = excluded.sessions, visitors = excluded.visitors, pageviews = excluded.pageviews,
		  added_to_cart = excluded.added_to_cart, reached_checkout = excluded.reached_checkout, converted = excluded.converted, returning_sessions = excluded.returning_sessions`,
		tx.StoreID(), day); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO rollup_product_daily (store_id, day, product_id, views, added)
		SELECT $1, $2::date, product_id, count(*) FILTER (WHERE type = 'product_viewed')::int, count(*) FILTER (WHERE type = 'product_added_to_cart')::int
		FROM analytics_events
		WHERE ts >= ($2::date::timestamp AT TIME ZONE $3) AND ts < (($2::date + 1)::timestamp AT TIME ZONE $3)
		  AND product_id IS NOT NULL AND type IN ('product_viewed', 'product_added_to_cart')
		GROUP BY product_id
		ON CONFLICT (store_id, day, product_id) DO UPDATE SET views = excluded.views, added = excluded.added`, tx.StoreID(), day, tz)
	return err
}

// ---------- periodic work ----------

// RollupArgs refreshes traffic rollups (every 10 minutes for today and
// yesterday), maintains event partitions, and once a night checks that the
// sales rollups still match the orders.
type RollupArgs struct{}

func (RollupArgs) Kind() string { return "analytics.rollup" }

type RollupWorker struct {
	river.WorkerDefaults[RollupArgs]
	Analytics *Service
	Pool      *pgxpool.Pool
}

func (w *RollupWorker) Work(ctx context.Context, _ *river.Job[RollupArgs]) error {
	s := w.Analytics
	if _, err := w.Pool.Exec(ctx, `SELECT ensure_analytics_partitions(now()::date - 1, 10)`); err != nil {
		return err
	}
	rows, err := w.Pool.Query(ctx, `SELECT DISTINCT store_id FROM analytics_sessions WHERE last_seen_at > now() - interval '2 days'`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		sctx, err := s.forStore(ctx, id)
		if err != nil {
			continue
		}
		tz := current(sctx).Timezone
		loc := location(tz)
		if tz == "" {
			tz = "UTC"
		}
		now := time.Now().In(loc)
		for _, d := range []time.Time{now, now.AddDate(0, 0, -1)} {
			day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
			if err := s.tdb.WithStore(sctx, id, func(tx db.TenantTx) error { return rollupTraffic(sctx, tx, day, tz) }); err != nil {
				s.log.WarnContext(ctx, "traffic rollup", slog.String("store", id.String()), slog.Any("error", err))
			}
		}
	}
	return nil
}

func RollupJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(10*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return RollupArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// RetentionArgs drops event partitions past the longest retention, and
// reconciles yesterday's sales rollups with the orders (nightly).
type RetentionArgs struct{}

func (RetentionArgs) Kind() string { return "analytics.retention" }

type RetentionWorker struct {
	river.WorkerDefaults[RetentionArgs]
	Analytics *Service
	Pool      *pgxpool.Pool
}

func (w *RetentionWorker) Work(ctx context.Context, _ *river.Job[RetentionArgs]) error {
	s := w.Analytics
	var keep int
	if err := w.Pool.QueryRow(ctx, `SELECT coalesce(max(retention_days), 395) FROM analytics_settings`).Scan(&keep); err != nil {
		return err
	}
	rows, err := w.Pool.Query(ctx, `SELECT drop_analytics_partitions($1)`, max(keep, 395))
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			s.log.InfoContext(ctx, "dropped analytics partition", slog.String("partition", name))
		}
	}
	rows.Close()
	// Reconcile: any order whose fact is missing or stale is rebuilt.
	rows, err = w.Pool.Query(ctx, `SELECT o.store_id, o.id FROM orders o LEFT JOIN fact_orders f ON f.store_id = o.store_id AND f.order_id = o.id
		WHERE o.updated_at > now() - interval '3 days' AND (f.order_id IS NULL OR f.updated_at < o.updated_at) LIMIT 5000`)
	if err != nil {
		return err
	}
	type pair struct{ store, order uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		return p, r.Scan(&p.store, &p.order)
	})
	if err != nil {
		return err
	}
	for _, p := range list {
		sctx, err := s.forStore(ctx, p.store)
		if err != nil {
			continue
		}
		if err := s.tdb.WithStore(sctx, p.store, func(tx db.TenantTx) error { return s.SyncOrder(sctx, tx, p.order) }); err != nil {
			s.log.WarnContext(ctx, "fact reconcile", slog.String("order", p.order.String()), slog.Any("error", err))
		}
	}
	if len(list) > 0 {
		s.log.InfoContext(ctx, "analytics reconcile rebuilt facts", slog.Int("orders", len(list)))
	}
	return nil
}

func RetentionJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return RetentionArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// RebuildStore recomputes every order's facts and rollups (backfill after
// install, and tests).
func (s *Service) RebuildStore(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM orders ORDER BY processed_at`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range list {
			if err := s.SyncOrder(ctx, tx, id); err != nil {
				return err
			}
		}
		tz := current(ctx).Timezone
		if tz == "" {
			tz = "UTC"
		}
		days, err := tx.Query(ctx, `SELECT DISTINCT day FROM analytics_sessions`)
		if err != nil {
			return err
		}
		dl, err := pgx.CollectRows(days, pgx.RowTo[time.Time])
		if err != nil {
			return err
		}
		for _, d := range dl {
			if err := rollupTraffic(ctx, tx, d, tz); err != nil {
				return err
			}
		}
		return nil
	})
}

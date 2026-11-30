package loyalty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Earning (specs-v2/50 §1): an order's points are pending when it's paid,
// and become available once it's fulfilled (or delivered) and the return
// window has passed. Refunds reverse them in proportion; a cancellation
// reverses what's left.

// Subscribe hooks the order, refund and review events.
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("loyalty.orders", "order.*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an order id
		}
		if sample, err := e.SampleWork(ctx, tx); err != nil || sample {
			return err
		}
		switch e.Type {
		case "order.created", "order.paid", "order.updated", "order.fulfilled":
			// Orders paid at creation (online, POS) only announce "created";
			// earning is once per order (its source key), so any of these may
			// find it paid first.
			if err := s.earnOrder(ctx, tx, id); err != nil {
				return err
			}
			return s.scheduleRelease(ctx, tx, id)
		case "order.cancelled":
			return s.reverseOrder(ctx, tx, id, "cancel:"+e.ID.String(), true)
		}
		return nil
	})
	bus.Subscribe("loyalty.fulfillments", "fulfillment.updated", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an order id
		}
		return s.scheduleRelease(ctx, tx, id)
	})
	bus.Subscribe("loyalty.refunds", "refund.created", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an order id
		}
		var d struct {
			RefundID string `json:"refund_id"`
		}
		_ = json.Unmarshal(e.Data, &d)
		ref := d.RefundID
		if ref == "" {
			ref = e.ID.String()
		}
		return s.reverseOrder(ctx, tx, id, "refund:"+ref, false)
	})
	bus.Subscribe("loyalty.reviews", "review.*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		if e.Type != "review.created" && e.Type != "review.updated" {
			return nil
		}
		var d struct {
			ID         string     `json:"id"`
			Status     string     `json:"status"`
			CustomerID *uuid.UUID `json:"customer_id"`
		}
		_ = json.Unmarshal(e.Data, &d)
		if d.Status != "published" || d.CustomerID == nil {
			return nil
		}
		p, err := programIn(ctx, tx)
		if err != nil || !p.Enabled || p.Earn.ReviewBonus <= 0 {
			return err
		}
		if _, err := s.ensureAccount(ctx, tx, *d.CustomerID); err != nil {
			return err
		}
		_, err = s.post(ctx, tx, Txn{CustomerID: *d.CustomerID, Kind: "earn", Bucket: "available", Points: p.Earn.ReviewBonus, Source: "review",
			SourceKey: "review:" + d.ID})
		return err
	})
}

type orderFacts struct {
	customer                                                *uuid.UUID
	currency                                                string
	subtotal, orderDiscount, shipping, tax, total, refunded int64
	taxesIncluded, sample                                   bool
	cancelled                                               bool
	financial                                               string
	fulfillment, delivery                                   string
	email, phone                                            string
	address                                                 []byte
}

func loadOrder(ctx context.Context, tx db.TenantTx, id uuid.UUID) (orderFacts, error) {
	var f orderFacts
	err := tx.QueryRow(ctx, `SELECT customer_id, currency, subtotal, order_discount, total_shipping, total_tax, total, total_refunded, taxes_included,
		is_sample, cancelled_at IS NOT NULL, fulfillment_status::text, delivery_method, coalesce(email, ''), coalesce(phone, ''), shipping_address,
		financial_status::text
		FROM orders WHERE id = $1`, id).Scan(&f.customer, &f.currency, &f.subtotal, &f.orderDiscount, &f.shipping, &f.tax, &f.total, &f.refunded,
		&f.taxesIncluded, &f.sample, &f.cancelled, &f.fulfillment, &f.delivery, &f.email, &f.phone, &f.address, &f.financial)
	return f, err
}

// earnBase is what earns points (store currency minor units).
func (p Program) earnBase(f orderFacts) int64 {
	base := f.subtotal - f.orderDiscount
	switch {
	case f.taxesIncluded && !p.Earn.IncludeTax:
		base -= f.tax
	case !f.taxesIncluded && p.Earn.IncludeTax:
		base += f.tax
	}
	if p.Earn.IncludeShipping {
		base += f.shipping
	}
	return max(base, 0)
}

// pointsFor is the points an amount earns (with a tier multiplier, percent).
func (p Program) pointsFor(amount int64, currency string, mult int64) int64 {
	exp, err := money.Currency(currency).Exponent()
	if err != nil {
		exp = 2
	}
	v := float64(amount) / math.Pow10(exp) * float64(p.Earn.PointsPerUnit) * float64(mult) / 100
	switch p.Earn.Rounding {
	case "ceil":
		return int64(math.Ceil(v - 1e-9))
	case "round":
		return int64(math.Round(v))
	}
	return int64(math.Floor(v + 1e-9))
}

func orderKey(id uuid.UUID) string { return "order:" + id.String() }

func (s *Service) earnOrder(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	p, err := programIn(ctx, tx)
	if err != nil || !p.Enabled {
		return err
	}
	f, err := loadOrder(ctx, tx, orderID)
	if err != nil || f.customer == nil || f.sample || f.cancelled {
		return err
	}
	// Paid (a partly refunded order was paid; its refund is reversed apart).
	if f.financial != "paid" && f.financial != "partially_refunded" {
		return nil
	}
	var known bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM loyalty_transactions WHERE order_id = $1 AND source = 'order')`, orderID).Scan(&known); err != nil || known {
		return err
	}
	if f.currency != current(ctx).Currency && current(ctx).Currency != "" {
		// Orders in another currency earn on their store-currency value: the
		// order keeps the presentment amounts only (later: exchange rates).
		return nil
	}
	a, err := s.ensureAccount(ctx, tx, *f.customer)
	if err != nil {
		return err
	}
	var firstOrder bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM loyalty_transactions WHERE customer_id = $1 AND source = 'order' AND order_id <> $2)`,
		*f.customer, orderID).Scan(&firstOrder); err != nil {
		return err
	}
	pts := p.pointsFor(p.earnBase(f), f.currency, p.multiplier(a))
	if _, err := s.post(ctx, tx, Txn{CustomerID: *f.customer, Kind: "pending", Bucket: "pending", Points: pts, Source: "order",
		SourceKey: orderKey(orderID), OrderID: &orderID}); err != nil {
		return err
	}
	if firstOrder && p.Earn.FirstOrderBonus > 0 {
		if _, err := s.post(ctx, tx, Txn{CustomerID: *f.customer, Kind: "pending", Bucket: "pending", Points: p.Earn.FirstOrderBonus,
			Source: "first_order", SourceKey: orderKey(orderID) + ":first", OrderID: &orderID}); err != nil {
			return err
		}
	}
	if err := s.referralOrdered(ctx, tx, *f.customer, orderID, f); err != nil {
		return err
	}
	return s.scheduleRelease(ctx, tx, orderID)
}

// scheduleRelease dates an order's pending points once it's fulfilled (or
// delivered): available after the return window.
func (s *Service) scheduleRelease(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	var waiting bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM loyalty_transactions WHERE order_id = $1 AND kind = 'pending' AND NOT released
		AND available_at IS NULL)`, orderID).Scan(&waiting); err != nil || !waiting {
		return err
	}
	p, err := programIn(ctx, tx)
	if err != nil {
		return err
	}
	f, err := loadOrder(ctx, tx, orderID)
	if err != nil || f.cancelled || f.fulfillment != "fulfilled" {
		return err
	}
	at := s.now()
	if p.Earn.ReleaseAfter == "delivered" && f.delivery != "pickup" && f.delivery != "none" {
		var pending int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM fulfillments WHERE order_id = $1 AND status <> 'cancelled'
			AND coalesce(shipment_status, '') <> 'delivered'`, orderID).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return nil
		}
	}
	due := at.AddDate(0, 0, p.Earn.ReturnDays)
	_, err = tx.Exec(ctx, `UPDATE loyalty_transactions SET available_at = $2 WHERE order_id = $1 AND kind = 'pending' AND NOT released
		AND available_at IS NULL`, orderID, due)
	return err
}

// remaining is what's left of a pending grant (after reversals).
func remaining(ctx context.Context, tx db.TenantTx, customer uuid.UUID, key string) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(points), 0) FROM loyalty_transactions WHERE customer_id = $1 AND bucket = 'pending'
		AND (source_key = $2 OR source_key LIKE $2 || ':reverse:%')`, customer, key).Scan(&n)
	return n, err
}

// reverseOrder takes back an order's points: in proportion to what was
// refunded, or all that's left (cancelled, fully refunded).
func (s *Service) reverseOrder(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, ref string, all bool) error {
	rows, err := tx.Query(ctx, `SELECT customer_id, source_key, points FROM loyalty_transactions WHERE order_id = $1 AND kind = 'pending'
		AND source_key IS NOT NULL ORDER BY created_at`, orderID)
	if err != nil {
		return err
	}
	type grant struct {
		customer uuid.UUID
		key      string
		points   int64
	}
	grants, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (grant, error) {
		var g grant
		return g, r.Scan(&g.customer, &g.key, &g.points)
	})
	if err != nil || len(grants) == 0 {
		return err
	}
	f, err := loadOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	full := all || f.cancelled || (f.total > 0 && f.refunded >= f.total)
	if _, err := s.ensureAccount(ctx, tx, grants[0].customer); err != nil { // lock the account
		return err
	}
	for _, g := range grants {
		var target int64
		switch {
		case full:
			target = g.points
		case g.key == orderKey(orderID) && f.total > 0:
			target = g.points * f.refunded / f.total // half refunded: half the points
		default:
			continue // bonuses stay unless the whole order goes
		}
		var done int64
		if err := tx.QueryRow(ctx, `SELECT coalesce(-sum(points), 0) FROM loyalty_transactions WHERE customer_id = $1 AND kind = 'reverse'
			AND source_key LIKE $2 || ':reverse:%'`, g.customer, g.key).Scan(&done); err != nil {
			return err
		}
		delta := target - done
		if delta <= 0 {
			continue
		}
		left, err := remaining(ctx, tx, g.customer, g.key)
		if err != nil {
			return err
		}
		fromPending := min(delta, max(left, 0))
		key := g.key + ":reverse:" + ref
		if _, err := s.post(ctx, tx, Txn{CustomerID: g.customer, Kind: "reverse", Bucket: "pending", Points: -fromPending, Source: "order",
			SourceKey: key, OrderID: &orderID}); err != nil {
			return err
		}
		if rest := delta - fromPending; rest > 0 {
			// Already available (or spent): the balance may go below zero.
			if _, err := s.post(ctx, tx, Txn{CustomerID: g.customer, Kind: "reverse", Bucket: "available", Points: -rest, Source: "order",
				SourceKey: key, OrderID: &orderID}); err != nil {
				return err
			}
		}
	}
	if full {
		if err := s.referralVoided(ctx, tx, orderID); err != nil {
			return err
		}
	}
	return s.updateTier(ctx, tx, grants[0].customer, false)
}

// release makes a pending grant available.
func (s *Service) release(ctx context.Context, tx db.TenantTx, id uuid.UUID) (uuid.UUID, int64, error) {
	var customer uuid.UUID
	var key string
	var orderID *uuid.UUID
	err := tx.QueryRow(ctx, `SELECT customer_id, source_key, order_id FROM loyalty_transactions WHERE id = $1 AND kind = 'pending' AND NOT released
		FOR UPDATE`, id).Scan(&customer, &key, &orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return customer, 0, nil
	}
	if err != nil {
		return customer, 0, err
	}
	if _, err := s.ensureAccount(ctx, tx, customer); err != nil {
		return customer, 0, err
	}
	left, err := remaining(ctx, tx, customer, key)
	if err != nil {
		return customer, 0, err
	}
	if left > 0 {
		for _, b := range []struct {
			bucket string
			pts    int64
		}{{"pending", -left}, {"available", left}} {
			if _, err := s.post(ctx, tx, Txn{CustomerID: customer, Kind: "release", Bucket: b.bucket, Points: b.pts, Source: "order",
				SourceKey: key, OrderID: orderID}); err != nil {
				return customer, 0, err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE loyalty_transactions SET released = true WHERE id = $1`, id); err != nil {
		return customer, 0, err
	}
	if orderID != nil {
		if err := s.referralReward(ctx, tx, *orderID); err != nil {
			return customer, 0, err
		}
	}
	return customer, max(left, 0), s.updateTier(ctx, tx, customer, true)
}

// tierValue is what tiers are measured on, over the program's period.
func (s *Service) tierValue(ctx context.Context, tx db.TenantTx, p Program, customer uuid.UUID) (int64, error) {
	since := time.Time{}
	if p.TierRules.PeriodMonths > 0 {
		since = s.now().AddDate(0, -p.TierRules.PeriodMonths, 0)
	}
	var v int64
	var err error
	if p.TierRules.Basis == "points" {
		err = tx.QueryRow(ctx, `SELECT coalesce(sum(points), 0) FROM loyalty_transactions WHERE customer_id = $1 AND bucket = 'available'
			AND points > 0 AND kind IN ('earn', 'release', 'adjust') AND created_at >= $2`, customer, since).Scan(&v)
	} else {
		err = tx.QueryRow(ctx, `SELECT coalesce(sum(total - total_refunded), 0) FROM orders WHERE customer_id = $1 AND cancelled_at IS NULL
			AND NOT is_sample AND financial_status IN ('paid', 'partially_refunded', 'partially_paid') AND processed_at >= $2`, customer, since).Scan(&v)
	}
	return v, err
}

// updateTier moves a customer up when they qualify (and, with down, down
// once their tier's time is over).
func (s *Service) updateTier(ctx context.Context, tx db.TenantTx, customer uuid.UUID, notifyUp bool) error {
	p, err := programIn(ctx, tx)
	if err != nil || len(p.Tiers) == 0 {
		return err
	}
	a, err := accountIn(ctx, tx, customer, false)
	if err != nil {
		return err
	}
	v, err := s.tierValue(ctx, tx, p, customer)
	if err != nil {
		return err
	}
	best := ""
	for _, t := range p.Tiers {
		if th, err := p.threshold(t, current(ctx).Currency); err == nil && v >= th {
			best = t.Key
		}
	}
	cur := p.tierRank(a.Tier)
	next := p.tierRank(best)
	now := s.now()
	var expires *time.Time
	if p.TierRules.PeriodMonths > 0 {
		e := now.AddDate(0, 12, 0)
		expires = &e
	}
	switch {
	case next > cur:
		if _, err := tx.Exec(ctx, `UPDATE loyalty_accounts SET tier = $2, tier_since = $3, tier_expires_at = $4 WHERE customer_id = $1`,
			customer, best, now, expires); err != nil {
			return err
		}
		if err := s.events.Emit(ctx, tx, "loyalty.tier_changed", outbox.Resource{Type: "loyalty_account", ID: customer.String()},
			map[string]any{"from": a.Tier, "to": best}); err != nil {
			return err
		}
		if notifyUp {
			t, _ := p.tierOf(best)
			return s.email(ctx, tx, customer, "loyalty_tier_upgraded", "tier:"+best, map[string]string{"tier": t.Name, "perks": t.Perks})
		}
	case next == cur && cur >= 0 && expires != nil:
		// Still qualifies: the tier is renewed.
		_, err = tx.Exec(ctx, `UPDATE loyalty_accounts SET tier_expires_at = $2 WHERE customer_id = $1`, customer, expires)
		return err
	case next < cur && a.TierExpiresAt != nil && now.After(*a.TierExpiresAt):
		if _, err := tx.Exec(ctx, `UPDATE loyalty_accounts SET tier = $2, tier_since = $3, tier_expires_at = $4 WHERE customer_id = $1`,
			customer, best, now, expires); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "loyalty.tier_changed", outbox.Resource{Type: "loyalty_account", ID: customer.String()},
			map[string]any{"from": a.Tier, "to": best})
	}
	return nil
}

// email sends a buyer email in the store's name (customers with an email).
func (s *Service) email(ctx context.Context, tx db.TenantTx, customer uuid.UUID, typ, key string, vars map[string]string) error {
	if s.notify == nil {
		return nil
	}
	var email, first, locale string
	var sample bool
	if err := tx.QueryRow(ctx, `SELECT coalesce(email::text, ''), first_name, locale, is_sample FROM customers WHERE id = $1 AND deleted_at IS NULL`,
		customer).Scan(&email, &first, &locale, &sample); errors.Is(err, pgx.ErrNoRows) || email == "" || sample {
		return nil
	} else if err != nil {
		return err
	}
	p, err := programIn(ctx, tx)
	if err != nil {
		return err
	}
	if vars == nil {
		vars = map[string]string{}
	}
	vars["program"] = p.Name
	vars["points_name"] = p.pointsName(locale)
	link := ""
	if s.cfg.StorefrontURL != nil {
		link = s.cfg.StorefrontURL(current(ctx).Handle) + "/account/rewards"
	}
	return s.notify.Send(ctx, tx, notify.Email{Type: typ, To: email, Name: first, Locale: locale, EventID: fmt.Sprintf("%s:%s:%s", typ, customer, key),
		RelatedType: "customer", RelatedID: customer.String(), Vars: vars, Link: link})
}

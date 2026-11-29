package upsell

import (
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// The buyer's side (checkout.PostPurchase): which offer shows, the offer
// page, and what accepting or declining does.

var _ checkout.PostPurchase = (*Service)(nil)

// manual methods: nothing is charged online, the order simply costs more.
var manualMethods = []string{payments.ProviderCOD, payments.ProviderBank, payments.ProviderManual}

// payKind is how an offer would be paid for: cod | manual | card, or ""
// when it can't be (pay later, redirect-only gateways, gift cards).
// kindFor adds card_otp: the order's saved card, confirmed on the
// provider's page.
func (s *Service) payKind(method string) string {
	switch {
	case method == payments.ProviderCOD:
		return "cod"
	case slices.Contains(manualMethods, method):
		return "manual"
	case s.payments != nil && s.payments.CanChargeAgain(method):
		return "card"
	}
	return ""
}

func (s *Service) minutes(ctx context.Context, tx db.TenantTx) (int64, bool) {
	if s.features == nil {
		return 0, false
	}
	set, err := s.features.Enabled(ctx, tx)
	if err != nil || !set.On(features.PostPurchaseOffers) {
		return 0, false
	}
	return min(max(set.Int(features.PostPurchaseOffers, "offer_minutes"), 5), 15), true
}

// orderFacts is what an offer's conditions look at.
type orderFacts struct {
	products    []uuid.UUID
	collections []uuid.UUID
	subtotal    int64
	country     string
	customer    *uuid.UUID
	seed        uuid.UUID // A/B: the same checkout always gets the same offer
}

func (c conditions) match(ctx context.Context, s *Service, tx db.TenantTx, f orderFacts) (bool, error) {
	if c.MinSubtotal > 0 && f.subtotal < c.MinSubtotal {
		return false, nil
	}
	if c.MaxSubtotal > 0 && f.subtotal > c.MaxSubtotal {
		return false, nil
	}
	if len(c.Countries) > 0 && !slices.Contains(c.Countries, f.country) {
		return false, nil
	}
	if len(c.ProductIDs) > 0 || len(c.CollectionIDs) > 0 {
		hit := slices.ContainsFunc(c.ProductIDs, func(id uuid.UUID) bool { return slices.Contains(f.products, id) }) ||
			slices.ContainsFunc(c.CollectionIDs, func(id uuid.UUID) bool { return slices.Contains(f.collections, id) })
		if !hit {
			return false, nil
		}
	}
	if len(c.SegmentIDs) > 0 {
		if f.customer == nil || s.customers == nil {
			return false, nil
		}
		in, err := s.customers.InSegments(ctx, tx, *f.customer, c.SegmentIDs)
		if err != nil {
			return false, err
		}
		if len(in) == 0 {
			return false, nil
		}
	}
	return true, nil
}

// choice is one variant the buyer can take.
type choice struct {
	ID        uuid.UUID
	Title     string
	Available bool
	Price     int64
}

// choices are the offer's variants with their stock (enough for the
// offer's quantity, or not tracked, or sold past zero).
func (s *Service) choices(ctx context.Context, tx db.TenantTx, o row) ([]choice, error) {
	rows, err := tx.Query(ctx, `SELECT v.id, CASE WHEN v.title = 'Default Title' THEN '' ELSE v.title END, v.price,
		NOT coalesce(i.tracked, false) OR v.inventory_policy::text = 'continue'
		  OR coalesce((SELECT sum(available) FROM inventory_levels lv WHERE lv.inventory_item_id = i.id), 0) >= $2
		FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.variant_id = v.id
		WHERE v.product_id = $1 AND p.deleted_at IS NULL AND p.status = 'active' AND NOT p.gift_card
		  AND (cardinality($3::uuid[]) = 0 OR v.id = ANY($3)) ORDER BY v.position`, o.Item.ProductID, o.Item.Quantity, o.Item.VariantIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (choice, error) {
		var c choice
		return c, r.Scan(&c.ID, &c.Title, &c.Price, &c.Available)
	})
}

func anyAvailable(cs []choice) bool {
	return slices.ContainsFunc(cs, func(c choice) bool { return c.Available })
}

// Pick chooses the offer for a checkout about to become an order: the
// highest-priority live offer whose conditions match and that has stock,
// not for something already in the order. Offers sharing a test group
// split orders between them.
func (s *Service) Pick(ctx context.Context, tx db.TenantTx, c *checkout.Checkout, b checkout.Breakdown, payment *checkout.PaymentResult) (*checkout.OfferPick, error) {
	mins, on := s.minutes(ctx, tx)
	if !on || b.TotalDue <= 0 {
		return nil, nil
	}
	kind := s.payKind(c.PaymentMethod)
	if kind == "" && payment != nil && payment.Status == "paid" && s.payments != nil && s.payments.HasSavedCard(ctx, tx, payment.AttemptID) {
		kind = "card_otp"
	}
	if kind == "" || (kind == "card" && (payment == nil || payment.Status != "paid")) {
		return nil, nil
	}
	f := orderFacts{subtotal: b.Subtotal, customer: c.CustomerID, seed: c.ID}
	if c.ShippingAddress != nil {
		f.country = c.ShippingAddress.CountryCode
	}
	for _, l := range b.Lines {
		f.products = append(f.products, l.ProductID)
	}
	if len(f.products) > 0 {
		rows, err := tx.Query(ctx, `SELECT DISTINCT collection_id FROM collection_products WHERE product_id = ANY($1)`, f.products)
		if err != nil {
			return nil, err
		}
		if f.collections, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT `+rowCols+` FROM post_purchase_offers WHERE status = 'active' ORDER BY priority DESC, created_at`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) { return scanRow(r) })
	if err != nil {
		return nil, err
	}
	now := s.now()
	var eligible []row
	for _, o := range list {
		if !o.live(now) || slices.Contains(f.products, o.Item.ProductID) {
			continue
		}
		ok, err := o.Conditions.match(ctx, s, tx, f)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		cs, err := s.choices(ctx, tx, o)
		if err != nil {
			return nil, err
		}
		if anyAvailable(cs) {
			eligible = append(eligible, o)
		}
	}
	// A/B: of each test group, the one this checkout falls on stays.
	groups := map[string][]uuid.UUID{}
	for _, o := range eligible {
		if o.ABGroup != "" {
			groups[o.ABGroup] = append(groups[o.ABGroup], o.ID)
		}
	}
	for _, o := range eligible {
		if g := groups[o.ABGroup]; o.ABGroup != "" && len(g) > 1 && g[bucket(f.seed, o.ABGroup, len(g))] != o.ID {
			continue
		}
		return &checkout.OfferPick{OfferID: o.ID, Until: now.Add(time.Duration(mins) * time.Minute)}, nil
	}
	return nil, nil
}

func bucket(seed uuid.UUID, group string, n int) int {
	h := fnv.New32a()
	_, _ = h.Write(seed[:])
	_, _ = h.Write([]byte(group))
	return int(h.Sum32() % uint32(n)) //nolint:gosec // n is small and positive
}

// Show records the offer as shown to the order (open until Until).
func (s *Service) Show(ctx context.Context, tx db.TenantTx, pick checkout.OfferPick, orderID uuid.UUID) error {
	return s.show(ctx, tx, pick.OfferID, orderID, pick.Until, false)
}

func (s *Service) show(ctx context.Context, tx db.TenantTx, offerID, orderID uuid.UUID, until time.Time, downsell bool) error {
	_, err := tx.Exec(ctx, `INSERT INTO post_purchase_offer_views (store_id, id, offer_id, order_id, downsell, expires_at, currency)
		SELECT $1, $2, $3, $4, $5, $6, currency FROM orders WHERE id = $4`, tx.StoreID(), ids.New(), offerID, orderID, downsell, until)
	return err
}

// openView is the order's offer waiting for an answer.
type openView struct {
	ID            uuid.UUID
	OfferID       uuid.UUID
	OrderID       uuid.UUID
	Downsell      bool
	ExpiresAt     time.Time
	Result        *string
	PayingVariant *uuid.UUID // confirming with the saved card
	PayingAt      *time.Time
}

func loadView(ctx context.Context, tx db.TenantTx, where string, args ...any) (openView, error) {
	var v openView
	err := tx.QueryRow(ctx, `SELECT id, offer_id, order_id, downsell, expires_at, result, paying_variant_id, paying_at
		FROM post_purchase_offer_views WHERE `+where+` FOR UPDATE`, args...).
		Scan(&v.ID, &v.OfferID, &v.OrderID, &v.Downsell, &v.ExpiresAt, &v.Result, &v.PayingVariant, &v.PayingAt)
	return v, err
}

func (s *Service) resolve(ctx context.Context, tx db.TenantTx, viewID uuid.UUID, result string) error {
	_, err := tx.Exec(ctx, `UPDATE post_purchase_offer_views SET result = $2, resolved_at = now() WHERE id = $1 AND result IS NULL`, viewID, result)
	return err
}

// finish ends the offer step: the confirmation, COD confirmation and
// invoice go out with the order as it is now.
func (s *Service) finish(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	return s.orders.ReleaseReceipt(ctx, tx, orderID)
}

// Offer is the order's open offer for its page; one past its time is
// closed here (the sweep would close it a minute later).
func (s *Service) Offer(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) (*checkout.OfferPage, error) {
	v, err := loadView(ctx, tx, `order_id = $1 AND result IS NULL`, orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !s.now().Before(v.ExpiresAt) {
		if err := s.resolve(ctx, tx, v.ID, "expired"); err != nil {
			return nil, err
		}
		return nil, s.finish(ctx, tx, orderID)
	}
	o, err := loadRow(ctx, tx, v.OfferID, false)
	if errors.Is(err, ErrNotFound) {
		return nil, s.closeUnavailable(ctx, tx, v, orderID)
	}
	if err != nil {
		return nil, err
	}
	cs, err := s.choices(ctx, tx, o)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(cs, func(c choice) bool { return c.Available })
	if i < 0 {
		return nil, s.closeUnavailable(ctx, tx, v, orderID)
	}
	var method string
	if err := tx.QueryRow(ctx, `SELECT payment_method FROM orders WHERE id = $1`, orderID).Scan(&method); err != nil {
		return nil, err
	}
	first := cs[i]
	preview, err := s.orders.PreviewPostPurchase(ctx, tx, orderID, orders.PostPurchaseAdd{OfferID: o.ID, OfferName: o.Name, VariantID: first.ID,
		Quantity: o.Item.Quantity, UnitDiscount: o.Discount.unitDiscount(first.Price)})
	if err != nil {
		s.log.WarnContext(ctx, "post-purchase offer preview", "order_id", orderID, "error", err)
		return nil, s.closeUnavailable(ctx, tx, v, orderID)
	}
	page := &checkout.OfferPage{ViewID: v.ID, Downsell: v.Downsell, ExpiresAt: v.ExpiresAt, Message: o.Message, Quantity: o.Item.Quantity,
		UnitPrice: first.Price, UnitFinal: first.Price - o.Discount.unitDiscount(first.Price), Added: preview.Added,
		Payment: s.kindFor(ctx, tx, orderID, method), Paying: v.PayingAt != nil}
	if o.Discount.Type == "percentage" {
		page.Percent = o.Discount.Percent
	}
	if vs, err := s.catalog.CartVariants(ctx, tx, []uuid.UUID{first.ID}); err == nil {
		cv := vs[first.ID]
		page.ProductTitle, page.Image, page.ImageAlt = cv.ProductTitle, cv.Image, cv.ImageAlt
	}
	for _, c := range cs {
		title := c.Title
		if title == "" {
			title = page.ProductTitle
		}
		page.Variants = append(page.Variants, checkout.OfferVariant{ID: c.ID, Title: title, Available: c.Available})
	}
	return page, nil
}

// closeUnavailable: the offer can't be taken any more (sold out, deleted).
func (s *Service) closeUnavailable(ctx context.Context, tx db.TenantTx, v openView, orderID uuid.UUID) error {
	if err := s.resolve(ctx, tx, v.ID, "unavailable"); err != nil {
		return err
	}
	return s.finish(ctx, tx, orderID)
}

// Respond takes the buyer's answer. The view is locked, and only an open
// one changes: a second answer (a reload, a double click) gets the first
// one's result, so nothing is added or charged twice.
func (s *Service) Respond(ctx context.Context, orderID uuid.UUID, in checkout.OfferResponse) (checkout.OfferOutcome, error) {
	var out checkout.OfferOutcome
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		v, err := loadView(ctx, tx, `id = $1 AND order_id = $2`, in.ViewID, orderID)
		if errors.Is(err, pgx.ErrNoRows) {
			out.Result = "unavailable"
			return nil
		}
		if err != nil {
			return err
		}
		if v.Result != nil {
			out.Result = *v.Result
			if out.Result == "declined" {
				// The second offer, if one followed, is the open one.
				var open bool
				_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM post_purchase_offer_views WHERE order_id = $1 AND result IS NULL)`, orderID).Scan(&open)
				out.Next = open
			}
			return nil
		}
		if !s.now().Before(v.ExpiresAt) {
			out.Result = "expired"
			if err := s.resolve(ctx, tx, v.ID, "expired"); err != nil {
				return err
			}
			return s.finish(ctx, tx, orderID)
		}
		if !in.Accept {
			out.Result = "declined"
			if err := s.resolve(ctx, tx, v.ID, "declined"); err != nil {
				return err
			}
			if !v.Downsell {
				next, err := s.downsell(ctx, tx, v, orderID)
				if err != nil || next {
					out.Next = next
					return err
				}
			}
			return s.finish(ctx, tx, orderID)
		}
		if v.PayingAt != nil { // already on its way: back to the provider's page
			out.Result = "paying" // a reload or second click: the payment already started
			out.Redirect, err = s.resumePayment(ctx, tx, v)
			return err
		}
		if s.kindFor(ctx, tx, orderID, "") == "card_otp" {
			if out.Result, out.Redirect, err = s.startPayment(ctx, tx, v, orderID, in.VariantID); err != nil || out.Result != "" {
				if err == nil && out.Redirect == "" {
					err = s.finish(ctx, tx, orderID)
				}
				return err
			}
		}
		out.Result, err = s.accept(ctx, tx, v, orderID, in.VariantID)
		if err != nil {
			return err
		}
		return s.finish(ctx, tx, orderID)
	})
	return out, err
}

// downsell shows the offer's second offer, until the same time.
func (s *Service) downsell(ctx context.Context, tx db.TenantTx, v openView, orderID uuid.UUID) (bool, error) {
	var next *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT downsell_offer_id FROM post_purchase_offers WHERE id = $1`, v.OfferID).Scan(&next); err != nil || next == nil {
		return false, nil //nolint:nilerr // the first offer is gone: no second one
	}
	o, err := loadRow(ctx, tx, *next, false)
	if errors.Is(err, ErrNotFound) || (err == nil && !o.live(s.now())) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var inOrder bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_lines WHERE order_id = $1 AND product_id = $2 AND quantity > 0)`, orderID,
		o.Item.ProductID).Scan(&inOrder); err != nil {
		return false, err
	}
	cs, err := s.choices(ctx, tx, o)
	if err != nil || inOrder || !anyAvailable(cs) {
		return false, err
	}
	return true, s.show(ctx, tx, o.ID, orderID, v.ExpiresAt, true)
}

// accept adds the item and, for card orders, charges the card. Both happen
// in a savepoint: a declined charge leaves the order as it was.
func (s *Service) accept(ctx context.Context, tx db.TenantTx, v openView, orderID uuid.UUID, variant *uuid.UUID) (string, error) {
	o, err := loadRow(ctx, tx, v.OfferID, false)
	if errors.Is(err, ErrNotFound) {
		return "unavailable", s.resolve(ctx, tx, v.ID, "unavailable")
	}
	if err != nil {
		return "", err
	}
	cs, err := s.choices(ctx, tx, o)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(cs, func(c choice) bool { return c.Available && (variant == nil || c.ID == *variant) })
	if i < 0 {
		return "unavailable", s.resolve(ctx, tx, v.ID, "unavailable")
	}
	pick := cs[i]
	var method, currency string
	if err := tx.QueryRow(ctx, `SELECT payment_method, currency FROM orders WHERE id = $1`, orderID).Scan(&method, &currency); err != nil {
		return "", err
	}
	kind := s.kindFor(ctx, tx, orderID, method)
	if kind == "" {
		return "unavailable", s.resolve(ctx, tx, v.ID, "unavailable")
	}
	sp, err := tx.PgxTx().Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	res, err := s.orders.AddPostPurchase(ctx, tx, orderID, orders.PostPurchaseAdd{OfferID: o.ID, OfferName: o.Name, VariantID: pick.ID,
		Quantity: o.Item.Quantity, UnitDiscount: o.Discount.unitDiscount(pick.Price)})
	if err != nil {
		s.log.WarnContext(ctx, "post-purchase offer accept", "order_id", orderID, "error", err)
		if rbErr := sp.Rollback(ctx); rbErr != nil {
			return "", rbErr
		}
		return "unavailable", s.resolve(ctx, tx, v.ID, "unavailable")
	}
	var ref *string
	if kind == "card" && res.Added > 0 {
		charge, err := s.payments.ChargeAgain(ctx, tx, orderID, res.Added, currency, "ppo_"+v.ID.String())
		if err != nil {
			if rbErr := sp.Rollback(ctx); rbErr != nil {
				return "", rbErr
			}
			return "payment_failed", s.resolve(ctx, tx, v.ID, "payment_failed")
		}
		if err := s.orders.RecordPostPurchasePayment(ctx, tx, orderID, v.ID, orders.ChangePayment{Provider: charge.Provider, Method: charge.Method,
			Reference: charge.Reference, Amount: res.Added, Test: charge.Test}); err != nil {
			return "", err
		}
		ref = &charge.Reference
	}
	if err := sp.Commit(ctx); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `UPDATE post_purchase_offer_views SET result = 'accepted', resolved_at = now(), variant_id = $2, line_id = $3,
		amount_added = $4, charge_ref = $5 WHERE id = $1`, v.ID, pick.ID, res.Line, res.Added, ref)
	return "accepted", err
}

// Added is what accepted offers put in the order (the thank-you page).
func (s *Service) Added(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) (*checkout.OfferAdded, error) {
	rows, err := tx.Query(ctx, `SELECT l.title, l.variant_title, l.quantity, v.amount_added, v.charge_ref IS NOT NULL
		FROM post_purchase_offer_views v JOIN order_lines l ON l.store_id = v.store_id AND l.id = v.line_id
		WHERE v.order_id = $1 AND v.result = 'accepted' ORDER BY v.resolved_at`, orderID)
	if err != nil {
		return nil, err
	}
	out := &checkout.OfferAdded{}
	for rows.Next() {
		var l checkout.OfferAddedLine
		var paid bool
		if err := rows.Scan(&l.Title, &l.Variant, &l.Quantity, &l.Amount, &paid); err != nil {
			rows.Close()
			return nil, err
		}
		if l.Variant == "Default Title" {
			l.Variant = ""
		}
		out.Lines = append(out.Lines, l)
		out.Paid = out.Paid || paid
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out.Lines) == 0 {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `SELECT total FROM orders WHERE id = $1`, orderID).Scan(&out.Total); err != nil {
		return nil, err
	}
	return out, nil
}

// ---------- the sweep ----------

// Expire closes offers nobody answered and sends every confirmation that
// waited past its time (the buyer closed the page).
func (s *Service) Expire(ctx context.Context, storeID uuid.UUID) error {
	if sc, ok := tenancy.FromContext(ctx); !ok || sc.ID != storeID {
		sc, err := s.stores.ByID(ctx, storeID)
		if err != nil {
			return err
		}
		ctx = tenancy.NewContext(ctx, sc)
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE post_purchase_offer_views SET result = 'expired', resolved_at = now() WHERE result IS NULL AND expires_at <= now()`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT o.id FROM orders o WHERE o.receipt_held_until <= now()
			AND NOT EXISTS (SELECT 1 FROM post_purchase_offer_views v WHERE v.order_id = o.id AND v.result IS NULL) LIMIT 500`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range list {
			if err := s.finish(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

type SweepArgs struct{}

func (SweepArgs) Kind() string { return "upsell.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Upsell *Service
	Pool   *pgxpool.Pool // sooquna_platform: sees every store
}

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT DISTINCT store_id FROM orders WHERE receipt_held_until <= now()
		UNION SELECT DISTINCT store_id FROM post_purchase_offer_views WHERE result IS NULL AND expires_at <= now()`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		if err := w.Upsell.Expire(ctx, id); err != nil {
			w.Upsell.log.WarnContext(ctx, "post-purchase sweep", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

// SweepJob runs every minute: no confirmation waits much past its time.
func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

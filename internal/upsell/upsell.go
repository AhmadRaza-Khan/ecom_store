// Package upsell is post-purchase offers (specs-v2/61): after the order is
// placed and before the thank-you page, one offer ("Add X for 20% off"),
// and a second one when the buyer says no. Accepting adds the item to the
// same order without asking for payment again: cash on delivery and manual
// orders simply cost more, card orders are charged the difference when the
// gateway can charge the same card again (payments.PostPurchaseCharger).
//
// The offer page is checkout's (branded, RTL); this package decides which
// offer shows (checkout.PostPurchase) and what accepting does.
package upsell

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound = errs.NotFound("offer_not_found", "Offer not found.")
	ErrConflict = errs.Conflict("version_conflict", "This offer was changed by someone else. Reload and try again.")
)

type Service struct {
	tdb       *db.TenantDB
	orders    *orders.Service
	payments  *payments.Service
	customers *customers.Service
	catalog   *catalog.Service
	features  *features.Service
	stores    *tenancy.Resolver
	log       *slog.Logger
	now       func() time.Time
}

func NewService(tdb *db.TenantDB, ord *orders.Service, pay *payments.Service, cust *customers.Service, cat *catalog.Service,
	feat *features.Service, stores *tenancy.Resolver, log *slog.Logger) *Service {
	return &Service{tdb: tdb, orders: ord, payments: pay, customers: cust, catalog: cat, features: feat, stores: stores, log: log, now: time.Now}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- the offer ----------

// Ref names a product, collection or segment (the admin's pickers).
type Ref struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
}

// Discount is the offer's price: a percentage or an amount off each item.
type Discount struct {
	Type  string `json:"type"`  // percentage | fixed_amount | none
	Value string `json:"value"` // "20" (percent) or "10.00" (store currency)
}

// Conditions say which orders see the offer (all of them when empty).
type Conditions struct {
	Products    []Ref    `json:"products"`    // the order has one of these
	Collections []Ref    `json:"collections"` // or a product from one of these
	Segments    []Ref    `json:"segments"`    // the customer is in one of these
	Countries   []string `json:"countries"`   // shipping to one of these
	MinSubtotal string   `json:"min_subtotal"`
	MaxSubtotal string   `json:"max_subtotal"`
}

type Stats struct {
	Views    int64   `json:"views"`
	Accepted int64   `json:"accepted"`
	Rate     float64 `json:"rate"`    // accepted / answered or expired views, 0–1
	Revenue  string  `json:"revenue"` // what accepting added to orders
}

type Offer struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"` // active | paused
	Product    *Ref       `json:"product"`
	Image      string     `json:"image,omitempty"`
	Variants   []Ref      `json:"variants"` // the options offered (empty: any)
	Quantity   int64      `json:"quantity"`
	Discount   Discount   `json:"discount"`
	Conditions Conditions `json:"conditions"`
	Message    string     `json:"message"`
	Priority   int        `json:"priority"`
	ABGroup    string     `json:"ab_group"`
	Downsell   *Ref       `json:"downsell"`
	StartsAt   *time.Time `json:"starts_at"`
	EndsAt     *time.Time `json:"ends_at"`
	Stats      Stats      `json:"stats"`
	Version    int        `json:"version"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// stored shapes (jsonb)
type item struct {
	ProductID  uuid.UUID   `json:"product_id"`
	VariantIDs []uuid.UUID `json:"variant_ids"`
	Quantity   int64       `json:"quantity"`
}

type discount struct {
	Type    string `json:"type"`
	Percent int64  `json:"percent,omitempty"`
	Amount  int64  `json:"amount,omitempty"` // minor units off each item
}

type conditions struct {
	ProductIDs    []uuid.UUID `json:"product_ids,omitempty"`
	CollectionIDs []uuid.UUID `json:"collection_ids,omitempty"`
	SegmentIDs    []uuid.UUID `json:"segment_ids,omitempty"`
	Countries     []string    `json:"countries,omitempty"`
	MinSubtotal   int64       `json:"min_subtotal,omitempty"`
	MaxSubtotal   int64       `json:"max_subtotal,omitempty"`
}

// row is an offer as stored.
type row struct {
	ID         uuid.UUID
	Name       string
	Status     string
	Item       item
	Discount   discount
	Conditions conditions
	Message    string
	Priority   int
	ABGroup    string
	Downsell   *uuid.UUID
	StartsAt   *time.Time
	EndsAt     *time.Time
	Version    int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const rowCols = `id, name, status, items, discount, conditions, message, priority, ab_group, downsell_offer_id, starts_at, ends_at, version, created_at, updated_at`

func scanRow(r pgx.Row) (row, error) {
	var o row
	var items, disc, cond []byte
	if err := r.Scan(&o.ID, &o.Name, &o.Status, &items, &disc, &cond, &o.Message, &o.Priority, &o.ABGroup, &o.Downsell, &o.StartsAt, &o.EndsAt,
		&o.Version, &o.CreatedAt, &o.UpdatedAt); err != nil {
		return o, err
	}
	var list []item
	_ = json.Unmarshal(items, &list)
	if len(list) > 0 {
		o.Item = list[0]
	}
	_ = json.Unmarshal(disc, &o.Discount)
	_ = json.Unmarshal(cond, &o.Conditions)
	if o.Item.Quantity <= 0 {
		o.Item.Quantity = 1
	}
	return o, nil
}

func loadRow(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (row, error) {
	q := `SELECT ` + rowCols + ` FROM post_purchase_offers WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	o, err := scanRow(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrNotFound
	}
	return o, err
}

// live: active and within its dates.
func (o row) live(now time.Time) bool {
	return o.Status == "active" && (o.StartsAt == nil || !now.Before(*o.StartsAt)) && (o.EndsAt == nil || now.Before(*o.EndsAt))
}

// unitDiscount is what comes off each item at this price.
func (d discount) unitDiscount(price int64) int64 {
	switch d.Type {
	case "percentage":
		return min(price, price*d.Percent/100)
	case "fixed_amount":
		return min(price, d.Amount)
	}
	return 0
}

func minor(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

// view turns a stored offer into the API's (names for the ids).
func (s *Service) view(ctx context.Context, tx db.TenantTx, o row, stats map[uuid.UUID]Stats) (Offer, error) {
	cur := current(ctx).Currency
	out := Offer{ID: o.ID, Name: o.Name, Status: o.Status, Quantity: o.Item.Quantity, Message: o.Message, Priority: o.Priority, ABGroup: o.ABGroup,
		StartsAt: o.StartsAt, EndsAt: o.EndsAt, Version: o.Version, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt, Variants: []Ref{},
		Stats: Stats{Revenue: minor(0, cur)}}
	if st, ok := stats[o.ID]; ok {
		out.Stats = st
	}
	out.Discount = Discount{Type: o.Discount.Type}
	switch o.Discount.Type {
	case "percentage":
		out.Discount.Value = strconv.FormatInt(o.Discount.Percent, 10)
	case "fixed_amount":
		out.Discount.Value = minor(o.Discount.Amount, cur)
	default:
		out.Discount.Type = "none"
	}
	if o.Item.ProductID != uuid.Nil {
		var p Ref
		var first *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT p.id, p.title, (SELECT v.id FROM variants v WHERE v.product_id = p.id ORDER BY v.position LIMIT 1)
			FROM products p WHERE p.id = $1 AND p.deleted_at IS NULL`, o.Item.ProductID).Scan(&p.ID, &p.Title, &first)
		if err == nil {
			out.Product = &p
			if first != nil {
				if vs, err := s.catalog.CartVariants(ctx, tx, []uuid.UUID{*first}); err == nil {
					out.Image = vs[*first].Image
				}
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
	}
	if len(o.Item.VariantIDs) > 0 {
		refs, err := refs(ctx, tx, `SELECT id, CASE WHEN title = 'Default Title' THEN '' ELSE title END FROM variants WHERE id = ANY($1) ORDER BY position`, o.Item.VariantIDs)
		if err != nil {
			return out, err
		}
		out.Variants = refs
	}
	c := o.Conditions
	var err error
	if out.Conditions.Products, err = refs(ctx, tx, `SELECT id, title FROM products WHERE id = ANY($1) ORDER BY title`, c.ProductIDs); err != nil {
		return out, err
	}
	if out.Conditions.Collections, err = refs(ctx, tx, `SELECT id, title FROM collections WHERE id = ANY($1) ORDER BY title`, c.CollectionIDs); err != nil {
		return out, err
	}
	if out.Conditions.Segments, err = refs(ctx, tx, `SELECT id, name FROM segments WHERE id = ANY($1) ORDER BY name`, c.SegmentIDs); err != nil {
		return out, err
	}
	out.Conditions.Countries = c.Countries
	if out.Conditions.Countries == nil {
		out.Conditions.Countries = []string{}
	}
	if c.MinSubtotal > 0 {
		out.Conditions.MinSubtotal = minor(c.MinSubtotal, cur)
	}
	if c.MaxSubtotal > 0 {
		out.Conditions.MaxSubtotal = minor(c.MaxSubtotal, cur)
	}
	if o.Downsell != nil {
		var d Ref
		if err := tx.QueryRow(ctx, `SELECT id, name FROM post_purchase_offers WHERE id = $1`, *o.Downsell).Scan(&d.ID, &d.Title); err == nil {
			out.Downsell = &d
		}
	}
	return out, nil
}

func refs(ctx context.Context, tx db.TenantTx, q string, list []uuid.UUID) ([]Ref, error) {
	out := []Ref{}
	if len(list) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, q, list)
	if err != nil {
		return nil, err
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Ref, error) {
		var x Ref
		return x, r.Scan(&x.ID, &x.Title)
	})
	if err != nil {
		return nil, err
	}
	return append(out, got...), nil
}

// stats are each offer's results (all time).
func stats(ctx context.Context, tx db.TenantTx, only *uuid.UUID) (map[uuid.UUID]Stats, error) {
	cur := current(ctx).Currency
	rows, err := tx.Query(ctx, `SELECT offer_id, count(*), count(*) FILTER (WHERE result = 'accepted'), count(*) FILTER (WHERE result IS NOT NULL),
		coalesce(sum(amount_added) FILTER (WHERE result = 'accepted'), 0)
		FROM post_purchase_offer_views WHERE ($1::uuid IS NULL OR offer_id = $1) GROUP BY offer_id`, only)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]Stats{}
	for rows.Next() {
		var id uuid.UUID
		var views, accepted, answered, revenue int64
		if err := rows.Scan(&id, &views, &accepted, &answered, &revenue); err != nil {
			return nil, err
		}
		st := Stats{Views: views, Accepted: accepted, Revenue: minor(revenue, cur)}
		if answered > 0 {
			st.Rate = float64(accepted) / float64(answered)
		}
		out[id] = st
	}
	return out, rows.Err()
}

// ---------- admin ----------

func (s *Service) Offers(ctx context.Context) ([]Offer, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return nil, err
	}
	out := []Offer{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+rowCols+` FROM post_purchase_offers ORDER BY status, priority DESC, created_at DESC`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) { return scanRow(r) })
		if err != nil {
			return err
		}
		st, err := stats(ctx, tx, nil)
		if err != nil {
			return err
		}
		for _, o := range list {
			v, err := s.view(ctx, tx, o, st)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

func (s *Service) GetOffer(ctx context.Context, id uuid.UUID) (Offer, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return Offer{}, err
	}
	var out Offer
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := loadRow(ctx, tx, id, false)
		if err != nil {
			return err
		}
		st, err := stats(ctx, tx, &id)
		if err != nil {
			return err
		}
		out, err = s.view(ctx, tx, o, st)
		return err
	})
	return out, err
}

type ConditionsInput struct {
	ProductIDs    []uuid.UUID `json:"product_ids"`
	CollectionIDs []uuid.UUID `json:"collection_ids"`
	SegmentIDs    []uuid.UUID `json:"segment_ids"`
	Countries     []string    `json:"countries"`
	MinSubtotal   string      `json:"min_subtotal"`
	MaxSubtotal   string      `json:"max_subtotal"`
}

type OfferInput struct {
	Name            string          `json:"name"`
	Status          string          `json:"status"`
	ProductID       uuid.UUID       `json:"product_id"`
	VariantIDs      []uuid.UUID     `json:"variant_ids"`
	Quantity        int64           `json:"quantity"`
	Discount        Discount        `json:"discount"`
	Conditions      ConditionsInput `json:"conditions"`
	Message         string          `json:"message"`
	Priority        int             `json:"priority"`
	ABGroup         string          `json:"ab_group"`
	DownsellOfferID *uuid.UUID      `json:"downsell_offer_id"`
	StartsAt        *time.Time      `json:"starts_at"`
	EndsAt          *time.Time      `json:"ends_at"`
	Version         int             `json:"version"`
}

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

// validate checks the input against the store and makes the stored row.
func (s *Service) validate(ctx context.Context, tx db.TenantTx, id uuid.UUID, in OfferInput) (row, error) {
	cur := current(ctx).Currency
	var fe []errs.FieldError
	add := func(field, code, msg string) {
		fe = append(fe, errs.FieldError{Field: field, Code: code, Message: msg})
	}
	o := row{ID: id, Name: strings.TrimSpace(in.Name), Status: in.Status, Message: strings.TrimSpace(in.Message), Priority: in.Priority,
		ABGroup: strings.TrimSpace(in.ABGroup), Downsell: in.DownsellOfferID, StartsAt: in.StartsAt, EndsAt: in.EndsAt}
	if o.Name == "" || utf8.RuneCountInString(o.Name) > 255 {
		add("name", "invalid", "Give the offer a name (up to 255 characters).")
	}
	if o.Status == "" {
		o.Status = "active"
	}
	if o.Status != "active" && o.Status != "paused" {
		add("status", "invalid", "Choose active or paused.")
	}
	if utf8.RuneCountInString(o.Message) > 500 {
		add("message", "too_long", "Keep the message under 500 characters.")
	}
	if o.Priority < -1000 || o.Priority > 1000 {
		add("priority", "invalid", "Use a priority between -1000 and 1000.")
	}
	if utf8.RuneCountInString(o.ABGroup) > 50 {
		add("ab_group", "too_long", "Keep the test group name under 50 characters.")
	}
	q := in.Quantity
	if q == 0 {
		q = 1
	}
	if q < 1 || q > 10 {
		add("quantity", "invalid", "Offer between 1 and 10 of the item.")
	}
	o.Item = item{ProductID: in.ProductID, VariantIDs: in.VariantIDs, Quantity: q}
	if o.Item.VariantIDs == nil {
		o.Item.VariantIDs = []uuid.UUID{}
	}
	if in.ProductID == uuid.Nil {
		add("product_id", "required", "Choose the product to offer.")
	} else {
		var giftCard bool
		err := tx.QueryRow(ctx, `SELECT gift_card FROM products WHERE id = $1 AND deleted_at IS NULL`, in.ProductID).Scan(&giftCard)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			add("product_id", "unknown", "That product doesn't exist.")
		case err != nil:
			return o, err
		case giftCard:
			add("product_id", "invalid", "Gift cards can't be offered after checkout.")
		}
		if len(in.VariantIDs) > 0 {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM variants WHERE product_id = $1 AND id = ANY($2)`, in.ProductID, in.VariantIDs).Scan(&n); err != nil {
				return o, err
			}
			if n != len(in.VariantIDs) {
				add("variant_ids", "invalid", "Choose options of the offered product.")
			}
		}
	}
	switch in.Discount.Type {
	case "percentage":
		p, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(in.Discount.Value, "%")), 10, 64)
		if err != nil || p < 1 || p > 90 {
			add("discount.value", "invalid", "Enter a percentage between 1 and 90.")
		}
		o.Discount = discount{Type: "percentage", Percent: p}
	case "fixed_amount":
		m, err := money.Parse(strings.TrimSpace(in.Discount.Value), cur)
		if err != nil || m.Amount <= 0 {
			add("discount.value", "invalid", "Enter the amount off each item.")
		}
		o.Discount = discount{Type: "fixed_amount", Amount: m.Amount}
	case "", "none":
		o.Discount = discount{Type: "none"}
	default:
		add("discount.type", "invalid", "Choose a percentage, an amount or no discount.")
	}
	c := in.Conditions
	o.Conditions = conditions{ProductIDs: c.ProductIDs, CollectionIDs: c.CollectionIDs, SegmentIDs: c.SegmentIDs}
	for i, cc := range c.Countries {
		cc = strings.ToUpper(strings.TrimSpace(cc))
		if !countryRe.MatchString(cc) {
			add("conditions.countries["+strconv.Itoa(i)+"]", "invalid", "Use two-letter country codes.")
			continue
		}
		if !slices.Contains(o.Conditions.Countries, cc) {
			o.Conditions.Countries = append(o.Conditions.Countries, cc)
		}
	}
	for field, v := range map[string]string{"conditions.min_subtotal": c.MinSubtotal, "conditions.max_subtotal": c.MaxSubtotal} {
		if strings.TrimSpace(v) == "" {
			continue
		}
		m, err := money.Parse(strings.TrimSpace(v), cur)
		if err != nil || m.Amount < 0 {
			add(field, "invalid", "Enter an amount.")
			continue
		}
		if field == "conditions.min_subtotal" {
			o.Conditions.MinSubtotal = m.Amount
		} else {
			o.Conditions.MaxSubtotal = m.Amount
		}
	}
	if o.Conditions.MaxSubtotal > 0 && o.Conditions.MinSubtotal > o.Conditions.MaxSubtotal {
		add("conditions.max_subtotal", "invalid", "The maximum must be at least the minimum.")
	}
	if o.StartsAt != nil && o.EndsAt != nil && !o.EndsAt.After(*o.StartsAt) {
		add("ends_at", "invalid", "The offer must end after it starts.")
	}
	if o.Downsell != nil {
		if *o.Downsell == id {
			add("downsell_offer_id", "invalid", "Choose another offer to show when this one is declined.")
		} else {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM post_purchase_offers WHERE id = $1)`, *o.Downsell).Scan(&exists); err != nil {
				return o, err
			}
			if !exists {
				add("downsell_offer_id", "unknown", "That offer doesn't exist.")
			}
		}
	}
	if len(fe) > 0 {
		return o, errs.Invalid("invalid_offer", "Check the offer's details.", fe...)
	}
	return o, nil
}

func (o row) jsonb() (items, disc, cond []byte) {
	items, _ = json.Marshal([]item{o.Item})
	disc, _ = json.Marshal(o.Discount)
	cond, _ = json.Marshal(o.Conditions)
	return
}

func (s *Service) CreateOffer(ctx context.Context, in OfferInput) (Offer, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Offer{}, err
	}
	var out Offer
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := s.validate(ctx, tx, ids.New(), in)
		if err != nil {
			return err
		}
		items, disc, cond := o.jsonb()
		if _, err := tx.Exec(ctx, `INSERT INTO post_purchase_offers (store_id, id, name, status, items, discount, conditions, message, priority, ab_group,
			downsell_offer_id, starts_at, ends_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
			tx.StoreID(), o.ID, o.Name, o.Status, items, disc, cond, o.Message, o.Priority, o.ABGroup, o.Downsell, o.StartsAt, o.EndsAt); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "post_purchase_offer.created", ResourceType: "post_purchase_offer", ResourceID: o.ID.String(),
			Metadata: map[string]any{"name": o.Name}}); err != nil {
			return err
		}
		saved, err := loadRow(ctx, tx, o.ID, false)
		if err != nil {
			return err
		}
		out, err = s.view(ctx, tx, saved, nil)
		return err
	})
	return out, err
}

func (s *Service) UpdateOffer(ctx context.Context, id uuid.UUID, in OfferInput) (Offer, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Offer{}, err
	}
	var out Offer
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadRow(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if in.Version != cur.Version {
			return ErrConflict
		}
		o, err := s.validate(ctx, tx, id, in)
		if err != nil {
			return err
		}
		items, disc, cond := o.jsonb()
		if _, err := tx.Exec(ctx, `UPDATE post_purchase_offers SET name = $2, status = $3, items = $4, discount = $5, conditions = $6, message = $7,
			priority = $8, ab_group = $9, downsell_offer_id = $10, starts_at = $11, ends_at = $12, version = version + 1, updated_at = now() WHERE id = $1`,
			id, o.Name, o.Status, items, disc, cond, o.Message, o.Priority, o.ABGroup, o.Downsell, o.StartsAt, o.EndsAt); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "post_purchase_offer.updated", ResourceType: "post_purchase_offer", ResourceID: id.String(),
			Metadata: map[string]any{"name": o.Name, "status": o.Status}}); err != nil {
			return err
		}
		saved, err := loadRow(ctx, tx, id, false)
		if err != nil {
			return err
		}
		st, err := stats(ctx, tx, &id)
		if err != nil {
			return err
		}
		out, err = s.view(ctx, tx, saved, st)
		return err
	})
	return out, err
}

// DeleteOffer removes an offer; its results stay in the report.
func (s *Service) DeleteOffer(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := loadRow(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE post_purchase_offers SET downsell_offer_id = NULL WHERE downsell_offer_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM post_purchase_offers WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "post_purchase_offer.deleted", ResourceType: "post_purchase_offer", ResourceID: id.String(),
			Metadata: map[string]any{"name": o.Name}})
	})
}

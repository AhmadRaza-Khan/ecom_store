package themestore

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
)

// The theme store in a store's admin (Online store › Themes › Theme store).

func storeOf(ctx context.Context) (tenancy.StoreContext, error) {
	sc, ok := tenancy.FromContext(ctx)
	if !ok {
		return sc, errs.Forbidden("no_store", "No store.")
	}
	return sc, nil
}

// marks fills the store's licensed and installed flags.
func (s *Service) marks(ctx context.Context, ls []Listing) error {
	sc, err := storeOf(ctx)
	if err != nil {
		return err
	}
	licensed, installed := map[string]bool{}, map[string]bool{}
	err = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT theme_key, true FROM theme_licenses WHERE refunded_at IS NULL
			UNION ALL SELECT DISTINCT library_key, false FROM themes WHERE library_key IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var lic bool
			if err := rows.Scan(&k, &lic); err != nil {
				return err
			}
			if lic {
				licensed[k] = true
			} else {
				installed[k] = true
			}
		}
		return rows.Err()
	})
	for i := range ls {
		ls[i].Licensed = licensed[ls[i].Handle] || ls[i].PriceMinor == 0
		ls[i].Installed = installed[ls[i].Handle]
		ls[i].RevenueSharePercent = 0 // between Sooquna and the partner
	}
	return err
}

// StoreListings: the theme store, for a store.
func (s *Service) StoreListings(ctx context.Context, f Filter) ([]Listing, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	ls, err := s.Listed(ctx, f)
	if err != nil {
		return nil, err
	}
	return ls, s.marks(ctx, ls)
}

// StoreListing: a theme's page, for a store. A theme the store has (bought
// or installed) stays visible after it's delisted.
func (s *Service) StoreListing(ctx context.Context, handle string) (Detail, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return Detail{}, err
	}
	l, err := s.getListing(ctx, `l.theme_key = $1 AND lt.key IS NOT NULL`, handle)
	if err != nil {
		return Detail{}, err
	}
	ls := []Listing{l}
	if err := s.marks(ctx, ls); err != nil {
		return Detail{}, err
	}
	if l = ls[0]; l.Status != "listed" && !l.Installed && (!l.Licensed || l.PriceMinor == 0) {
		return Detail{}, ErrListingNotFound
	}
	d, err := s.detail(ctx, l, false)
	if err != nil {
		return d, err
	}
	sc, _ := storeOf(ctx)
	var r Review
	err = s.pool.QueryRow(ctx, `SELECT id, author, rating, body, partner_reply, hidden, created_at, updated_at FROM theme_store_reviews
		WHERE listing_id = $1 AND store_id = $2`, l.ID, sc.ID).Scan(&r.ID, &r.Author, &r.Rating, &r.Body, &r.PartnerReply, &r.Hidden, &r.CreatedAt, &r.UpdatedAt)
	if err == nil {
		d.MyReview = &r
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return d, err
	}
	return d, nil
}

// Install adds an unpublished copy of a free or licensed theme.
func (s *Service) Install(ctx context.Context, handle string) (theme.Theme, error) {
	return s.themes.AddFromLibrary(ctx, handle) // the license check runs in there
}

var ErrLicensed = errs.Conflict("theme_licensed", "This store already owns this theme.")

// Purchase opens the payment page for a paid theme. The license comes with
// the payment (purchased), and the theme is added to the store.
func (s *Service) Purchase(ctx context.Context, userID uuid.UUID, handle string) (billing.Checkout, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return billing.Checkout{}, err
	}
	if err := authz.Require(ctx, authz.BillingManage); err != nil {
		return billing.Checkout{}, err
	}
	sc, err := storeOf(ctx)
	if err != nil {
		return billing.Checkout{}, err
	}
	l, err := s.getListing(ctx, `l.theme_key = $1 AND l.status = 'listed' AND lt.key IS NOT NULL`, handle)
	if err != nil {
		return billing.Checkout{}, err
	}
	if l.PriceMinor == 0 {
		return billing.Checkout{}, billing.ErrFreePurchase
	}
	var licensed bool
	if err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM theme_licenses WHERE theme_key = $1 AND refunded_at IS NULL)`, handle).Scan(&licensed)
	}); err != nil {
		return billing.Checkout{}, err
	}
	if licensed {
		return billing.Checkout{}, ErrLicensed
	}
	co, err := s.billing.StartPurchase(ctx, sc.ID, userID, billing.Purchase{Purpose: "theme", Ref: l.ID, Description: "Theme: " + l.Name + " by " + l.Partner,
		AmountMinor: l.PriceMinor, Currency: l.Currency,
		ReturnURL: strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + sc.Handle + "/storefront/themes/store/" + l.Handle})
	if err != nil {
		return co, err
	}
	return co, s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: "theme_store.purchase_started", ResourceType: "billing_checkout", ResourceID: co.ID.String(),
			Metadata: map[string]any{"theme": l.Handle, "amount_minor": co.FirstMinor}})
	})
}

// Checkout: a purchase's payment, for the page the merchant comes back to.
func (s *Service) Checkout(ctx context.Context, id uuid.UUID) (billing.Checkout, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return billing.Checkout{}, err
	}
	sc, err := storeOf(ctx)
	if err != nil {
		return billing.Checkout{}, err
	}
	return s.billing.GetCheckout(ctx, sc.ID, id)
}

// purchased is billing's hook for a paid theme (in the platform
// transaction that issues the invoice): the store's license, the partner's
// share once the refund window has passed, and the theme added to the store.
func (s *Service) purchased(ctx context.Context, tx pgx.Tx, p billing.PaidPurchase) error {
	var key string
	var partner *uuid.UUID
	var share float64
	err := tx.QueryRow(ctx, `SELECT theme_key, partner_org_id, revenue_share_percent::float8 FROM theme_store_listings WHERE id = $1`, p.Ref).
		Scan(&key, &partner, &share)
	if err != nil {
		return err
	}
	now := time.Now()
	tag, err := tx.Exec(ctx, `INSERT INTO theme_licenses (store_id, id, listing_id, theme_key, price_minor, currency, invoice_id, purchased_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`, p.StoreID, ids.New(), p.Ref, key, p.SubtotalMinor, p.Currency, p.InvoiceID, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 { // paid twice (two tabs): ops refunds the second from the invoice
		s.log.WarnContext(ctx, "themestore: theme bought again by a store that owns it", slog.String("store_id", p.StoreID.String()),
			slog.String("theme", key), slog.String("invoice_id", p.InvoiceID.String()))
		return nil
	}
	if partner != nil && share > 0 {
		amount := int64(math.Floor(float64(p.SubtotalMinor) * share / 100))
		if _, err := tx.Exec(ctx, `INSERT INTO partner_earnings (id, partner_org_id, store_id, platform_invoice_id, amount_minor, currency, status,
			source, source_ref, payable_after, created_at) VALUES ($1, $2, $3, $4, $5, $6, 'accrued', 'theme', $7, $8, $9)
			ON CONFLICT DO NOTHING`, ids.New(), *partner, p.StoreID, p.InvoiceID, amount, p.Currency, p.Ref, now.Add(RefundWindow+24*time.Hour), now); err != nil {
			return err
		}
	}
	if s.jobs == nil {
		return nil
	}
	_, err = s.jobs.InsertTx(ctx, tx, InstallArgs{StoreID: p.StoreID, Key: key}, nil)
	return err
}

// ---------- licenses ----------

type License struct {
	ID          uuid.UUID  `json:"id"`
	ListingID   uuid.UUID  `json:"listing_id"`
	Handle      string     `json:"handle"`
	Name        string     `json:"name"`
	PriceMinor  int64      `json:"price_minor"`
	Currency    string     `json:"currency"`
	InvoiceID   *uuid.UUID `json:"invoice_id,omitempty"`
	PurchasedAt time.Time  `json:"purchased_at"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	RefundedAt  *time.Time `json:"refunded_at,omitempty"`
	// RefundableUntil: while the theme was never published.
	RefundableUntil *time.Time `json:"refundable_until,omitempty"`
}

const licenseCols = `x.id, x.listing_id, x.theme_key, l.name, x.price_minor, x.currency, x.invoice_id, x.purchased_at, x.published_at, x.refunded_at
	FROM theme_licenses x JOIN theme_store_listings l ON l.id = x.listing_id`

func scanLicense(r pgx.Row) (License, error) {
	var x License
	err := r.Scan(&x.ID, &x.ListingID, &x.Handle, &x.Name, &x.PriceMinor, &x.Currency, &x.InvoiceID, &x.PurchasedAt, &x.PublishedAt, &x.RefundedAt)
	if until := x.PurchasedAt.Add(RefundWindow); x.PublishedAt == nil && x.RefundedAt == nil && x.InvoiceID != nil && x.PriceMinor > 0 && time.Now().Before(until) {
		x.RefundableUntil = &until
	}
	return x, err
}

// Licenses: the themes the store bought.
func (s *Service) Licenses(ctx context.Context) ([]License, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	sc, err := storeOf(ctx)
	if err != nil {
		return nil, err
	}
	out := []License{}
	err = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+licenseCols+` ORDER BY x.purchased_at DESC`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (License, error) { return scanLicense(r) })
		return err
	})
	return out, err
}

var ErrNotRefundable = errs.Conflict("not_refundable",
	"Only a theme that was never published can be refunded, within 14 days of buying it.")

// Refund returns a theme the store never published, within the refund
// window: the license ends, the store's copies are removed, and Sooquna
// pays the money back.
func (s *Service) Refund(ctx context.Context, id uuid.UUID, reason string) (License, error) {
	if err := authz.Require(ctx, authz.BillingManage); err != nil {
		return License{}, err
	}
	sc, err := storeOf(ctx)
	if err != nil {
		return License{}, err
	}
	reason = strings.TrimSpace(reason)
	if len(reason) > 500 {
		reason = reason[:500]
	}
	var x License
	err = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		if x, err = scanLicense(tx.QueryRow(ctx, `SELECT `+licenseCols+` WHERE x.id = $1 FOR UPDATE OF x`, id)); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("license_not_found", "No such theme purchase.")
			}
			return err
		}
		var live bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE library_key = $1 AND role = 'main')`, x.Handle).Scan(&live); err != nil {
			return err
		}
		if x.RefundableUntil == nil || live {
			return ErrNotRefundable
		}
		if _, err := tx.Exec(ctx, `UPDATE theme_licenses SET refunded_at = now(), refund_reason = $2 WHERE id = $1`, id, reason); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM themes WHERE library_key = $1 AND role <> 'main'`, x.Handle)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM theme_blobs b WHERE NOT EXISTS (SELECT 1 FROM theme_files f WHERE f.store_id = b.store_id AND f.sha = b.sha AND NOT f.library)
			AND NOT EXISTS (SELECT 1 FROM theme_file_versions v WHERE v.store_id = b.store_id AND v.sha = b.sha AND NOT v.library)`); err != nil {
			return err
		}
		now := time.Now()
		x.RefundedAt, x.RefundableUntil = &now, nil
		return audit.Write(ctx, tx, audit.Entry{Action: "theme_store.refunded", ResourceType: "theme_license", ResourceID: id.String(),
			Metadata: map[string]any{"theme": x.Handle, "reason": reason, "copies_removed": tag.RowsAffected()}})
	})
	if err != nil {
		return x, err
	}
	// The license is ended; the money is owed (billing is idempotent, so a
	// failure here is retried by ops from the invoice).
	if err := s.billing.RefundPurchase(ctx, *x.InvoiceID, "Theme refund: "+reason, "store:"+sc.ID.String()); err != nil {
		s.log.ErrorContext(ctx, "themestore: refund not recorded in billing", slog.String("invoice_id", x.InvoiceID.String()), slog.Any("error", err))
		return x, err
	}
	return x, nil
}

// ---------- reviews ----------

type ReviewInput struct {
	Rating int    `json:"rating"`
	Body   string `json:"body"`
}

// SaveReview: the store's review of a theme it installed.
func (s *Service) SaveReview(ctx context.Context, handle string, in ReviewInput) (Review, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Review{}, err
	}
	sc, err := storeOf(ctx)
	if err != nil {
		return Review{}, err
	}
	in.Body = strings.TrimSpace(in.Body)
	if in.Rating < 1 || in.Rating > 5 {
		return Review{}, fieldErr("rating", "invalid", "Choose 1 to 5 stars.")
	}
	if len([]rune(in.Body)) > 2000 {
		return Review{}, fieldErr("body", "too_long", "Reviews can be at most 2000 characters.")
	}
	var listing uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT id FROM theme_store_listings WHERE theme_key = $1`, handle).Scan(&listing); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Review{}, ErrListingNotFound
		}
		return Review{}, err
	}
	var used bool
	if err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE library_key = $1) OR EXISTS (SELECT 1 FROM theme_licenses WHERE theme_key = $1)`,
			handle).Scan(&used)
	}); err != nil {
		return Review{}, err
	}
	if !used {
		return Review{}, errs.Forbidden("review_needs_install", "Add the theme to your store before reviewing it.")
	}
	var r Review
	err = s.pool.QueryRow(ctx, `INSERT INTO theme_store_reviews (id, listing_id, store_id, author, rating, body) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (listing_id, store_id) DO UPDATE SET rating = excluded.rating, body = excluded.body, author = excluded.author
		RETURNING id, author, rating, body, partner_reply, hidden, created_at, updated_at`, ids.New(), listing, sc.ID, authorName(sc.Name), in.Rating, in.Body).
		Scan(&r.ID, &r.Author, &r.Rating, &r.Body, &r.PartnerReply, &r.Hidden, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return r, err
	}
	return r, s.storeAudit(ctx, sc.ID, "theme_store.reviewed", r.ID, map[string]any{"theme": handle, "rating": in.Rating})
}

func authorName(n string) string {
	if n = strings.TrimSpace(n); n == "" {
		return "A Sooquna store"
	}
	if r := []rune(n); len(r) > 100 {
		return string(r[:100])
	}
	return n
}

// DeleteReview removes the store's review.
func (s *Service) DeleteReview(ctx context.Context, handle string) error {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return err
	}
	sc, err := storeOf(ctx)
	if err != nil {
		return err
	}
	var id uuid.UUID
	err = s.pool.QueryRow(ctx, `DELETE FROM theme_store_reviews r USING theme_store_listings l WHERE l.id = r.listing_id AND l.theme_key = $1
		AND r.store_id = $2 RETURNING r.id`, handle, sc.ID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.storeAudit(ctx, sc.ID, "theme_store.review_deleted", id, map[string]any{"theme": handle})
}

// storeAudit writes the store's audit log for platform-table changes.
func (s *Service) storeAudit(ctx context.Context, storeID uuid.UUID, action string, id uuid.UUID, meta map[string]any) error {
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "theme_store_review", ResourceID: id.String(), Metadata: meta})
	})
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

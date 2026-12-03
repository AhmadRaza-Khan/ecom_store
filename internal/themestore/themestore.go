// Package themestore is the theme store (specs-v2/47 §3): Sooquna's own
// and partners' themes, listed with presets on demo stores, filters,
// prices, reviews and version history.
//
//   - Partners create listings and submit versions (a theme zip). Each
//     version runs the automated checks (themepkg.Review); Sooquna reviews it
//     in the ops console (Lighthouse and accessibility on the demo store,
//     Arabic quality) and approves or rejects it. An approved version is
//     loaded into the theme library (owned by the partner's organization), so
//     stores install and update it like a first-party theme.
//   - Free themes install straight away. Paid ones are bought once per store
//     through a platform invoice (billing.StartPurchase); the license lets the
//     store install, publish and update the theme, and the partner earns a
//     share of the sale once the refund window has passed. A store that never
//     published the theme can get its money back within that window.
//   - Development stores (partners building for clients) install paid
//     themes free; the client's store needs a license to publish them.
package themestore

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
)

// RefundWindow: a store that never published a bought theme gets its money
// back within this time; the partner's share is paid out after it.
const RefundWindow = 14 * 24 * time.Hour

type Config struct {
	AdminURL      string                     // https://admin.sooquna.com
	StorefrontURL func(handle string) string // a store's storefront (demo stores)
}

type Service struct {
	cfg     Config
	pool    *pgxpool.Pool // sooquna_platform
	tdb     *db.TenantDB
	themes  *theme.Service
	billing *billing.Service
	jobs    *jobs.Client
	stores  *tenancy.Resolver
	log     *slog.Logger
}

func NewService(cfg Config, pool *pgxpool.Pool, tdb *db.TenantDB, themes *theme.Service, bill *billing.Service, jc *jobs.Client,
	stores *tenancy.Resolver, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, pool: pool, tdb: tdb, themes: themes, billing: bill, jobs: jc, stores: stores, log: log}
	themes.SetLicenseCheck(s.licenseCheck)
	if bill != nil {
		bill.OnPurchase("theme", s.purchased)
	}
	return s
}

var (
	ErrListingNotFound = errs.NotFound("theme_listing_not_found", "That theme isn't in the theme store.")
	ErrNotLicensed     = errs.Forbidden("theme_not_licensed", "Buy this theme in the theme store first.")
)

// ---------- listings ----------

type Preset struct {
	Name        string     `json:"name"`
	DemoStoreID *uuid.UUID `json:"demo_store_id,omitempty"`
	DemoURL     string     `json:"demo_url,omitempty"`
}

type Listing struct {
	ID                  uuid.UUID  `json:"id"`
	PartnerOrgID        *uuid.UUID `json:"partner_org_id,omitempty"`
	Partner             string     `json:"partner"` // the organization's name, or Sooquna
	Handle              string     `json:"handle"`  // = the theme's library key
	Name                string     `json:"name"`
	Tagline             string     `json:"tagline"`
	Description         string     `json:"description"`
	PriceMinor          int64      `json:"price_minor"`
	Currency            string     `json:"currency"`
	Industries          []string   `json:"industries"`
	CatalogSize         string     `json:"catalog_size"`
	Features            []string   `json:"features"`
	Presets             []Preset   `json:"presets"`
	DocsURL             string     `json:"docs_url"`
	SupportEmail        string     `json:"support_email"`
	SupportURL          string     `json:"support_url"`
	Status              string     `json:"status"`
	StatusNote          string     `json:"status_note,omitempty"`
	LatestVersion       string     `json:"latest_version,omitempty"`
	Rating              float64    `json:"rating"`
	ReviewCount         int        `json:"review_count"`
	RevenueSharePercent float64    `json:"revenue_share_percent"`
	ListedAt            *time.Time `json:"listed_at,omitempty"`
	UpdatedAt           time.Time  `json:"updated_at"`
	RowVersion          int        `json:"version"`

	// In a store's admin:
	Licensed  bool `json:"licensed"`
	Installed bool `json:"installed"`
}

const listingCols = `l.id, l.partner_org_id, coalesce(o.name, 'Sooquna'), l.theme_key, l.name, l.tagline,
	coalesce(nullif(l.description, ''), lt.manifest->>'description', ''), l.price_minor, l.currency, l.industries, l.catalog_size,
	l.features, l.presets, l.docs_url, l.support_email, l.support_url, l.status, l.status_note, coalesce(lt.version, ''),
	coalesce((SELECT avg(rating)::float8 FROM theme_store_reviews r WHERE r.listing_id = l.id AND NOT r.hidden), 0),
	(SELECT count(*) FROM theme_store_reviews r WHERE r.listing_id = l.id AND NOT r.hidden),
	l.revenue_share_percent::float8, l.listed_at, l.updated_at, l.version
	FROM theme_store_listings l LEFT JOIN organizations o ON o.id = l.partner_org_id
	LEFT JOIN library_themes lt ON lt.key = l.theme_key AND lt.latest`

func (s *Service) scanListing(r pgx.Row) (Listing, error) {
	var l Listing
	var presets []byte
	err := r.Scan(&l.ID, &l.PartnerOrgID, &l.Partner, &l.Handle, &l.Name, &l.Tagline, &l.Description, &l.PriceMinor, &l.Currency, &l.Industries,
		&l.CatalogSize, &l.Features, &presets, &l.DocsURL, &l.SupportEmail, &l.SupportURL, &l.Status, &l.StatusNote, &l.LatestVersion,
		&l.Rating, &l.ReviewCount, &l.RevenueSharePercent, &l.ListedAt, &l.UpdatedAt, &l.RowVersion)
	_ = json.Unmarshal(presets, &l.Presets)
	if l.Presets == nil {
		l.Presets = []Preset{}
	}
	return l, err
}

// demoURLs fills presets' demo store addresses.
func (s *Service) demoURLs(ctx context.Context, ls []Listing) {
	if s.cfg.StorefrontURL == nil {
		return
	}
	for i := range ls {
		ps := ls[i].Presets
		for j := range ps {
			if ps[j].DemoStoreID == nil {
				continue
			}
			var handle string
			if err := s.pool.QueryRow(ctx, `SELECT handle::text FROM stores WHERE id = $1 AND status <> 'closed'`, *ps[j].DemoStoreID).Scan(&handle); err == nil {
				ps[j].DemoURL = s.cfg.StorefrontURL(handle)
			}
		}
	}
}

// Filter narrows the store's listings.
type Filter struct {
	Q           string
	Industry    string
	Feature     string
	CatalogSize string
	Price       string // free | paid
	Sort        string // popular | rating | newest | price
}

func (s *Service) list(ctx context.Context, where string, args []any, f Filter) ([]Listing, error) {
	add := func(cond string, v any) {
		args = append(args, v)
		where += " AND " + strings.ReplaceAll(cond, "$?", "$"+strconv.Itoa(len(args)))
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		add(`(l.name ILIKE '%' || $? || '%' OR l.tagline ILIKE '%' || $? || '%' OR coalesce(o.name, 'Sooquna') ILIKE '%' || $? || '%')`, q)
	}
	if f.Industry != "" {
		add(`$? = ANY (l.industries)`, f.Industry)
	}
	if f.Feature != "" {
		add(`$? = ANY (l.features)`, f.Feature)
	}
	if f.CatalogSize != "" {
		add(`(l.catalog_size = $? OR l.catalog_size = 'any')`, f.CatalogSize)
	}
	switch f.Price {
	case "free":
		where += " AND l.price_minor = 0"
	case "paid":
		where += " AND l.price_minor > 0"
	}
	order := map[string]string{
		"rating": "(SELECT avg(rating) FROM theme_store_reviews r WHERE r.listing_id = l.id AND NOT r.hidden) DESC NULLS LAST, l.name",
		"newest": "l.listed_at DESC NULLS LAST, l.name",
		"price":  "l.price_minor, l.name",
	}[f.Sort]
	if order == "" { // popular: Sooquna's own first, then by stores using it
		order = "l.partner_org_id IS NOT NULL, (SELECT count(*) FROM theme_licenses x WHERE x.listing_id = l.id) DESC, l.name"
	}
	// nosemgrep: sql-string-concat -- where and order are built from fixed fragments; values are $n parameters
	rows, err := s.pool.Query(ctx, `SELECT `+listingCols+` WHERE `+where+` ORDER BY `+order+` LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Listing, error) { return s.scanListing(r) })
	if out == nil {
		out = []Listing{}
	}
	s.demoURLs(ctx, out)
	return out, err
}

// Listed: the public theme store.
func (s *Service) Listed(ctx context.Context, f Filter) ([]Listing, error) {
	return s.list(ctx, `l.status = 'listed' AND lt.key IS NOT NULL`, nil, f)
}

// VersionNote: a published version, for the version history.
type VersionNote struct {
	Version     string    `json:"version"`
	Changelog   string    `json:"changelog"`
	PublishedAt time.Time `json:"published_at"`
}

type Review struct {
	ID           uuid.UUID `json:"id"`
	Author       string    `json:"author"`
	Rating       int       `json:"rating"`
	Body         string    `json:"body"`
	PartnerReply string    `json:"partner_reply,omitempty"`
	Hidden       bool      `json:"hidden,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Detail is a listing's page.
type Detail struct {
	Listing
	Versions []VersionNote `json:"versions"`
	Reviews  []Review      `json:"reviews"`
	// In a store's admin: the store's own review.
	MyReview *Review `json:"my_review,omitempty"`
}

func (s *Service) getListing(ctx context.Context, where string, arg any) (Listing, error) {
	// nosemgrep: sql-string-concat -- where is one of this package's fixed conditions; the value is $1
	l, err := s.scanListing(s.pool.QueryRow(ctx, `SELECT `+listingCols+` WHERE `+where, arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return l, ErrListingNotFound
	}
	if err == nil {
		ls := []Listing{l}
		s.demoURLs(ctx, ls)
		l = ls[0]
	}
	return l, err
}

func (s *Service) detail(ctx context.Context, l Listing, withHidden bool) (Detail, error) {
	d := Detail{Listing: l, Versions: []VersionNote{}, Reviews: []Review{}}
	rows, err := s.pool.Query(ctx, `SELECT v.version, v.changelog, coalesce(v.reviewed_at, v.submitted_at) FROM theme_store_versions v
		WHERE v.listing_id = $1 AND v.status = 'approved' ORDER BY v.reviewed_at DESC LIMIT 50`, l.ID)
	if err != nil {
		return d, err
	}
	if d.Versions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (VersionNote, error) {
		var v VersionNote
		return v, r.Scan(&v.Version, &v.Changelog, &v.PublishedAt)
	}); err != nil {
		return d, err
	}
	if len(d.Versions) == 0 && l.LatestVersion != "" { // Sooquna's own themes: the library's version
		var at time.Time
		_ = s.pool.QueryRow(ctx, `SELECT created_at FROM library_themes WHERE key = $1 AND latest`, l.Handle).Scan(&at)
		d.Versions = []VersionNote{{Version: l.LatestVersion, PublishedAt: at}}
	}
	d.Reviews, err = s.reviews(ctx, l.ID, withHidden)
	return d, err
}

func (s *Service) reviews(ctx context.Context, listing uuid.UUID, withHidden bool) ([]Review, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, author, rating, body, partner_reply, hidden, created_at, updated_at FROM theme_store_reviews
		WHERE listing_id = $1 AND (NOT hidden OR $2) ORDER BY created_at DESC LIMIT 100`, listing, withHidden)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Review, error) {
		var v Review
		return v, r.Scan(&v.ID, &v.Author, &v.Rating, &v.Body, &v.PartnerReply, &v.Hidden, &v.CreatedAt, &v.UpdatedAt)
	})
	if out == nil {
		out = []Review{}
	}
	return out, err
}

// ListedDetail: a listed theme's public page.
func (s *Service) ListedDetail(ctx context.Context, handle string) (Detail, error) {
	l, err := s.getListing(ctx, `l.theme_key = $1 AND l.status = 'listed' AND lt.key IS NOT NULL`, handle)
	if err != nil {
		return Detail{}, err
	}
	return s.detail(ctx, l, false)
}

// ---------- licenses ----------

// licenseCheck is the theme service's hook: may this store install
// (publish false) or publish the library theme key?
func (s *Service) licenseCheck(ctx context.Context, tx db.TenantTx, key string, publish bool) error {
	var price int64
	var status string
	err := tx.QueryRow(ctx, `SELECT price_minor, status FROM theme_store_listings WHERE theme_key = $1`, key).Scan(&price, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // not a theme store theme
	}
	if err != nil {
		return err
	}
	var licensed, has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM theme_licenses WHERE theme_key = $1 AND refunded_at IS NULL),
		EXISTS (SELECT 1 FROM themes WHERE library_key = $1)`, key).Scan(&licensed, &has); err != nil {
		return err
	}
	if status != "listed" && !publish && !licensed && !has {
		return errs.Conflict("theme_delisted", "This theme isn't in the theme store any more.")
	}
	if price == 0 {
		return nil
	}
	if licensed {
		if publish {
			_, err := tx.Exec(ctx, `UPDATE theme_licenses SET published_at = now() WHERE theme_key = $1 AND refunded_at IS NULL AND published_at IS NULL`, key)
			return err
		}
		return nil
	}
	sc, _ := tenancy.FromContext(ctx)
	if sc.Development {
		return nil // partners try paid themes free on development stores
	}
	return ErrNotLicensed
}

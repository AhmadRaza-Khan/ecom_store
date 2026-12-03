package themestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// The partner dashboard's Themes section: listings, versions, sales.

// Industries and Features: the theme store's filters.
var (
	Industries = []string{"fashion", "lifestyle", "beauty", "fragrance", "gifts", "food", "grocery", "electronics", "home", "kids", "sports",
		"jewelry", "health", "books", "services", "general"}
	Features = []string{"rtl_native", "cart_drawer", "quick_view", "quick_buy", "mega_menu", "sidebar_filters", "compare", "sticky_category_menu",
		"delivery_info", "cod_badges", "occasion_collections", "video", "3d_models", "lookbook", "age_verifier", "store_locator", "blog"}
)

var (
	errOrg         = errs.NotFound("organization_not_found", "Organization not found.")
	errPartnerOnly = errs.Forbidden("partner_only", "Only partner organizations sell themes.")
	errOrgRole     = errs.Forbidden("forbidden", "Your role in this organization can't manage themes.")
	buildRoles     = []string{"owner", "admin", "builder"}
)

// requireOrg checks the user's role in an approved partner organization.
func (s *Service) requireOrg(ctx context.Context, userID, orgID uuid.UUID, roles ...string) error {
	var role, typ, status string
	err := s.pool.QueryRow(ctx, `SELECT m.role::text, o.type::text, coalesce(o.partner_status::text, '') FROM organization_members m
		JOIN organizations o ON o.id = m.org_id WHERE m.org_id = $1 AND m.user_id = $2`, orgID, userID).Scan(&role, &typ, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errOrg
	}
	if err != nil {
		return err
	}
	if typ != "partner" {
		return errPartnerOnly
	}
	if len(roles) > 0 && status != "approved" {
		return errs.Forbidden("partner_not_approved", "Your partner account needs to be approved before you sell themes.")
	}
	if len(roles) > 0 && !slices.Contains(roles, role) {
		return errOrgRole
	}
	return nil
}

func (s *Service) platformAudit(ctx context.Context, action, actorID, resource string, meta map[string]any) {
	a := audit.ActorFrom(ctx)
	ip := ""
	if a.IP.IsValid() {
		ip = a.IP.String()
	}
	audit.PlatformRecorder{Pool: s.pool, Log: s.log}.Record(ctx, audit.Event{Action: action, ActorType: "user", ActorID: actorID,
		Resource: resource, Data: meta, IP: ip, UserAgent: a.UserAgent})
}

// Version is a submitted theme version.
type Version struct {
	ID          uuid.UUID              `json:"id"`
	ListingID   uuid.UUID              `json:"listing_id"`
	Listing     string                 `json:"listing,omitempty"`
	Partner     string                 `json:"partner,omitempty"`
	Version     string                 `json:"version"`
	Changelog   string                 `json:"changelog"`
	Status      string                 `json:"status"`
	Checks      []themepkg.ReviewCheck `json:"checks"`
	Review      map[string]any         `json:"review"`
	ReviewNotes string                 `json:"review_notes"`
	FileCount   int                    `json:"file_count"`
	SizeBytes   int64                  `json:"size_bytes"`
	SubmittedAt time.Time              `json:"submitted_at"`
	ReviewedAt  *time.Time             `json:"reviewed_at,omitempty"`
	DemoPresets []Preset               `json:"demo_presets,omitempty"` // ops review
}

const versionCols = `v.id, v.listing_id, l.name, coalesce(o.name, 'Sooquna'), v.version, v.changelog, v.status, v.checks, v.review, v.review_notes,
	v.file_count, v.size_bytes, v.submitted_at, v.reviewed_at
	FROM theme_store_versions v JOIN theme_store_listings l ON l.id = v.listing_id LEFT JOIN organizations o ON o.id = l.partner_org_id`

func scanVersion(r pgx.Row) (Version, error) {
	var v Version
	var checks, review []byte
	err := r.Scan(&v.ID, &v.ListingID, &v.Listing, &v.Partner, &v.Version, &v.Changelog, &v.Status, &checks, &review, &v.ReviewNotes,
		&v.FileCount, &v.SizeBytes, &v.SubmittedAt, &v.ReviewedAt)
	_ = json.Unmarshal(checks, &v.Checks)
	_ = json.Unmarshal(review, &v.Review)
	if v.Checks == nil {
		v.Checks = []themepkg.ReviewCheck{}
	}
	if v.Review == nil {
		v.Review = map[string]any{}
	}
	return v, err
}

func (s *Service) versions(ctx context.Context, where string, args ...any) ([]Version, error) {
	// nosemgrep: sql-string-concat -- where is one of this package's fixed conditions; values are $n parameters
	rows, err := s.pool.Query(ctx, `SELECT `+versionCols+` WHERE `+where+` ORDER BY v.submitted_at DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Version, error) { return scanVersion(r) })
	if out == nil {
		out = []Version{}
	}
	return out, err
}

// PartnerListing: a partner's listing with its versions and sales.
type PartnerListing struct {
	Listing
	Versions     []Version `json:"versions"`
	Sales        int       `json:"sales"`
	EarnedMinor  int64     `json:"earned_minor"`
	Installs     int       `json:"installs"`
	PendingCount int       `json:"pending_count"`
}

func (s *Service) partnerListing(ctx context.Context, l Listing) (PartnerListing, error) {
	p := PartnerListing{Listing: l}
	var err error
	if p.Versions, err = s.versions(ctx, `v.listing_id = $1`, l.ID); err != nil {
		return p, err
	}
	for _, v := range p.Versions {
		if v.Status == "pending" {
			p.PendingCount++
		}
	}
	err = s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM theme_licenses WHERE listing_id = $1 AND refunded_at IS NULL),
		(SELECT coalesce(sum(amount_minor), 0) FROM partner_earnings WHERE source = 'theme' AND source_ref = $1 AND status <> 'reversed'),
		(SELECT count(DISTINCT store_id) FROM themes WHERE library_key = $2)`, l.ID, l.Handle).Scan(&p.Sales, &p.EarnedMinor, &p.Installs)
	return p, err
}

// PartnerListings: the organization's themes.
func (s *Service) PartnerListings(ctx context.Context, userID, orgID uuid.UUID) ([]PartnerListing, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return nil, err
	}
	// The latest version whatever its review: a partner's draft has none approved yet.
	ls, err := s.list(ctx, `l.partner_org_id = $1`, []any{orgID}, Filter{Sort: "newest"})
	if err != nil {
		return nil, err
	}
	out := make([]PartnerListing, 0, len(ls))
	for _, l := range ls {
		p, err := s.partnerListing(ctx, l)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Service) orgListing(ctx context.Context, orgID, id uuid.UUID) (Listing, error) {
	l, err := s.getListing(ctx, `l.id = $1`, id)
	if err != nil {
		return l, err
	}
	if l.PartnerOrgID == nil || *l.PartnerOrgID != orgID {
		return l, ErrListingNotFound
	}
	return l, nil
}

// PartnerListing: one of the organization's themes.
func (s *Service) PartnerListing(ctx context.Context, userID, orgID, id uuid.UUID) (PartnerListing, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return PartnerListing{}, err
	}
	l, err := s.orgListing(ctx, orgID, id)
	if err != nil {
		return PartnerListing{}, err
	}
	p, err := s.partnerListing(ctx, l)
	if err != nil {
		return p, err
	}
	reviews, err := s.reviews(ctx, l.ID, false)
	p.ReviewCount = len(reviews)
	return p, err
}

// ListingInput: what a partner edits.
type ListingInput struct {
	Handle       string   `json:"handle"` // the theme key; set once
	Name         string   `json:"name"`
	Tagline      string   `json:"tagline"`
	Description  string   `json:"description"`
	PriceMinor   int64    `json:"price_minor"`
	Industries   []string `json:"industries"`
	CatalogSize  string   `json:"catalog_size"`
	Features     []string `json:"features"`
	Presets      []Preset `json:"presets"`
	DocsURL      string   `json:"docs_url"`
	SupportEmail string   `json:"support_email"`
	SupportURL   string   `json:"support_url"`
	Version      int      `json:"version"`
}

// Prices: free, or 10 to 2,000 (in the billing currency).
const (
	MinPriceMinor = 1000
	MaxPriceMinor = 200000
)

func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

func (s *Service) validate(ctx context.Context, orgID uuid.UUID, in *ListingInput) error {
	in.Name, in.Tagline, in.Description = strings.TrimSpace(in.Name), strings.TrimSpace(in.Tagline), strings.TrimSpace(in.Description)
	in.DocsURL, in.SupportEmail, in.SupportURL = strings.TrimSpace(in.DocsURL), strings.TrimSpace(in.SupportEmail), strings.TrimSpace(in.SupportURL)
	switch n := len([]rune(in.Name)); {
	case n == 0:
		return fieldErr("name", "required", "Give the theme a name.")
	case n > 60:
		return fieldErr("name", "too_long", "Names can be at most 60 characters.")
	}
	if len([]rune(in.Tagline)) > 140 {
		return fieldErr("tagline", "too_long", "The tagline can be at most 140 characters.")
	}
	if len([]rune(in.Description)) > 5000 {
		return fieldErr("description", "too_long", "The description can be at most 5000 characters.")
	}
	if in.PriceMinor != 0 && (in.PriceMinor < MinPriceMinor || in.PriceMinor > MaxPriceMinor) {
		return fieldErr("price_minor", "out_of_range", "A paid theme costs between 10 and 2,000.")
	}
	if in.CatalogSize == "" {
		in.CatalogSize = "any"
	}
	if !slices.Contains([]string{"small", "medium", "large", "any"}, in.CatalogSize) {
		return fieldErr("catalog_size", "invalid", "Choose small, medium, large or any.")
	}
	for _, v := range in.Industries {
		if !slices.Contains(Industries, v) {
			return fieldErr("industries", "invalid", "Unknown industry: "+v)
		}
	}
	for _, v := range in.Features {
		if !slices.Contains(Features, v) {
			return fieldErr("features", "invalid", "Unknown feature: "+v)
		}
	}
	if in.Industries == nil {
		in.Industries = []string{}
	}
	if in.Features == nil {
		in.Features = []string{}
	}
	if len(in.Industries) > 5 || len(in.Features) > 12 {
		return fieldErr("industries", "too_many", "Choose up to 5 industries and 12 features.")
	}
	if in.DocsURL == "" || !httpsURL(in.DocsURL) {
		return fieldErr("docs_url", "invalid", "Link the theme's documentation (https://).")
	}
	if a, err := mail.ParseAddress(in.SupportEmail); err != nil || a.Address != in.SupportEmail {
		return fieldErr("support_email", "invalid", "Give an email address merchants can write to for support.")
	}
	if in.SupportURL != "" && !httpsURL(in.SupportURL) {
		return fieldErr("support_url", "invalid", "The support page must be an https:// address.")
	}
	if len(in.Presets) == 0 {
		return fieldErr("presets", "required", "Add at least one preset with its demo store.")
	}
	if len(in.Presets) > 8 {
		return fieldErr("presets", "too_many", "Up to 8 presets.")
	}
	seen := map[string]bool{}
	for i := range in.Presets {
		p := &in.Presets[i]
		p.Name, p.DemoURL = strings.TrimSpace(p.Name), ""
		if p.Name == "" || len([]rune(p.Name)) > 40 || seen[strings.ToLower(p.Name)] {
			return fieldErr("presets", "invalid", "Each preset needs its own name (up to 40 characters).")
		}
		seen[strings.ToLower(p.Name)] = true
		if p.DemoStoreID == nil {
			return fieldErr("presets", "demo_required", "Each preset needs a demo store.")
		}
		var ok bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM stores WHERE id = $1 AND org_id = $2 AND status <> 'closed')`,
			*p.DemoStoreID, orgID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return fieldErr("presets", "demo_not_yours", "A demo store must be one of your organization's stores.")
		}
	}
	return nil
}

func demoIDs(ps []Preset) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ps))
	for _, p := range ps {
		if p.DemoStoreID != nil && !slices.Contains(out, *p.DemoStoreID) {
			out = append(out, *p.DemoStoreID)
		}
	}
	return out
}

func presetsJSON(ps []Preset) []byte {
	b, _ := json.Marshal(ps)
	return b
}

var handleRe = func(h string) bool {
	if len(h) < 2 || len(h) > 40 {
		return false
	}
	for _, r := range h {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return h[0] != '-' && h[len(h)-1] != '-'
}

// CreateListing starts a theme listing (a draft until a version is approved).
func (s *Service) CreateListing(ctx context.Context, userID, orgID uuid.UUID, in ListingInput) (PartnerListing, error) {
	if err := s.requireOrg(ctx, userID, orgID, buildRoles...); err != nil {
		return PartnerListing{}, err
	}
	in.Handle = strings.ToLower(strings.TrimSpace(in.Handle))
	if !handleRe(in.Handle) {
		return PartnerListing{}, fieldErr("handle", "invalid", "The handle is 2 to 40 lowercase letters, digits and dashes (it's the theme's address in the store).")
	}
	if err := s.validate(ctx, orgID, &in); err != nil {
		return PartnerListing{}, err
	}
	var taken bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM theme_store_listings WHERE theme_key = $1)
		OR EXISTS (SELECT 1 FROM library_themes WHERE key = $1)`, in.Handle).Scan(&taken); err != nil {
		return PartnerListing{}, err
	}
	if taken {
		return PartnerListing{}, fieldErr("handle", "taken", "That handle is taken. Choose another.")
	}
	id := ids.New()
	_, err := s.pool.Exec(ctx, `INSERT INTO theme_store_listings (id, partner_org_id, theme_key, name, tagline, description, price_minor, currency,
		industries, catalog_size, features, presets, demo_store_ids, docs_url, support_email, support_url, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'QAR', $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		id, orgID, in.Handle, in.Name, in.Tagline, in.Description, in.PriceMinor, in.Industries, in.CatalogSize, in.Features, presetsJSON(in.Presets),
		demoIDs(in.Presets), in.DocsURL, in.SupportEmail, in.SupportURL, userID)
	if err != nil {
		if isUnique(err) {
			return PartnerListing{}, fieldErr("handle", "taken", "That handle is taken. Choose another.")
		}
		return PartnerListing{}, err
	}
	s.platformAudit(ctx, "theme_listing.created", userID.String(), "theme_listing:"+id.String(),
		map[string]any{"org_id": orgID, "handle": in.Handle, "price_minor": in.PriceMinor})
	return s.PartnerListing(ctx, userID, orgID, id)
}

// UpdateListing edits a listing (its handle stays).
func (s *Service) UpdateListing(ctx context.Context, userID, orgID, id uuid.UUID, in ListingInput) (PartnerListing, error) {
	if err := s.requireOrg(ctx, userID, orgID, buildRoles...); err != nil {
		return PartnerListing{}, err
	}
	if _, err := s.orgListing(ctx, orgID, id); err != nil {
		return PartnerListing{}, err
	}
	if err := s.validate(ctx, orgID, &in); err != nil {
		return PartnerListing{}, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE theme_store_listings SET name = $3, tagline = $4, description = $5, price_minor = $6, industries = $7,
		catalog_size = $8, features = $9, presets = $10, demo_store_ids = $11, docs_url = $12, support_email = $13, support_url = $14,
		version = version + 1 WHERE id = $1 AND partner_org_id = $2 AND ($15 = 0 OR version = $15)`,
		id, orgID, in.Name, in.Tagline, in.Description, in.PriceMinor, in.Industries, in.CatalogSize, in.Features, presetsJSON(in.Presets),
		demoIDs(in.Presets), in.DocsURL, in.SupportEmail, in.SupportURL, in.Version)
	if err != nil {
		return PartnerListing{}, err
	}
	if tag.RowsAffected() == 0 {
		return PartnerListing{}, errs.Conflict("stale_version", "Someone else changed this listing. Reload and try again.")
	}
	s.platformAudit(ctx, "theme_listing.updated", userID.String(), "theme_listing:"+id.String(),
		map[string]any{"org_id": orgID, "price_minor": in.PriceMinor})
	return s.PartnerListing(ctx, userID, orgID, id)
}

// semver compares a and b (1.2.3): -1, 0 or 1.
func semver(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// MaxPackageBytes: a submitted theme zip.
const MaxPackageBytes = 50 << 20

// SubmitVersion uploads a theme zip as a new version for review. The
// automated checks run first: a version that fails one is refused (each
// failure is a field error), one that passes waits for Sooquna's review.
func (s *Service) SubmitVersion(ctx context.Context, userID, orgID, id uuid.UUID, changelog string, zip []byte) (Version, error) {
	if err := s.requireOrg(ctx, userID, orgID, buildRoles...); err != nil {
		return Version{}, err
	}
	l, err := s.orgListing(ctx, orgID, id)
	if err != nil {
		return Version{}, err
	}
	changelog = strings.TrimSpace(changelog)
	if len([]rune(changelog)) > 5000 {
		return Version{}, fieldErr("changelog", "too_long", "The changelog can be at most 5000 characters.")
	}
	files, probs, err := themepkg.ReadZip(bytes.NewReader(zip), int64(len(zip)))
	if err != nil {
		return Version{}, errs.Invalid("invalid_theme", err.Error())
	}
	if e := themepkg.Errors(probs); len(e) > 0 {
		return Version{}, errs.Invalid("invalid_theme", e[0].Error())
	}
	checks := themepkg.Review(files)
	if themepkg.ReviewFailed(checks) {
		var fe []errs.FieldError
		for _, c := range checks {
			if c.Status == "fail" {
				fe = append(fe, errs.FieldError{Field: "checks." + c.Key, Code: "failed", Message: c.Detail})
			}
		}
		return Version{}, errs.Invalid("theme_review_failed", fmt.Sprintf("The theme failed %d of the theme store's checks.", len(fe)), fe...)
	}
	var m themepkg.Manifest
	_ = json.Unmarshal(files["theme.json"], &m) // Review checked it
	if changelog == "" {
		return Version{}, fieldErr("changelog", "required", "Say what's new in this version.")
	}
	approved, err := s.versions(ctx, `v.listing_id = $1 AND v.status IN ('approved', 'pending')`, id)
	if err != nil {
		return Version{}, err
	}
	for _, v := range approved {
		if v.Status == "pending" {
			return Version{}, errs.Conflict("version_in_review", "Version "+v.Version+" is still in review. Withdraw it to submit another.")
		}
		if semver(m.Version, v.Version) <= 0 {
			return Version{}, fieldErr("version", "not_newer", "theme.json's version must be newer than "+v.Version+".")
		}
	}

	paths := files.Paths()
	var size int64
	for _, p := range paths {
		size += int64(len(files[p]))
	}
	m.Default = false
	manifest, _ := json.Marshal(m)
	checksJSON, _ := json.Marshal(checks)
	vid := ids.New()
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A rejected or withdrawn submission of the same number is replaced.
		if _, err := tx.Exec(ctx, `DELETE FROM theme_store_versions WHERE listing_id = $1 AND version = $2 AND status IN ('rejected', 'withdrawn')`,
			id, m.Version); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM library_themes WHERE key = $1 AND version = $2 AND NOT latest`, l.Handle, m.Version); err != nil {
			return err
		}
		for _, p := range paths {
			if _, err := tx.Exec(ctx, `INSERT INTO library_blobs (sha, size, data) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
				themepkg.Sha(files[p]), len(files[p]), files[p]); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO library_themes (key, version, name, manifest, is_default, latest, partner_org_id, changelog)
			VALUES ($1, $2, $3, $4, false, false, $5, $6)`, l.Handle, m.Version, m.Name, manifest, orgID, changelog); err != nil {
			if isUnique(err) {
				return fieldErr("version", "exists", "Version "+m.Version+" was already published. Raise theme.json's version.")
			}
			return err
		}
		ps, shas, sizes := make([]string, 0, len(paths)), make([]string, 0, len(paths)), make([]int32, 0, len(paths))
		for _, p := range paths {
			ps, shas, sizes = append(ps, p), append(shas, themepkg.Sha(files[p])), append(sizes, int32(len(files[p]))) //nolint:gosec // under 50 MB
		}
		if _, err := tx.Exec(ctx, `INSERT INTO library_theme_files (key, version, path, sha, size)
			SELECT $1, $2, p, s, z FROM unnest($3::text[], $4::text[], $5::int[]) AS x(p, s, z)`, l.Handle, m.Version, ps, shas, sizes); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO theme_store_versions (id, listing_id, version, changelog, checks, file_count, size_bytes, submitted_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, vid, id, m.Version, changelog, checksJSON, len(paths), size, userID)
		if isUnique(err) {
			return errs.Conflict("version_in_review", "Another version is in review. Withdraw it to submit this one.")
		}
		return err
	})
	if err != nil {
		return Version{}, err
	}
	s.platformAudit(ctx, "theme_version.submitted", userID.String(), "theme_version:"+vid.String(),
		map[string]any{"org_id": orgID, "listing_id": id, "version": m.Version})
	return scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionCols+` WHERE v.id = $1`, vid))
}

// dropFiles removes a version's files from the library unless stores use it.
func dropFiles(ctx context.Context, tx pgx.Tx, key, version string) error {
	_, err := tx.Exec(ctx, `DELETE FROM library_themes lt WHERE key = $1 AND version = $2 AND NOT latest
		AND NOT EXISTS (SELECT 1 FROM themes t WHERE t.library_key = lt.key AND t.library_version = lt.version)`, key, version)
	return err
}

// WithdrawVersion takes back a version that's still in review.
func (s *Service) WithdrawVersion(ctx context.Context, userID, orgID, id, vid uuid.UUID) (Version, error) {
	if err := s.requireOrg(ctx, userID, orgID, buildRoles...); err != nil {
		return Version{}, err
	}
	l, err := s.orgListing(ctx, orgID, id)
	if err != nil {
		return Version{}, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var version string
		err := tx.QueryRow(ctx, `UPDATE theme_store_versions SET status = 'withdrawn' WHERE id = $1 AND listing_id = $2 AND status = 'pending'
			RETURNING version`, vid, id).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("not_in_review", "Only a version in review can be withdrawn.")
		}
		if err != nil {
			return err
		}
		return dropFiles(ctx, tx, l.Handle, version)
	})
	if err != nil {
		return Version{}, err
	}
	s.platformAudit(ctx, "theme_version.withdrawn", userID.String(), "theme_version:"+vid.String(), map[string]any{"org_id": orgID})
	return scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionCols+` WHERE v.id = $1`, vid))
}

// PartnerReviews lists a listing's reviews (to reply to).
func (s *Service) PartnerReviews(ctx context.Context, userID, orgID, id uuid.UUID) ([]Review, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return nil, err
	}
	if _, err := s.orgListing(ctx, orgID, id); err != nil {
		return nil, err
	}
	return s.reviews(ctx, id, false)
}

// ReplyReview: the partner answers a review (empty removes the reply).
func (s *Service) ReplyReview(ctx context.Context, userID, orgID, id, rid uuid.UUID, reply string) (Review, error) {
	if err := s.requireOrg(ctx, userID, orgID, buildRoles...); err != nil {
		return Review{}, err
	}
	if _, err := s.orgListing(ctx, orgID, id); err != nil {
		return Review{}, err
	}
	reply = strings.TrimSpace(reply)
	if len([]rune(reply)) > 2000 {
		return Review{}, fieldErr("reply", "too_long", "Replies can be at most 2000 characters.")
	}
	var r Review
	err := s.pool.QueryRow(ctx, `UPDATE theme_store_reviews SET partner_reply = $3 WHERE id = $1 AND listing_id = $2
		RETURNING id, author, rating, body, partner_reply, hidden, created_at, updated_at`, rid, id, reply).
		Scan(&r.ID, &r.Author, &r.Rating, &r.Body, &r.PartnerReply, &r.Hidden, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errs.NotFound("review_not_found", "No such review.")
	}
	if err != nil {
		return r, err
	}
	s.platformAudit(ctx, "theme_review.replied", userID.String(), "theme_review:"+rid.String(), map[string]any{"org_id": orgID})
	return r, nil
}

// Sale: one theme sold, as the partner sees it.
type Sale struct {
	Listing      string     `json:"listing"`
	AmountMinor  int64      `json:"amount_minor"` // the partner's share
	Currency     string     `json:"currency"`
	Status       string     `json:"status"` // accrued | payable | paid | reversed
	PayableAfter *time.Time `json:"payable_after,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Sales: the organization's theme sales (its share of each).
func (s *Service) Sales(ctx context.Context, userID, orgID uuid.UUID) ([]Sale, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT l.name, e.amount_minor, e.currency, e.status::text, e.payable_after, e.created_at FROM partner_earnings e
		JOIN theme_store_listings l ON l.id = e.source_ref WHERE e.partner_org_id = $1 AND e.source = 'theme' ORDER BY e.created_at DESC LIMIT 500`, orgID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Sale, error) {
		var x Sale
		return x, r.Scan(&x.Listing, &x.AmountMinor, &x.Currency, &x.Status, &x.PayableAfter, &x.CreatedAt)
	})
	if out == nil {
		out = []Sale{}
	}
	return out, err
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

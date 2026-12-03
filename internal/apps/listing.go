package apps

// Public App Store listings (specs-v2/43 §6, pass 5). A partner app gets a
// listing (tagline, description, icon, screenshots, video, categories,
// languages, pricing plans, support and privacy links) and asks Sooquna to
// review it. The automated checks run on submit; Sooquna approves or
// rejects it in the ops console. An approved listing is public: merchants
// find it in the admin's App Store (search, categories, ratings), see what
// it can access (from its scopes) and install it. A release that asks for
// access beyond what was reviewed goes through review again.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // listing images
	_ "image/png"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	_ "golang.org/x/image/webp"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Listing categories (the App Store's filters).
var ListingCategories = []string{"marketing", "conversion", "sales_channels", "orders_shipping", "inventory", "customer_support",
	"store_design", "reporting", "finance", "localization", "productivity", "social"}

const (
	maxScreenshots   = 8
	maxIconBytes     = 512 << 10
	maxShotBytes     = 2 << 20
	minIconPx        = 256
	minDescription   = 100
	listingLanguages = 20
)

var (
	errListingNotFound = errs.NotFound("listing_not_found", "That app isn't in the App Store.")
	errScopeReview     = errs.Conflict("scope_review_required",
		"This version asks for access the App Store review didn't approve. Submit it for review: it's released when it's approved.")
	errPublicByReview = fieldErr("distribution", "not_available", "Apps become public when their App Store listing is approved. Submit the listing for review.")
	langRe            = regexp.MustCompile(`^[a-z]{2}$`)
)

// Plan is one of the listing's pricing plans (what the merchant reads; the
// app charges through the Billing API).
type Plan struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"` // free | recurring | one_time | usage
	PriceMinor int64    `json:"price_minor"`
	Currency   string   `json:"currency,omitempty"`
	Interval   string   `json:"interval,omitempty"` // recurring: month | year
	TrialDays  int      `json:"trial_days,omitempty"`
	Features   []string `json:"features"`
}

type ListingImage struct {
	ID  uuid.UUID `json:"id"`
	URL string    `json:"url"`
	Alt string    `json:"alt"`
}

// Listing is an app's App Store page.
type Listing struct {
	AppID           uuid.UUID      `json:"app_id"`
	Handle          string         `json:"handle"`
	Name            string         `json:"name"`
	Developer       string         `json:"developer"` // the partner organization
	Tagline         string         `json:"tagline"`
	Description     string         `json:"description"`
	Categories      []string       `json:"categories"`
	Languages       []string       `json:"languages"`
	VideoURL        string         `json:"video_url"`
	SupportEmail    string         `json:"support_email"`
	SupportURL      string         `json:"support_url"`
	PrivacyURL      string         `json:"privacy_url"`
	DocsURL         string         `json:"docs_url"`
	Plans           []Plan         `json:"plans"`
	Status          string         `json:"status"` // draft | in_review | listed | rejected | delisted
	StatusNote      string         `json:"status_note,omitempty"`
	BuiltForSooquna bool           `json:"built_for_sooquna"`
	Rating          float64        `json:"rating"`
	ReviewCount     int            `json:"review_count"`
	Installs        int            `json:"installs"`
	Icon            *ListingImage  `json:"icon"`
	Screenshots     []ListingImage `json:"screenshots"`
	DataAccess      []ScopeInfo    `json:"data_access"` // from the app's scopes
	Free            bool           `json:"free"`
	ListedAt        *time.Time     `json:"listed_at,omitempty"`
	UpdatedAt       time.Time      `json:"updated_at"`
	RowVersion      int            `json:"version"`

	// In a store's admin:
	Installed  bool    `json:"installed"`
	InstallURL string  `json:"install_url,omitempty"`
	MyReview   *Review `json:"my_review,omitempty"`
}

const listingCols = `p.id, p.handle, p.name, coalesce(o.name, ''), coalesce(l.tagline, ''), coalesce(l.description, ''), coalesce(l.categories, '{}'),
	coalesce(l.languages, '{}'), coalesce(l.video_url, ''), coalesce(l.support_email::text, ''), coalesce(l.support_url, ''), coalesce(l.privacy_url, ''),
	coalesce(l.docs_url, ''), coalesce(l.plans, '[]'), coalesce(l.status, 'draft'), coalesce(l.status_note, ''), coalesce(l.built_for_sooquna, false),
	coalesce((SELECT avg(rating)::float8 FROM app_reviews r WHERE r.app_id = p.id AND NOT r.hidden), 0),
	(SELECT count(*) FROM app_reviews r WHERE r.app_id = p.id AND NOT r.hidden),
	(SELECT count(*) FROM apps a WHERE a.partner_app_id = p.id AND a.status = 'active'), p.scopes, l.listed_at, coalesce(l.updated_at, p.updated_at),
	coalesce(l.version, 0), p.client_id
	FROM partner_apps p LEFT JOIN app_listings l ON l.app_id = p.id LEFT JOIN organizations o ON o.id = p.org_id`

func (s *Service) scanListing(r pgx.Row) (Listing, error) {
	var l Listing
	var plans []byte
	var scopes []string
	var clientID string
	err := r.Scan(&l.AppID, &l.Handle, &l.Name, &l.Developer, &l.Tagline, &l.Description, &l.Categories, &l.Languages, &l.VideoURL, &l.SupportEmail,
		&l.SupportURL, &l.PrivacyURL, &l.DocsURL, &plans, &l.Status, &l.StatusNote, &l.BuiltForSooquna, &l.Rating, &l.ReviewCount, &l.Installs,
		&scopes, &l.ListedAt, &l.UpdatedAt, &l.RowVersion, &clientID)
	if err != nil {
		return l, err
	}
	_ = json.Unmarshal(plans, &l.Plans)
	if l.Plans == nil {
		l.Plans = []Plan{}
	}
	l.Free = true
	for _, p := range l.Plans {
		if p.Kind != "free" && p.PriceMinor > 0 {
			l.Free = false
		}
	}
	l.DataAccess = scopeInfo(scopes)
	l.InstallURL = s.installURL(clientID)
	l.Screenshots = []ListingImage{}
	return l, nil
}

func (s *Service) imageURL(id uuid.UUID) string {
	return strings.TrimRight(s.cfg.APIURL, "/") + "/public/v1/app-store/images/" + id.String()
}

// withImages fills the listings' icons and screenshots.
func (s *Service) withImages(ctx context.Context, ls []Listing) error {
	if len(ls) == 0 {
		return nil
	}
	idx := map[uuid.UUID]int{}
	appIDs := make([]uuid.UUID, len(ls))
	for i, l := range ls {
		idx[l.AppID], appIDs[i] = i, l.AppID
	}
	rows, err := s.platform.Query(ctx, `SELECT id, app_id, kind, alt FROM app_listing_images WHERE app_id = ANY($1) ORDER BY kind, position, created_at`, appIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, app uuid.UUID
		var kind, alt string
		if err := rows.Scan(&id, &app, &kind, &alt); err != nil {
			return err
		}
		img := ListingImage{ID: id, URL: s.imageURL(id), Alt: alt}
		l := &ls[idx[app]]
		if kind == "icon" {
			l.Icon = &img
		} else {
			l.Screenshots = append(l.Screenshots, img)
		}
	}
	return rows.Err()
}

func (s *Service) listings(ctx context.Context, where string, args ...any) ([]Listing, error) {
	// nosemgrep: sql-string-concat -- listingCols and where are fixed fragments built here; values are $n parameters
	rows, err := s.platform.Query(ctx, `SELECT `+listingCols+` `+where, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Listing, error) { return s.scanListing(r) })
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Listing{}
	}
	return out, s.withImages(ctx, out)
}

// ---------- the App Store (merchants) ----------

// ListingFilter narrows the App Store.
type ListingFilter struct {
	Query    string
	Category string
	Language string
	Price    string // free | paid
	Built    bool   // Built for Sooquna only
	Sort     string // popular (default) | rating | newest
}

// listed: public, approved and not switched off.
const listed = `WHERE l.status = 'listed' AND p.distribution = 'public' AND p.disabled_at IS NULL`

// StoreListings lists the App Store's public apps.
func (s *Service) StoreListings(ctx context.Context, f ListingFilter) ([]Listing, error) {
	where, args := listed, []any{}
	add := func(cond string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(" AND "+cond, len(args))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		if utf8.RuneCountInString(q) > 100 {
			q = string([]rune(q)[:100])
		}
		add(`(p.name ILIKE '%%' || $%[1]d || '%%' OR l.tagline ILIKE '%%' || $%[1]d || '%%' OR l.description ILIKE '%%' || $%[1]d || '%%')`, likeEscape(q))
	}
	if f.Category != "" {
		add(`$%d = ANY(l.categories)`, f.Category)
	}
	if f.Language != "" {
		add(`$%d = ANY(l.languages)`, f.Language)
	}
	switch f.Price {
	case "free":
		where += ` AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(l.plans) x WHERE x->>'kind' <> 'free' AND (x->>'price_minor')::bigint > 0)`
	case "paid":
		where += ` AND EXISTS (SELECT 1 FROM jsonb_array_elements(l.plans) x WHERE x->>'kind' <> 'free' AND (x->>'price_minor')::bigint > 0)`
	}
	if f.Built {
		where += ` AND l.built_for_sooquna`
	}
	switch f.Sort {
	case "rating":
		where += ` ORDER BY 18 DESC, 19 DESC, p.name`
	case "newest":
		where += ` ORDER BY l.listed_at DESC NULLS LAST, p.name`
	default:
		where += ` ORDER BY l.built_for_sooquna DESC, 20 DESC, p.name`
	}
	return s.listings(ctx, where+` LIMIT 200`, args...)
}

func likeEscape(q string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
}

// StoreListing is one public app's page, with the store's install state
// and its own review.
func (s *Service) StoreListing(ctx context.Context, handle string) (Listing, []Review, error) {
	ls, err := s.listings(ctx, listed+` AND p.handle = $1`, handle)
	if err != nil {
		return Listing{}, nil, err
	}
	if len(ls) == 0 {
		return Listing{}, nil, errListingNotFound
	}
	l := ls[0]
	reviews, err := s.reviews(ctx, l.AppID, false)
	if err != nil {
		return l, nil, err
	}
	if sc, ok := s.storeCtx(ctx); ok {
		if err := s.platform.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE store_id = $1 AND partner_app_id = $2 AND status = 'active')`,
			sc, l.AppID).Scan(&l.Installed); err != nil {
			return l, nil, err
		}
		for i := range reviews {
			if reviews[i].storeID == sc {
				l.MyReview = &reviews[i]
			}
		}
	}
	return l, reviews, nil
}

func (s *Service) storeCtx(ctx context.Context) (uuid.UUID, bool) {
	sc := current(ctx)
	return sc.ID, sc.ID != uuid.Nil
}

// ListingImage serves a listing image (public).
func (s *Service) ListingImageBytes(ctx context.Context, id uuid.UUID) ([]byte, string, string, error) {
	var b []byte
	var typ, sha string
	err := s.platform.QueryRow(ctx, `SELECT content, content_type, sha256 FROM app_listing_images WHERE id = $1`, id).Scan(&b, &typ, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", "", errs.NotFound("image_not_found", "Image not found.")
	}
	return b, typ, sha, err
}

// ---------- partners ----------

// PartnerListing is the developer's view of the listing.
type PartnerListing struct {
	Listing
	ReviewedScopes      []string     `json:"reviewed_scopes"`
	RevenueSharePercent float64      `json:"revenue_share_percent"`
	Distribution        string       `json:"distribution"`
	Submissions         []Submission `json:"submissions"`
	Checks              []Check      `json:"checks"` // what a submission would get now
}

type Submission struct {
	ID         uuid.UUID  `json:"id"`
	AppID      uuid.UUID  `json:"app_id"`
	VersionID  *uuid.UUID `json:"version_id,omitempty"`
	Version    string     `json:"version,omitempty"`
	Scopes     []string   `json:"scopes"`
	Checks     []Check    `json:"checks"`
	Message    string     `json:"message"`
	Status     string     `json:"status"` // pending | approved | rejected | withdrawn
	Note       string     `json:"note"`
	DecidedBy  string     `json:"decided_by,omitempty"`
	DecidedAt  *time.Time `json:"decided_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	AppName    string     `json:"app_name,omitempty"`
	AppHandle  string     `json:"app_handle,omitempty"`
	Developer  string     `json:"developer,omitempty"`
	ScopesNew  []string   `json:"scopes_new"` // beyond what was reviewed before
	ListStatus string     `json:"listing_status,omitempty"`
}

const submissionCols = `s.id, s.app_id, s.version_id, coalesce(v.version, ''), s.scopes, s.checks, s.message, s.status, s.note, s.decided_by, s.decided_at,
	s.created_at, p.name, p.handle, coalesce(o.name, ''), coalesce(l.reviewed_scopes, '{}'), coalesce(l.status, 'draft')
	FROM app_listing_submissions s JOIN partner_apps p ON p.id = s.app_id LEFT JOIN organizations o ON o.id = p.org_id
	LEFT JOIN app_listings l ON l.app_id = s.app_id LEFT JOIN app_versions v ON v.id = s.version_id`

func scanSubmission(r pgx.CollectableRow) (Submission, error) {
	var x Submission
	var checks []byte
	var reviewed []string
	err := r.Scan(&x.ID, &x.AppID, &x.VersionID, &x.Version, &x.Scopes, &checks, &x.Message, &x.Status, &x.Note, &x.DecidedBy, &x.DecidedAt,
		&x.CreatedAt, &x.AppName, &x.AppHandle, &x.Developer, &reviewed, &x.ListStatus)
	_ = json.Unmarshal(checks, &x.Checks)
	if x.Checks == nil {
		x.Checks = []Check{}
	}
	x.ScopesNew = []string{}
	for _, sc := range x.Scopes {
		if !covers(reviewed, []string{sc}) {
			x.ScopesNew = append(x.ScopesNew, sc)
		}
	}
	return x, err
}

func (s *Service) submissions(ctx context.Context, where string, args ...any) ([]Submission, error) {
	// nosemgrep: sql-string-concat -- submissionCols and where are fixed fragments; values are $n parameters
	rows, err := s.platform.Query(ctx, `SELECT `+submissionCols+` `+where, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scanSubmission)
	if out == nil {
		out = []Submission{}
	}
	return out, err
}

func (s *Service) partnerListing(ctx context.Context, orgID, appID uuid.UUID) (PartnerListing, error) {
	ls, err := s.listings(ctx, `WHERE p.id = $1 AND p.org_id = $2`, appID, orgID)
	if err != nil {
		return PartnerListing{}, err
	}
	if len(ls) == 0 {
		return PartnerListing{}, ErrNotFound
	}
	out := PartnerListing{Listing: ls[0], ReviewedScopes: []string{}, RevenueSharePercent: defaultShare}
	if err := s.platform.QueryRow(ctx, `SELECT p.distribution, coalesce(l.reviewed_scopes, '{}'), coalesce(l.revenue_share_percent::float8, $2)
		FROM partner_apps p LEFT JOIN app_listings l ON l.app_id = p.id WHERE p.id = $1`, appID, defaultShare).
		Scan(&out.Distribution, &out.ReviewedScopes, &out.RevenueSharePercent); err != nil {
		return out, err
	}
	if out.Submissions, err = s.submissions(ctx, `WHERE s.app_id = $1 ORDER BY s.created_at DESC LIMIT 20`, appID); err != nil {
		return out, err
	}
	out.Checks, _, err = s.listingChecks(ctx, appID)
	return out, err
}

// PartnerListing returns an app's listing for its developer.
func (s *Service) PartnerListing(ctx context.Context, userID, orgID, appID uuid.UUID) (PartnerListing, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return PartnerListing{}, err
	}
	return s.partnerListing(ctx, orgID, appID)
}

// ListingInput is what the developer writes.
type ListingInput struct {
	Tagline      string   `json:"tagline"`
	Description  string   `json:"description"`
	Categories   []string `json:"categories"`
	Languages    []string `json:"languages"`
	VideoURL     string   `json:"video_url"`
	SupportEmail string   `json:"support_email"`
	SupportURL   string   `json:"support_url"`
	PrivacyURL   string   `json:"privacy_url"`
	DocsURL      string   `json:"docs_url"`
	Plans        []Plan   `json:"plans"`
	Version      int      `json:"version"`
}

func httpsOrEmpty(field, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(raw) > 2048 {
		return "", fieldErr(field, "invalid", "Use an https:// address.")
	}
	return raw, nil
}

// videoHosts: listing videos are shown from these (embedded players).
var videoHosts = []string{"www.youtube.com", "youtube.com", "youtu.be", "vimeo.com", "player.vimeo.com"}

func (in *ListingInput) validate() error {
	in.Tagline, in.Description = strings.TrimSpace(in.Tagline), strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(in.Tagline) > 100 {
		return fieldErr("tagline", "too_long", "Keep the tagline to 100 characters.")
	}
	if utf8.RuneCountInString(in.Description) > 5000 {
		return fieldErr("description", "too_long", "Keep the description to 5,000 characters.")
	}
	cats := []string{}
	for _, c := range in.Categories {
		if !slices.Contains(ListingCategories, c) {
			return fieldErr("categories", "invalid", "Choose categories from the list.")
		}
		if !slices.Contains(cats, c) {
			cats = append(cats, c)
		}
	}
	if len(cats) > 3 {
		return fieldErr("categories", "too_many", "Choose up to 3 categories.")
	}
	in.Categories = cats
	langs := []string{}
	for _, l := range in.Languages {
		l = strings.ToLower(strings.TrimSpace(l))
		if !langRe.MatchString(l) {
			return fieldErr("languages", "invalid", "Use two-letter language codes (en, ar).")
		}
		if !slices.Contains(langs, l) {
			langs = append(langs, l)
		}
	}
	if len(langs) > listingLanguages {
		return fieldErr("languages", "too_many", "List up to 20 languages.")
	}
	in.Languages = langs
	var err error
	if in.VideoURL, err = httpsOrEmpty("video_url", in.VideoURL); err != nil {
		return err
	}
	if in.VideoURL != "" {
		u, _ := url.Parse(in.VideoURL)
		if !slices.Contains(videoHosts, u.Host) {
			return fieldErr("video_url", "invalid", "Use a YouTube or Vimeo address.")
		}
	}
	for _, f := range []struct {
		name string
		v    *string
	}{{"support_url", &in.SupportURL}, {"privacy_url", &in.PrivacyURL}, {"docs_url", &in.DocsURL}} {
		if *f.v, err = httpsOrEmpty(f.name, *f.v); err != nil {
			return err
		}
	}
	in.SupportEmail = strings.TrimSpace(in.SupportEmail)
	if in.SupportEmail != "" && (!strings.Contains(in.SupportEmail, "@") || len(in.SupportEmail) > 254) {
		return fieldErr("support_email", "invalid", "Enter a valid email address.")
	}
	if len(in.Plans) > 6 {
		return fieldErr("plans", "too_many", "List up to 6 plans.")
	}
	for i := range in.Plans {
		p := &in.Plans[i]
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" || utf8.RuneCountInString(p.Name) > 60 {
			return fieldErr("plans", "invalid_name", "Give each plan a name (60 characters at most).")
		}
		switch p.Kind {
		case "free":
			p.PriceMinor, p.Interval, p.TrialDays = 0, "", 0
		case "recurring":
			if p.Interval != "month" && p.Interval != "year" {
				p.Interval = "month"
			}
		case "one_time", "usage":
			p.Interval = ""
		default:
			return fieldErr("plans", "invalid_kind", "A plan is free, recurring, one-time or usage based.")
		}
		if p.PriceMinor < 0 || p.TrialDays < 0 || p.TrialDays > 365 {
			return fieldErr("plans", "invalid_price", "Prices and trial days can't be negative (trials 365 days at most).")
		}
		if p.Kind != "free" && p.Currency == "" {
			p.Currency = "QAR"
		}
		if len(p.Features) > 10 {
			return fieldErr("plans", "too_many_features", "List up to 10 features a plan.")
		}
		feats := []string{}
		for _, f := range p.Features {
			if f = strings.TrimSpace(f); f != "" {
				if utf8.RuneCountInString(f) > 120 {
					return fieldErr("plans", "feature_too_long", "Keep each feature to 120 characters.")
				}
				feats = append(feats, f)
			}
		}
		p.Features = feats
	}
	if in.Plans == nil {
		in.Plans = []Plan{}
	}
	return nil
}

// SaveListing writes the listing. A listed app's changes show at once (the
// text is checked when it's first reviewed; ops can delist).
func (s *Service) SaveListing(ctx context.Context, userID, orgID, appID uuid.UUID, in ListingInput) (PartnerListing, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return PartnerListing{}, err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return PartnerListing{}, err
	}
	if err := in.validate(); err != nil {
		return PartnerListing{}, err
	}
	plans, _ := json.Marshal(in.Plans)
	tag, err := s.platform.Exec(ctx, `INSERT INTO app_listings (app_id, tagline, description, categories, languages, video_url, support_email,
		support_url, privacy_url, docs_url, plans) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (app_id) DO UPDATE SET tagline = excluded.tagline, description = excluded.description, categories = excluded.categories,
		languages = excluded.languages, video_url = excluded.video_url, support_email = excluded.support_email, support_url = excluded.support_url,
		privacy_url = excluded.privacy_url, docs_url = excluded.docs_url, plans = excluded.plans, version = app_listings.version + 1
		WHERE app_listings.version = $12`,
		appID, in.Tagline, in.Description, in.Categories, in.Languages, in.VideoURL, in.SupportEmail, in.SupportURL, in.PrivacyURL, in.DocsURL, plans, in.Version)
	if err != nil {
		return PartnerListing{}, err
	}
	if tag.RowsAffected() == 0 {
		return PartnerListing{}, ErrVersion
	}
	if err := s.platformAudit(ctx, "partner_app.listing_saved", userID, orgID, appID, nil); err != nil {
		return PartnerListing{}, err
	}
	return s.partnerListing(ctx, orgID, appID)
}

// AddListingImage stores an icon (replacing the old one) or a screenshot.
func (s *Service) AddListingImage(ctx context.Context, userID, orgID, appID uuid.UUID, kind, alt string, b []byte) (ListingImage, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return ListingImage{}, err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return ListingImage{}, err
	}
	if kind != "icon" && kind != "screenshot" {
		return ListingImage{}, fieldErr("kind", "invalid", "An image is the icon or a screenshot.")
	}
	limit := maxShotBytes
	if kind == "icon" {
		limit = maxIconBytes
	}
	if len(b) == 0 || len(b) > limit {
		return ListingImage{}, fieldErr("file", "too_large", fmt.Sprintf("Upload an image up to %d KB.", limit>>10))
	}
	typ := http.DetectContentType(b)
	if typ != "image/png" && typ != "image/jpeg" && typ != "image/webp" {
		return ListingImage{}, fieldErr("file", "invalid_type", "Upload a PNG, JPEG or WebP image.")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return ListingImage{}, fieldErr("file", "invalid_image", "This image can't be read.")
	}
	if kind == "icon" && (cfg.Width != cfg.Height || cfg.Width < minIconPx) {
		return ListingImage{}, fieldErr("file", "icon_size", "The icon must be square, at least 256 × 256 pixels.")
	}
	if kind == "screenshot" && (cfg.Width < 800 || cfg.Height < 450) {
		return ListingImage{}, fieldErr("file", "screenshot_size", "Screenshots must be at least 800 × 450 pixels.")
	}
	if alt = strings.TrimSpace(alt); utf8.RuneCountInString(alt) > 200 {
		return ListingImage{}, fieldErr("alt", "too_long", "Keep the description to 200 characters.")
	}
	sum := sha256.Sum256(b)
	img := ListingImage{ID: ids.New(), Alt: alt}
	img.URL = s.imageURL(img.ID)
	err = pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		pos := 0
		if kind == "icon" {
			if _, err := tx.Exec(ctx, `DELETE FROM app_listing_images WHERE app_id = $1 AND kind = 'icon'`, appID); err != nil {
				return err
			}
		} else {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(max(position) + 1, 0) FROM app_listing_images WHERE app_id = $1 AND kind = 'screenshot'`,
				appID).Scan(&n, &pos); err != nil {
				return err
			}
			if n >= maxScreenshots {
				return fieldErr("file", "too_many", "A listing has up to 8 screenshots. Remove one first.")
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO app_listing_images (id, app_id, kind, position, alt, content, content_type, sha256) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			img.ID, appID, kind, pos, alt, b, typ, hex.EncodeToString(sum[:]))
		return err
	})
	if err != nil {
		return ListingImage{}, err
	}
	return img, s.platformAudit(ctx, "partner_app.listing_image_added", userID, orgID, appID, map[string]any{"kind": kind})
}

// DeleteListingImage removes an image.
func (s *Service) DeleteListingImage(ctx context.Context, userID, orgID, appID, imageID uuid.UUID) error {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return err
	}
	if _, err := s.platform.Exec(ctx, `DELETE FROM app_listing_images WHERE id = $1 AND app_id = $2`, imageID, appID); err != nil {
		return err
	}
	return s.platformAudit(ctx, "partner_app.listing_image_removed", userID, orgID, appID, nil)
}

// listingChecks runs the automated checks of a submission. failed: a
// "fail" blocks the submission.
func (s *Service) listingChecks(ctx context.Context, appID uuid.UUID) ([]Check, bool, error) {
	var l Listing
	ls, err := s.listings(ctx, `WHERE p.id = $1`, appID)
	if err != nil || len(ls) == 0 {
		return nil, false, err
	}
	l = ls[0]
	var appURL, distribution string
	var scopes []string
	var disabled bool
	var current *uuid.UUID
	if err := s.platform.QueryRow(ctx, `SELECT app_url, distribution, scopes, disabled_at IS NOT NULL, current_version_id FROM partner_apps WHERE id = $1`, appID).
		Scan(&appURL, &distribution, &scopes, &disabled, &current); err != nil {
		return nil, false, err
	}
	var m *Manifest
	if current != nil {
		if m, err = s.installedManifest(ctx, current); err != nil {
			return nil, false, err
		}
	}
	var out []Check
	failed := false
	add := func(key string, ok bool, warn bool, pass, problem string) {
		c := Check{Key: key, Status: "pass", Detail: pass}
		if !ok {
			c.Status, c.Detail = "fail", problem
			if warn {
				c.Status = "warn"
			} else {
				failed = true
			}
		}
		out = append(out, c)
	}
	add("distribution", distribution != "custom", false, "The app can be installed by any store.", "A custom app is for one store: it can't be listed.")
	add("switched_off", !disabled, false, "The app is on.", "Sooquna switched this app off.")
	add("released_version", current != nil, false, "A released version is installed by stores.", "Release a version of the app first.")
	add("app_url", strings.HasPrefix(appURL, "https://"), false, "The app has an https address.", "Set the app's https address.")
	add("tagline", l.Tagline != "", false, "The listing has a tagline.", "Write a tagline.")
	add("description", utf8.RuneCountInString(l.Description) >= minDescription, false, "The description says what the app does.",
		fmt.Sprintf("Write a description of at least %d characters.", minDescription))
	add("icon", l.Icon != nil, false, "The listing has an icon.", "Upload a square icon.")
	add("screenshots", len(l.Screenshots) > 0, false, fmt.Sprintf("%d screenshot(s).", len(l.Screenshots)), "Upload at least one screenshot.")
	add("screenshot_count", len(l.Screenshots) >= 3, true, "Three or more screenshots.", "Merchants decide faster with three or more screenshots.")
	add("categories", len(l.Categories) > 0, false, "The app is in a category.", "Choose a category.")
	add("languages", len(l.Languages) > 0, false, "The app's languages are listed.", "List the languages the app is in.")
	add("arabic", slices.Contains(l.Languages, "ar"), true, "The app is in Arabic.", "The app isn't listed in Arabic: Arabic-speaking merchants may pass it by.")
	add("support", l.SupportEmail != "" || l.SupportURL != "", false, "Merchants can reach support.", "Give a support email or address.")
	add("privacy", l.PrivacyURL != "", false, "The listing links the privacy policy.", "Link your privacy policy.")
	add("plans", len(l.Plans) > 0, false, "The pricing is listed.", "List the app's pricing (a free plan counts).")
	pii := slices.Contains(scopes, "read_customers") || slices.Contains(scopes, "write_customers") || slices.Contains(scopes, authz.ScopeCustomerPII)
	privacyHooks := m != nil && m.Webhooks.Privacy.ShopRedactURL != "" && m.Webhooks.Privacy.CustomersRedactURL != ""
	add("privacy_webhooks", !pii || privacyHooks, false, "Customer data requests reach the app.",
		"The app reads customers: set [webhooks.privacy] shop_redact_url and customers_redact_url in sooquna.app.toml.")
	writes := 0
	for _, sc := range scopes {
		if strings.HasPrefix(sc, "write_") {
			writes++
		}
	}
	add("scopes", writes <= 6, true, "The app asks for focused access.", "The app asks to change many kinds of data: say why in the description.")
	return out, failed, nil
}

// SubmitListing asks Sooquna to review the listing, or a draft version that
// asks for more access (versionID).
func (s *Service) SubmitListing(ctx context.Context, userID, orgID, appID uuid.UUID, versionID *uuid.UUID, message string) (Submission, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return Submission{}, err
	}
	p, err := s.partnerApp(ctx, orgID, appID)
	if err != nil {
		return Submission{}, err
	}
	if utf8.RuneCountInString(message) > 2000 {
		return Submission{}, fieldErr("message", "too_long", "Keep the message to 2,000 characters.")
	}
	scopes := p.Scopes
	if versionID != nil {
		v, err := s.appVersion(ctx, appID, *versionID)
		if err != nil {
			return Submission{}, err
		}
		if v.Status != "draft" {
			return Submission{}, errs.Conflict("version_released", "Submit a version that isn't released yet.")
		}
		scopes = v.Manifest.Scopes
	}
	checks, failed, err := s.listingChecks(ctx, appID)
	if err != nil {
		return Submission{}, err
	}
	if failed {
		return Submission{}, errs.Invalid("listing_checks_failed", "Fix what the checks found before you submit.")
	}
	cj, _ := json.Marshal(checks)
	id := ids.New()
	err = pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO app_listings (app_id) VALUES ($1) ON CONFLICT DO NOTHING`, appID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app_listing_submissions (id, app_id, version_id, scopes, checks, message, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, appID, versionID, scopes, cj, strings.TrimSpace(message), userID); err != nil {
			if isUnique(err) {
				return errs.Conflict("submission_pending", "A submission is already waiting for review.")
			}
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app_listings SET status = 'in_review', version = version + 1 WHERE app_id = $1 AND status IN ('draft', 'rejected', 'delisted')`, appID)
		return err
	})
	if err != nil {
		return Submission{}, err
	}
	if err := s.platformAudit(ctx, "partner_app.listing_submitted", userID, orgID, appID, map[string]any{"submission_id": id}); err != nil {
		return Submission{}, err
	}
	out, err := s.submissions(ctx, `WHERE s.id = $1`, id)
	if err != nil || len(out) == 0 {
		return Submission{}, err
	}
	return out[0], nil
}

// WithdrawListing withdraws a pending submission, or takes a listed app
// out of the App Store (it becomes unlisted: installs keep working).
func (s *Service) WithdrawListing(ctx context.Context, userID, orgID, appID uuid.UUID) (PartnerListing, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return PartnerListing{}, err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return PartnerListing{}, err
	}
	err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE app_listing_submissions SET status = 'withdrawn', decided_at = now(), decided_by = 'developer'
			WHERE app_id = $1 AND status = 'pending'`, appID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			_, err = tx.Exec(ctx, `UPDATE app_listings SET status = CASE WHEN listed_at IS NULL THEN 'draft' ELSE status END, version = version + 1
				WHERE app_id = $1 AND status = 'in_review'`, appID)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE app_listings SET status = 'listed', version = version + 1 WHERE app_id = $1 AND status = 'in_review'`, appID)
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_listings SET status = 'delisted', status_note = 'Withdrawn by the developer.', version = version + 1
			WHERE app_id = $1 AND status = 'listed'`, appID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE partner_apps SET distribution = 'unlisted', version = version + 1 WHERE id = $1 AND distribution = 'public'`, appID)
		return err
	})
	if err != nil {
		return PartnerListing{}, err
	}
	if err := s.platformAudit(ctx, "partner_app.listing_withdrawn", userID, orgID, appID, nil); err != nil {
		return PartnerListing{}, err
	}
	return s.partnerListing(ctx, orgID, appID)
}

// reviewedScopes is what the listing review approved (nil when the app
// isn't public).
func (s *Service) reviewedScopes(ctx context.Context, appID uuid.UUID) ([]string, bool, error) {
	var scopes []string
	err := s.platform.QueryRow(ctx, `SELECT l.reviewed_scopes FROM app_listings l JOIN partner_apps p ON p.id = l.app_id
		WHERE l.app_id = $1 AND p.distribution = 'public'`, appID).Scan(&scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return scopes, err == nil, err
}

// Package content is Online Store content (specs 21): pages, blogs and
// articles with comments, navigation menus, URL redirects, policies,
// preferences and storefront form submissions. Storefront rendering of all
// of it lives in internal/render.
package content

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/microcosm-cc/bluemonday"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	// AdminURL links staff notifications (new contact message, comment).
	AdminURL string
	Argon2   identity.Argon2Params
}

type Service struct {
	cfg    Config
	tdb    *db.TenantDB
	rc     redis.Cmdable
	media  *media.Service
	notify *notify.Service
	events outbox.Emitter
	hasher *identity.Hasher
	log    *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, rc redis.Cmdable, jc *jobs.Client, ms *media.Service, n *notify.Service, log *slog.Logger) *Service {
	p := cfg.Argon2
	if p.Iterations == 0 {
		p = identity.Argon2Params{MemoryKiB: 64 * 1024, Iterations: 3, Parallelism: 2} // specs 01 §7
	}
	return &Service{cfg: cfg, tdb: tdb, rc: rc, media: ms, notify: n, events: outbox.Emitter{Jobs: jc}, hasher: identity.NewHasher(p), log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func (s *Service) emit(ctx context.Context, tx db.TenantTx, typ, resType string, id uuid.UUID) error {
	return s.events.Emit(ctx, tx, typ, outbox.Resource{Type: resType, ID: id.String()}, nil)
}

var ErrVersionConflict = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see the changes.")

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func clean(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// ---------- rich text ----------

// Embeds allowed in pages and articles (specs 21 §1): YouTube, Vimeo and
// Google Maps only.
var embedSrc = regexp.MustCompile(`^https://(www\.youtube(-nocookie)?\.com/embed/|player\.vimeo\.com/video/|www\.google\.com/maps/embed)[A-Za-z0-9_\-/?=&%.,!:;+]*$`)

var richPolicy = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowElements("figure", "figcaption", "mark", "s", "u", "sub", "sup", "iframe")
	p.AllowAttrs("dir").Matching(regexp.MustCompile(`^(ltr|rtl|auto)$`)).Globally()
	p.AllowAttrs("style").Matching(regexp.MustCompile(`^text-align:\s*(left|right|center|justify);?$`)).OnElements("p", "h1", "h2", "h3", "h4")
	p.AllowAttrs("src").Matching(embedSrc).OnElements("iframe")
	p.AllowAttrs("width", "height").Matching(regexp.MustCompile(`^\d{1,4}$`)).OnElements("iframe")
	p.AllowAttrs("allowfullscreen").Matching(regexp.MustCompile(`^(|true|allowfullscreen)$`)).OnElements("iframe")
	p.AllowAttrs("loading").Matching(regexp.MustCompile(`^lazy$`)).OnElements("iframe", "img")
	p.RequireNoReferrerOnLinks(true)
	p.AddTargetBlankToFullyQualifiedLinks(true)
	return p
}()

var emptyIframe = regexp.MustCompile(`<iframe(?:\s+(?:width|height|allowfullscreen|loading)="[^"]*")*\s*>\s*</iframe>`)

// Sanitize cleans merchant rich text: never trust client HTML.
func Sanitize(in string) string {
	out := richPolicy.Sanitize(in)
	return strings.TrimSpace(emptyIframe.ReplaceAllString(out, "")) // iframes whose src was refused
}

// ---------- handles ----------

var handleRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func normHandle(in, title, fallback string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(in))
	if h == "" {
		h = store.Slugify(title)
	}
	if h == "" {
		h = fallback
	}
	if !handleRe.MatchString(h) || len(h) > 255 {
		return "", fieldErr("handle", "invalid", "Use lowercase letters, numbers and dashes.")
	}
	return h, nil
}

// uniqueHandle appends -2, -3, … until the handle is free in table (with
// an optional scope column, e.g. articles per blog).
func uniqueHandle(ctx context.Context, tx db.TenantTx, table, scopeCol string, scope any, handle string, self uuid.UUID) (string, error) {
	base := handle
	for i := 1; i < 1000; i++ {
		q := `SELECT EXISTS (SELECT 1 FROM ` + table + ` WHERE handle = $1 AND id <> $2`
		args := []any{handle, self}
		if table == "pages" {
			q += ` AND deleted_at IS NULL`
		}
		if scopeCol != "" {
			q += ` AND ` + scopeCol + ` = $3`
			args = append(args, scope)
		}
		var taken bool
		if err := tx.QueryRow(ctx, q+`)`, args...).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return handle, nil
		}
		suffix := "-" + strconv.Itoa(i)
		if len(base)+len(suffix) > 255 {
			base = base[:255-len(suffix)]
		}
		handle = base + suffix
	}
	return "", fieldErr("handle", "taken", "This handle is taken.")
}

// publishState turns the editor's visibility into columns: visible now,
// hidden, or scheduled.
func publishState(visible bool, publishAt *time.Time, current *time.Time) (published, scheduled *time.Time) {
	now := time.Now().UTC()
	switch {
	case publishAt != nil && publishAt.After(now):
		return nil, publishAt
	case visible:
		if current != nil {
			return current, nil
		}
		return &now, nil
	default:
		return nil, nil
	}
}

// PoliciesReviewed reports whether the merchant has saved a policy since the
// defaults were written (each save bumps its version): the setup guide's
// "Review your policies".
func (s *Service) PoliciesReviewed(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM policies WHERE version > 1)`).Scan(&ok)
	})
	return ok, err
}

// HasRequiredPolicies reports whether the refund, privacy and terms policies
// all have text: a launch precondition (buyers and payment providers expect
// them).
func (s *Service) HasRequiredPolicies(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var n int
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM policies WHERE kind IN ('refund', 'privacy', 'terms') AND btrim(body_html) <> ''`).Scan(&n)
	})
	return n == 3, err
}

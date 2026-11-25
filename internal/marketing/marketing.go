// Package marketing is specs 27: abandoned checkout recovery, marketing
// automations (flows), email campaigns with a block builder, product feeds
// for Google, Meta, TikTok and Snapchat, SEO tools, and the marketing
// activity view over UTM attribution (26).
//
// Marketing email goes only to customers subscribed to email marketing
// (abandoned checkout reminders may go to every buyer as a transactional
// reminder when the store chooses so), carries a one-click unsubscribe
// (RFC 8058) and counts against the plan's monthly quota. Opens, clicks and
// unsubscribes come back on the store's own domain under /.sooquna/m/.
package marketing

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound        = errs.NotFound("not_found", "Not found.")
	ErrVersionConflict = errs.Conflict("version_conflict", "This was changed by someone else. Reload and try again.")
)

type Config struct {
	ClientIPSource httpx.ClientIPSource
	AdminURL       string
	// StorefrontURL is a store's public URL (links in emails, feeds).
	StorefrontURL func(handle string) string
}

// Limits reads plan limits (billing): "marketing_emails" a month.
type Limits interface {
	Limit(ctx context.Context, storeID uuid.UUID, key string) (int64, error)
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	platform  *pgxpool.Pool
	rc        redis.Cmdable
	features  *features.Service
	notify    *notify.Service
	discounts *discounts.Service
	customers *customers.Service
	checkout  *checkout.Service
	media     *media.Service
	stores    *tenancy.Resolver
	limits    Limits
	jobs      *jobs.Client
	events    outbox.Emitter
	limiter   *ratelimit.Limiter
	log       *slog.Logger
	// mail sends campaigns and automation emails (worker; a separate
	// marketing sub-account when configured).
	mail mailer.Mailer
	now  func() time.Time
}

func NewService(cfg Config, tdb *db.TenantDB, platform *pgxpool.Pool, rc redis.Cmdable, feat *features.Service, n *notify.Service,
	disc *discounts.Service, cust *customers.Service, co *checkout.Service, ms *media.Service, stores *tenancy.Resolver, limits Limits,
	jc *jobs.Client, limiter *ratelimit.Limiter, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, platform: platform, rc: rc, features: feat, notify: n, discounts: disc, customers: cust, checkout: co,
		media: ms, stores: stores, limits: limits, jobs: jc, events: outbox.Emitter{Jobs: jc}, limiter: limiter, log: log, now: time.Now}
}

// SetMailer connects the sender (worker).
func (s *Service) SetMailer(m mailer.Mailer) { s.mail = m }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// forStore gives jobs and event handlers the store's context.
func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	if sc, ok := tenancy.FromContext(ctx); ok && sc.ID == storeID {
		return ctx, nil
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

// links is the store's customer-facing links (storelinks).
func (s *Service) links(ctx context.Context) storelinks.Links {
	if s.cfg.StorefrontURL == nil {
		return storelinks.Links{}
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle))
}

func (s *Service) set(ctx context.Context, tx db.TenantTx) features.Set {
	set, err := s.features.Enabled(ctx, tx)
	if err != nil {
		s.log.WarnContext(ctx, "features", slog.Any("error", err))
	}
	return set
}

// system acts for the platform in jobs (discount codes, tags).
func system(ctx context.Context) context.Context {
	return authz.WithEffective(ctx, authz.Effective{StoreID: current(ctx).ID, Kind: "system", ActorName: "Sooquna",
		Permissions: []authz.Permission{authz.DiscountsManage, authz.CustomersEdit, authz.CustomersView, authz.OrdersView}})
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func display(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return currency + " " + m.Decimal()
}

var (
	localeRe = regexp.MustCompile(`^[a-z]{2}$`)
	emailRe  = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

func itoa(n int) string { return strconv.Itoa(n) }

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

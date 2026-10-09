// Package catalog is products, options, variants, media, collections and
// custom data (specs 08). Prices are minor units in the store currency; the
// API speaks decimal strings ("12.50") so no client ever rounds a float.
package catalog

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/microcosm-cc/bluemonday"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Limits (specs 08 §1-2).
const (
	MaxOptions        = 3
	MaxOptionValues   = 255
	MaxVariants       = 2000
	MaxTags           = 250
	MaxBodyHTML       = 512 << 10
	DefaultTitle      = "Default Title"
	SyncBulkLimit     = 50 // bulk actions above this run as a job (specs 07 §6)
	channelOnline     = "online_store"
	resourceProduct   = "product"
	resourceCollect   = "collection"
	maxSEOTitle       = 70 * 4 // generous: Arabic, emoji
	maxSEODescription = 320 * 4
)

var (
	ErrNotFound        = errs.NotFound("product_not_found", "Product not found.")
	ErrVersionConflict = errs.Conflict("version_conflict", "This product was changed by someone else. Reload to see their changes.")
	handleRe           = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// InventoryHooks lets module 09 create and remove inventory items with
// variants, inside the same transaction (specs 08: "inventory items created
// with variants").
type InventoryHooks interface {
	VariantsCreated(ctx context.Context, tx db.TenantTx, variants []VariantRef) error
	VariantsDeleted(ctx context.Context, tx db.TenantTx, inventoryItemIDs []uuid.UUID) error
	// SetInitialStock sets available at the first location (CSV imports).
	SetInitialStock(ctx context.Context, tx db.TenantTx, variantID uuid.UUID, qty int) error
}

type VariantRef struct {
	VariantID  uuid.UUID
	ProductID  uuid.UUID
	SKU        string
	Tracked    bool
	Quantities []InventoryQuantity // starting available stock per location
}

type Service struct {
	tdb    *db.TenantDB
	pool   *pgxpool.Pool // sooquna_platform: global scheduled-publish sweep
	jobs   *jobs.Client
	rc     redis.Cmdable
	events outbox.Emitter
	media  *media.Service
	log    *slog.Logger

	mu         sync.RWMutex
	inventory  InventoryHooks
	redirector Redirector
}

// Redirector keeps old URLs working when a handle changes (module 21).
type Redirector interface {
	AutoRedirect(ctx context.Context, tx db.TenantTx, from, to string) error
}

// SetRedirector wires module 21.
func (s *Service) SetRedirector(r Redirector) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.redirector = r
}

// handleMoved leaves a redirect from the old URL to the new one.
func (s *Service) handleMoved(ctx context.Context, tx db.TenantTx, prefix, from, to string) error {
	s.mu.RLock()
	r := s.redirector
	s.mu.RUnlock()
	if r == nil || from == to {
		return nil
	}
	return r.AutoRedirect(ctx, tx, prefix+from, prefix+to)
}

func NewService(tdb *db.TenantDB, pool *pgxpool.Pool, jc *jobs.Client, rc redis.Cmdable, ms *media.Service, log *slog.Logger) *Service {
	return &Service{tdb: tdb, pool: pool, jobs: jc, rc: rc, events: outbox.Emitter{Jobs: jc}, media: ms, log: log}
}

func regexpMust(p string) *regexp.Regexp { return regexp.MustCompile(p) }

// SetInventory wires module 09.
func (s *Service) SetInventory(h InventoryHooks) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inventory = h
}

func (s *Service) inventoryHooks() InventoryHooks {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.inventory
}

// current returns the request's store (id, currency).
func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx, q *catalogdb.Queries) error) error {
	return wrap(s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		return fn(tx, catalogdb.New(tx))
	}))
}

func wrap(err error) error {
	var e *errs.Error
	if err == nil || errors.As(err, &e) {
		return err
	}
	return errs.Internal(err)
}

func isUnique(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && (constraint == "" || pg.ConstraintName == constraint)
}

// ---------- html ----------

var sanitizer = func() *bluemonday.Policy {
	// What the description editor (TipTap) produces, nothing executable.
	p := bluemonday.UGCPolicy()
	p.AllowElements("figure", "figcaption", "mark", "s", "u", "sub", "sup")
	p.AllowAttrs("dir").Matching(regexp.MustCompile(`^(ltr|rtl|auto)$`)).Globally()
	p.AllowAttrs("style").Matching(regexp.MustCompile(`^text-align:\s*(left|right|center|justify);?$`)).OnElements("p", "h1", "h2", "h3", "h4")
	p.RequireNoReferrerOnLinks(true)
	p.AddTargetBlankToFullyQualifiedLinks(true)
	return p
}()

// SanitizeHTML cleans merchant rich text (descriptions, collection bodies).
func SanitizeHTML(in string) string { return strings.TrimSpace(sanitizer.Sanitize(in)) }

// ---------- money & numbers ----------

func parsePrice(field, v, currency string) (int64, error) {
	m, err := money.Parse(v, currency)
	if err != nil || m.Amount < 0 {
		return 0, errs.Invalid("invalid_price", "Enter a valid amount.", errs.FieldError{Field: field, Code: "invalid", Message: "Enter a valid amount (e.g. 12.50)."})
	}
	return m.Amount, nil
}

func parseOptPrice(field string, v *string, currency string) (*int64, error) {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil, nil
	}
	n, err := parsePrice(field, *v, currency)
	return &n, err
}

func formatPrice(minor int64, currency string) string {
	return money.Money{Amount: minor, Currency: money.Currency(currency)}.Decimal()
}

func formatOptPrice(minor *int64, currency string) *string {
	if minor == nil {
		return nil
	}
	s := formatPrice(*minor, currency)
	return &s
}

var unitGrams = map[string]float64{"g": 1, "kg": 1000, "lb": 453.59237, "oz": 28.349523125}

func toGrams(w float64, unit string) (int32, error) {
	f, ok := unitGrams[unit]
	if !ok || w < 0 || math.IsNaN(w) || w*f > 1e9 {
		return 0, errs.Invalid("invalid_weight", "Enter a valid weight.")
	}
	return int32(math.Round(w * f)), nil
}

func fromGrams(g int32, unit string) float64 {
	f, ok := unitGrams[unit]
	if !ok {
		f = 1
	}
	return math.Round(float64(g)/f*1000) / 1000
}

func clean(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > max {
		r := []rune(s)
		s = string(r[:max])
	}
	return s
}

func canSeeCost(ctx context.Context) bool {
	e, ok := authz.FromContext(ctx)
	return ok && e.Has(authz.ProductsCostView)
}

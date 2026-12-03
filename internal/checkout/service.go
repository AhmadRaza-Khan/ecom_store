// Package checkout is the storefront cart and the one-page checkout
// (specs 11), modelled on Sooquna: a server-side cart behind Sooquna's AJAX
// API (/cart.js, /cart/add.js, …), and checkout at /checkouts/{token} that
// prices with the same pipeline, validates everything again before payment,
// and hands off to payments (12) and orders (13).
package checkout

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/tax"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	ClientIPSource httpx.ClientIPSource
	// StorefrontURL is the store's public URL (recovery links in the admin).
	StorefrontURL func(handle string) string
	// AssetVersion busts caches of the checkout's CSS/JS (set from a hash).
	AssetVersion string
}

type Service struct {
	events     *outbox.Emitter
	themedCart bool
	cfg        Config
	tdb        *db.TenantDB
	rc         redis.Cmdable
	catalog    *catalog.Service
	inventory  *inventory.Service
	customers  *customers.Service
	tax        *tax.Service
	discounts  *discounts.Service
	shipping   *shipping.Service
	log        *slog.Logger

	payments  Payments
	orders    Orders
	drafts    DraftInvoices // draft orders' payment links (13)
	giftCards GiftCards
	loyalty   Loyalty       // rewards program (specs-v2/50)
	fns       Functions     // apps' functions (specs-v2/43)
	offers    PostPurchase  // post-purchase offers (specs-v2/61)
	preorders PreorderRules // pre-orders (specs-v2/52)
	ui        UIExtensions  // apps' checkout UI extensions (specs-v2/43)
	pixels    Pixels        // the customer events sandbox on checkout pages (26)
	invoices  func(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) []InvoiceLink
	// gift: whether the store takes gift messages, and the longest one
	// (store feature "gift_message", 39).
	gift        func(ctx context.Context, tx db.TenantTx) (bool, int)
	waMarketing func(ctx context.Context, tx db.TenantTx) bool
	// tracker records the cart and checkout steps for analytics (26).
	tracker Tracker
	// stages is the pricing pipeline (price.go), the built-in stages until a
	// V2 module inserts its own.
	stages []PricingStage
}

// Tracker records storefront events server-side (internal/analytics).
type Tracker interface {
	Track(w http.ResponseWriter, r *http.Request, e analytics.Event)
}

// SetTracker connects analytics.
func (s *Service) SetTracker(t Tracker) { s.tracker = t }

func (s *Service) track(w http.ResponseWriter, r *http.Request, e analytics.Event) {
	if s.tracker != nil {
		s.tracker.Track(w, r, e)
	}
}

// SetGiftMessages connects the gift message feature.
// SetWhatsAppMarketing tells whether the phone marketing box covers
// WhatsApp broadcasts.
func (s *Service) SetWhatsAppMarketing(fn func(ctx context.Context, tx db.TenantTx) bool) {
	s.waMarketing = fn
}

func (s *Service) SetGiftMessages(fn func(ctx context.Context, tx db.TenantTx) (bool, int)) {
	s.gift = fn
}

func (s *Service) giftMessages(ctx context.Context, tx db.TenantTx) (bool, int) {
	if s.gift == nil {
		return false, 0
	}
	return s.gift(ctx, tx)
}

// InvoiceLink is an order's invoice or credit note on the thank-you page (15).
type InvoiceLink struct {
	ID         uuid.UUID
	Number     string
	CreditNote bool
}

// SetInvoiceLinks connects module 15's invoices.
func (s *Service) SetInvoiceLinks(fn func(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) []InvoiceLink) {
	s.invoices = fn
}

func NewService(cfg Config, tdb *db.TenantDB, rc redis.Cmdable, cat *catalog.Service, inv *inventory.Service, cust *customers.Service,
	tx *tax.Service, disc *discounts.Service, ship *shipping.Service, log *slog.Logger) *Service {
	if cfg.AssetVersion == "" {
		cfg.AssetVersion = staticVersion()
	}
	return &Service{cfg: cfg, tdb: tdb, rc: rc, catalog: cat, inventory: inv, customers: cust, tax: tx, discounts: disc, shipping: ship, log: log}
}

// SetEvents lets checkout and cart changes reach webhooks (30): checkout
// created/updated and cart updated (both debounced per resource).
func (s *Service) SetEvents(e outbox.Emitter) { s.events = &e }

func (s *Service) emit(ctx context.Context, tx db.TenantTx, typ, resType string, id uuid.UUID, debounce time.Duration) error {
	if s.events == nil {
		return nil
	}
	res := outbox.Resource{Type: resType, ID: id.String()}
	if debounce > 0 {
		return s.events.EmitDebounced(ctx, tx, typ, res, debounce)
	}
	return s.events.Emit(ctx, tx, typ, res, nil)
}

// SetThemedCart leaves GET /cart to the storefront theme.
func (s *Service) SetThemedCart(v bool) { s.themedCart = v }

// SetPayments and SetOrders connect modules 12 and 13.
func (s *Service) SetPayments(p Payments) { s.payments = p }

// SetGiftCards lets buyers pay with gift cards (16 §4).
func (s *Service) SetGiftCards(g GiftCards) { s.giftCards = g }

// SetLoyalty connects the rewards program (specs-v2/50).
func (s *Service) SetLoyalty(l Loyalty) { s.loyalty = l }
func (s *Service) SetOrders(o Orders)   { s.orders = o }

// SetPostPurchase shows offers after payment (specs-v2/61).
func (s *Service) SetPostPurchase(p PostPurchase) { s.offers = p }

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

// newToken is an opaque, unguessable token (cart cookie, checkout URL).
func newToken() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func hashString(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:16])
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

func parseMoney(field, v, currency string) (int64, error) {
	m, err := money.Parse(strings.TrimSpace(v), currency)
	if err != nil || m.Amount < 0 {
		return 0, fieldErr(field, "invalid", "Enter an amount like 5.00.")
	}
	return m.Amount, nil
}

var _ = uuid.Nil

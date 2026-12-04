// Package orders is orders, fulfillment, refunds and draft orders (specs 13),
// modelled on Sooquna: an order is an immutable snapshot of what was bought
// with independent payment, fulfillment and state statuses; stock flows
// through inventory (09), money through the payments ledger (12).
package orders

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tax"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound        = errs.NotFound("order_not_found", "Order not found.")
	ErrVersionConflict = errs.Conflict("version_conflict", "This order was changed by someone else. Reload to see the changes.")
)

type Config struct {
	// StorefrontURL is a store's public URL (order status links in emails).
	StorefrontURL func(handle string) string
	// AdminURL is the admin's base URL (links in staff notifications).
	AdminURL string
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	inventory *inventory.Service
	customers *customers.Service
	discounts *discounts.Service
	tax       *tax.Service
	catalog   *catalog.Service
	shipping  *shipping.Service
	notify    *notify.Service
	events    outbox.Emitter
	log       *slog.Logger
	// codConfirm: cash on delivery orders wait for the customer's
	// confirmation (store feature "cod_confirmation", 39).
	codConfirm  func(ctx context.Context, tx db.TenantTx) bool
	waMarketing func(ctx context.Context, tx db.TenantTx) bool
	giftCards   GiftCardRefunds
	downloads   Downloads
	chats       Conversations
}

// Conversations finds the WhatsApp conversation an order is credited to
// (the inbox, specs-v2/58 f).
type Conversations interface {
	ConversationFor(ctx context.Context, tx db.TenantTx, phone string, customerID *uuid.UUID) (*uuid.UUID, error)
}

// SetConversations connects order attribution to WhatsApp conversations.
func (s *Service) SetConversations(c Conversations) { s.chats = c }

// GiftCardRefunds (16 §4): refunds go back to the gift cards that paid,
// and can be given as a new gift card.
type GiftCardRefunds interface {
	RefundToCards(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, amount int64, currency, actor string) (int64, error)
	IssueRefundCard(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, amount int64, currency, actor string) (string, error)
}

// SetGiftCards connects gift card refunds.
func (s *Service) SetGiftCards(g GiftCardRefunds) { s.giftCards = g }

// Downloads gives an order's digital files to the buyer (specs 13 §5).
type Downloads interface {
	Grant(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error
}

// SetDownloads connects digital product downloads.
func (s *Service) SetDownloads(d Downloads) { s.downloads = d }

// SetWhatsAppMarketing tells whether checkout's phone marketing box
// covers WhatsApp broadcasts (its consent is recorded for both).
func (s *Service) SetWhatsAppMarketing(fn func(ctx context.Context, tx db.TenantTx) bool) {
	s.waMarketing = fn
}

// SetCODConfirmation connects the COD confirmation feature.
func (s *Service) SetCODConfirmation(fn func(ctx context.Context, tx db.TenantTx) bool) {
	s.codConfirm = fn
}

func NewService(cfg Config, tdb *db.TenantDB, jc *jobs.Client, cat *catalog.Service, inv *inventory.Service, cust *customers.Service,
	disc *discounts.Service, tx *tax.Service, sh *shipping.Service, n *notify.Service, co *checkout.Service, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, catalog: cat, inventory: inv, customers: cust, discounts: disc, tax: tx, shipping: sh, notify: n,
		events: outbox.Emitter{Jobs: jc}, log: log}
	co.SetOrders(s)
	return s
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

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

// display formats for people: "QAR 115.00".
func display(amount int64, currency string) string {
	if amount < 0 {
		return "-" + currency + " " + decimal(-amount, currency)
	}
	return currency + " " + decimal(amount, currency)
}

func parseAmount(field, v, currency string) (int64, error) {
	m, err := money.Parse(strings.TrimSpace(v), currency)
	if err != nil || m.Amount < 0 {
		return 0, fieldErr(field, "invalid", "Enter an amount like 25.00.")
	}
	return m.Amount, nil
}

// statusURL is the buyer's order status page (internal/account).
func (s *Service) statusURL(ctx context.Context, token string) string {
	if s.cfg.StorefrontURL == nil || token == "" {
		return ""
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle)).OrderStatus(token)
}

// event adds a timeline entry by the request's actor (or the system).
func event(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, kind, message string, data map[string]any) error {
	a := audit.ActorFrom(ctx)
	authorType := a.Type
	if authorType == "" {
		authorType = "system"
	}
	raw, _ := json.Marshal(data)
	if data == nil {
		raw = []byte("{}")
	}
	_, err := tx.Exec(ctx, `INSERT INTO order_events (store_id, id, order_id, kind, message, data, author_type, author_id, author_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tx.StoreID(), ids.New(), orderID, kind, message, raw, authorType, a.ID, a.Name)
	return err
}

func (s *Service) emit(ctx context.Context, tx db.TenantTx, typ string, id uuid.UUID) error {
	return s.events.Emit(ctx, tx, typ, outbox.Resource{Type: "order", ID: id.String()}, nil)
}

// emitData is an order event with details (webhook topics pick a refund,
// fulfillment or transaction out of the order by them).
func (s *Service) emitData(ctx context.Context, tx db.TenantTx, typ string, id uuid.UUID, data map[string]any) error {
	return s.events.Emit(ctx, tx, typ, outbox.Resource{Type: "order", ID: id.String()}, data)
}

// ---------- statuses ----------

// financialStatus derives Sooquna's payment status from the money ledger.
func financialStatus(total, received, refunded int64, cancelled bool) string {
	switch {
	case received == 0 && cancelled:
		return "voided"
	case received == 0:
		return "pending"
	case refunded > 0 && refunded >= received:
		return "refunded"
	case refunded > 0:
		return "partially_refunded"
	case received >= total:
		return "paid"
	default:
		return "partially_paid"
	}
}

// refreshStatuses recomputes the order's payment and fulfillment statuses.
func refreshStatuses(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	var total, received, refunded int64
	var state string
	if err := tx.QueryRow(ctx, `SELECT total, total_received, total_refunded, state FROM orders WHERE id = $1`, orderID).
		Scan(&total, &received, &refunded, &state); err != nil {
		return err
	}
	var qty, fulfilled int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(quantity - refunded_quantity), 0), coalesce(sum(least(fulfilled_quantity, quantity - refunded_quantity)), 0)
		FROM order_lines WHERE order_id = $1 AND requires_shipping`, orderID).Scan(&qty, &fulfilled); err != nil {
		return err
	}
	var onHold, scheduled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM fulfillment_orders WHERE order_id = $1 AND status = 'on_hold' AND hold_reason IS DISTINCT FROM 'preorder'),
		EXISTS (SELECT 1 FROM fulfillment_orders WHERE order_id = $1 AND status = 'on_hold' AND hold_reason = 'preorder')`, orderID).Scan(&onHold, &scheduled); err != nil {
		return err
	}
	fs := "unfulfilled"
	switch {
	case qty > 0 && fulfilled >= qty:
		fs = "fulfilled"
	case fulfilled > 0:
		fs = "partially_fulfilled"
	case qty == 0:
		fs = "fulfilled" // nothing to send (all refunded, or digital)
	case onHold:
		fs = "on_hold"
	case scheduled:
		fs = "scheduled" // pre-orders waiting for stock (specs-v2/52)
	}
	_, err := tx.Exec(ctx, `UPDATE orders SET financial_status = $2, fulfillment_status = $3, version = version + 1 WHERE id = $1`,
		orderID, financialStatus(total, received, refunded, state == "cancelled"), fs)
	return err
}

func now() time.Time { return time.Now().UTC() }

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func clean(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

func normalizeTags(tags []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tags {
		t = clean(t, 255)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	if len(out) > 250 {
		return nil, fieldErr("tags", "too_many", "An order can have at most 250 tags.")
	}
	return out, nil
}

// setTags replaces an order's tags.
func setTags(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, tags []string) error {
	tags, err := normalizeTags(tags)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM order_tags WHERE order_id = $1`, orderID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO order_tags (store_id, order_id, tag) SELECT $1, $2, unnest($3::text[])`, tx.StoreID(), orderID, tags)
	return err
}

// OrderName implements checkout.OrderNamer (the thank-you page's "#1001").
func (s *Service) OrderName(ctx context.Context, tx db.TenantTx, id uuid.UUID) string {
	var name string
	_ = tx.QueryRow(ctx, `SELECT name FROM orders WHERE id = $1`, id).Scan(&name)
	return name
}

// HasRealOrder reports whether the store has an order that isn't sample data
// (specs 32): the setup guide's "Place a test order".
func (s *Service) HasRealOrder(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM orders WHERE NOT is_sample)`).Scan(&ok)
	})
	return ok, err
}

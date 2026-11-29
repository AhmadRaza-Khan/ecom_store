// Package giftcards is specs 16 §4: gift cards sold as products, issued by
// staff or as a refund, and redeemed at checkout as a payment (part of a
// card, several cards per checkout). Codes are 16 characters from an
// alphabet without look-alikes, shown once in full and stored as a SHA-256
// hash with the last 4 for display; every balance change is a row in an
// append-only ledger.
package giftcards

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

//go:embed locales/*.json
var localesFS embed.FS

//go:embed templates/*.html
var templatesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

var (
	ErrNotFound   = errs.NotFound("gift_card_not_found", "Gift card not found.")
	ErrOff        = errs.Forbidden("gift_cards_unavailable", "Gift cards aren't available on this store's plan.")
	ErrVersion    = errs.Conflict("version_conflict", "This gift card was changed by someone else. Reload and try again.")
	errChanged    = errs.Conflict("gift_card_changed", "A gift card's balance changed. Review your order and try again.")
	errCodeExists = errs.Conflict("gift_card_code_taken", "A gift card with this code already exists.")
)

// alphabet leaves out look-alikes (0/O, 1/I/L).
const (
	alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLen  = 16
)

type Config struct {
	ClientIPSource httpx.ClientIPSource
	StorefrontURL  func(handle string) string
}

type Service struct {
	cfg      Config
	tdb      *db.TenantDB
	platform *pgxpool.Pool
	features *features.Service
	notify   *notify.Service
	orders   *orders.Service
	account  *account.Service
	stores   *tenancy.Resolver
	keyring  crypto.Keyring
	jobs     *jobs.Client
	events   outbox.Emitter
	limiter  *ratelimit.Limiter
	log      *slog.Logger
	now      func() time.Time
}

func NewService(cfg Config, tdb *db.TenantDB, platform *pgxpool.Pool, feat *features.Service, n *notify.Service, ord *orders.Service,
	acct *account.Service, stores *tenancy.Resolver, kr crypto.Keyring, jc *jobs.Client, limiter *ratelimit.Limiter, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, platform: platform, features: feat, notify: n, orders: ord, account: acct, stores: stores, keyring: kr,
		jobs: jc, events: outbox.Emitter{Jobs: jc}, limiter: limiter, log: log, now: time.Now}
	if acct != nil {
		acct.AddOrderPanel(s.orderPanel)
	}
	return s
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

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

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+field, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// on reports whether the store may use gift cards (plan and switch).
func (s *Service) on(ctx context.Context, tx db.TenantTx) bool {
	if s.features == nil {
		return true
	}
	set, err := s.features.Enabled(ctx, tx)
	return err == nil && set.On(features.GiftCards)
}

// ---------- codes ----------

// NewCode makes a random 16-character code.
func NewCode() string {
	var b strings.Builder
	max := big.NewInt(int64(len(alphabet)))
	for range codeLen {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err) // the system's randomness failed
		}
		b.WriteByte(alphabet[n.Int64()])
	}
	return b.String()
}

// normalize uppercases and drops spaces and dashes; "" when it can't be a code.
func normalize(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		switch {
		case r == ' ' || r == '-':
			continue
		case strings.ContainsRune(alphabet, r):
			b.WriteRune(r)
		default:
			return ""
		}
	}
	if b.Len() != codeLen {
		return ""
	}
	return b.String()
}

// customCode accepts a merchant's own code: 8 to 20 letters and digits.
func customCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		switch {
		case r == ' ' || r == '-':
		case (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		default:
			return ""
		}
	}
	if b.Len() < 8 || b.Len() > 20 {
		return ""
	}
	return b.String()
}

func hashCode(code string) []byte {
	h := sha256.Sum256([]byte(code))
	return h[:]
}

// Format groups a code in fours for people (ABCD EFGH JKLM NPQR).
func Format(code string) string {
	var parts []string
	for i := 0; i < len(code); i += 4 {
		parts = append(parts, code[i:min(i+4, len(code))])
	}
	return strings.Join(parts, " ")
}

func display(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return currency + " " + m.Decimal()
}

// ---------- checkout (checkout.GiftCards) ----------

var _ checkout.GiftCards = (*Service)(nil)

type cardState struct {
	ID        uuid.UUID
	Last4     string
	Balance   int64
	Currency  string
	Disabled  bool
	ExpiresOn *time.Time
}

func (c cardState) expired(now time.Time) bool {
	return c.ExpiresOn != nil && now.After(c.ExpiresOn.Add(24*time.Hour))
}

// Find resolves a code typed at checkout.
func (s *Service) Find(ctx context.Context, tx db.TenantTx, code, currency string) (*checkout.AppliedGiftCard, error) {
	n := normalize(code)
	if n == "" {
		n = customCode(code)
	}
	if n == "" || !s.on(ctx, tx) {
		return nil, nil
	}
	var c cardState
	err := tx.QueryRow(ctx, `SELECT id, last4, balance, currency, disabled_at IS NOT NULL, expires_on FROM gift_cards WHERE code_hash = $1`, hashCode(n)).
		Scan(&c.ID, &c.Last4, &c.Balance, &c.Currency, &c.Disabled, &c.ExpiresOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch {
	case c.Disabled:
		return nil, fieldErr("add_code", "gift_card_disabled", "This gift card is disabled.")
	case c.expired(s.now()):
		return nil, fieldErr("add_code", "gift_card_expired", "This gift card has expired.")
	case c.Balance <= 0:
		return nil, fieldErr("add_code", "gift_card_empty", "This gift card has no balance left.")
	case !strings.EqualFold(c.Currency, currency):
		return nil, fieldErr("add_code", "gift_card_currency", fmt.Sprintf("This gift card is in %s and can't pay in %s.", c.Currency, currency))
	}
	return &checkout.AppliedGiftCard{ID: c.ID, Last4: c.Last4}, nil
}

// Balances: what each card can pay now.
func (s *Service) Balances(ctx context.Context, tx db.TenantTx, idList []uuid.UUID) (map[uuid.UUID]int64, error) {
	out := map[uuid.UUID]int64{}
	if !s.on(ctx, tx) {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, last4, balance, currency, disabled_at IS NOT NULL, expires_on FROM gift_cards WHERE id = ANY($1)`, idList)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c cardState
		if err := rows.Scan(&c.ID, &c.Last4, &c.Balance, &c.Currency, &c.Disabled, &c.ExpiresOn); err != nil {
			return nil, err
		}
		if !c.Disabled && !c.expired(s.now()) {
			out[c.ID] = c.Balance
		}
	}
	return out, rows.Err()
}

// Hold debits the cards for a checkout being paid.
func (s *Service) Hold(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID, cards []checkout.GiftCardPayment) error {
	for _, p := range cards {
		var c cardState
		err := tx.QueryRow(ctx, `SELECT id, last4, balance, currency, disabled_at IS NOT NULL, expires_on FROM gift_cards WHERE id = $1 FOR UPDATE`, p.ID).
			Scan(&c.ID, &c.Last4, &c.Balance, &c.Currency, &c.Disabled, &c.ExpiresOn)
		if errors.Is(err, pgx.ErrNoRows) {
			return errChanged
		}
		if err != nil {
			return err
		}
		if c.Disabled || c.expired(s.now()) || c.Balance < p.Amount {
			return errChanged
		}
		if err := s.move(ctx, tx, c.ID, "debit", -p.Amount, &checkoutID, nil, "Checkout payment", "checkout"); err != nil {
			return err
		}
	}
	return nil
}

// Release gives back what a checkout held (its payment failed).
func (s *Service) Release(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT gift_card_id, sum(amount) FROM gift_card_transactions WHERE checkout_id = $1 AND order_id IS NULL
		GROUP BY gift_card_id HAVING sum(amount) < 0`, checkoutID)
	if err != nil {
		return err
	}
	type held struct {
		id  uuid.UUID
		amt int64
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (held, error) {
		var h held
		return h, r.Scan(&h.id, &h.amt)
	})
	if err != nil {
		return err
	}
	for _, h := range list {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM gift_cards WHERE id = $1 FOR UPDATE`, h.id); err != nil {
			return err
		}
		if err := s.move(ctx, tx, h.id, "credit", -h.amt, &checkoutID, nil, "The checkout payment didn't go through", "checkout"); err != nil {
			return err
		}
	}
	return nil
}

// Attach links a checkout's debits to its order and records them in the
// order's payments.
func (s *Service) Attach(ctx context.Context, tx db.TenantTx, checkoutID, orderID uuid.UUID, currency string) error {
	if _, err := tx.Exec(ctx, `UPDATE gift_card_transactions SET order_id = $2 WHERE checkout_id = $1 AND order_id IS NULL`, checkoutID, orderID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT t.gift_card_id, g.last4, -sum(t.amount) FROM gift_card_transactions t
		JOIN gift_cards g ON g.store_id = t.store_id AND g.id = t.gift_card_id
		WHERE t.checkout_id = $1 GROUP BY t.gift_card_id, g.last4 HAVING sum(t.amount) < 0`, checkoutID)
	if err != nil {
		return err
	}
	type paid struct {
		id    uuid.UUID
		last4 string
		amt   int64
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (paid, error) {
		var p paid
		return p, r.Scan(&p.id, &p.last4, &p.amt)
	})
	if err != nil {
		return err
	}
	for _, p := range list {
		txnID := ids.New()
		tag, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
			gateway_ref, actor, idempotency_key) VALUES ($1, $2, $3, 'sale', 'success', 'gift_card', 'gift_card', $4, $5, $6, 'checkout', $7)
			ON CONFLICT (store_id, idempotency_key) DO NOTHING`, tx.StoreID(), txnID, orderID, p.amt, currency, "•••• "+p.last4,
			"gift_card:"+checkoutID.String()+":"+p.id.String())
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			if err := s.events.Emit(ctx, tx, "order_transaction.created", outbox.Resource{Type: "order", ID: orderID.String()},
				map[string]any{"transaction_id": txnID}); err != nil {
				return err
			}
		}
	}
	return nil
}

// move changes a locked card's balance and writes the ledger row.
func (s *Service) move(ctx context.Context, tx db.TenantTx, id uuid.UUID, kind string, amount int64, checkoutID, orderID *uuid.UUID,
	note, actor string) error {
	var after int64
	if err := tx.QueryRow(ctx, `UPDATE gift_cards SET balance = balance + $2 WHERE id = $1 RETURNING balance`, id, amount).Scan(&after); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO gift_card_transactions (store_id, id, gift_card_id, kind, amount, balance_after, checkout_id, order_id, note, actor)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, tx.StoreID(), ids.New(), id, kind, amount, after, checkoutID, orderID, note, actor)
	return err
}

// ---------- buyer-facing templates ----------

type view struct {
	Lang string
	Data any
}

func (v view) T(key string, args ...any) string {
	pairs := make([]string, 0, len(args))
	for _, a := range args {
		pairs = append(pairs, fmt.Sprint(a))
	}
	return msgs.T(v.Lang, key, pairs...)
}

var tmpl = template.Must(template.New("giftcards").ParseFS(templatesFS, "templates/*.html"))

func renderHTML(name string, v view) template.HTML {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		slog.Default().Error("giftcards template", "name", name, "error", err)
		return ""
	}
	return template.HTML(b.String()) //nolint:gosec // html/template output
}

// system acts for the platform (jobs that fulfil gift card lines).
func system(ctx context.Context) context.Context {
	return authz.WithEffective(ctx, authz.Effective{StoreID: current(ctx).ID, Kind: "system", ActorName: "Sooquna",
		Permissions: []authz.Permission{authz.OrdersView, authz.OrdersFulfill, authz.OrdersViewAll}})
}

// PayAtPOS charges amount to a card for a sale at the till (specs-v2/39):
// the balance is checked under a row lock and the debit is written in the
// sale's transaction. It returns the card's last 4 digits for the receipt.
func (s *Service) PayAtPOS(ctx context.Context, tx db.TenantTx, code string, amount int64, orderID uuid.UUID, currency, actor string) (string, error) {
	if amount <= 0 {
		return "", fieldErr("gift_card", "invalid", "Enter an amount to charge to the gift card.")
	}
	card, err := s.Find(ctx, tx, code, currency)
	if err != nil {
		return "", err
	}
	if card == nil {
		return "", fieldErr("gift_card", "not_found", "That gift card wasn't found.")
	}
	var balance int64
	if err := tx.QueryRow(ctx, `SELECT balance FROM gift_cards WHERE id = $1 FOR UPDATE`, card.ID).Scan(&balance); err != nil {
		return "", err
	}
	if balance < amount {
		return "", fieldErr("gift_card", "insufficient", fmt.Sprintf("This gift card has %s left.", display(balance, currency)))
	}
	if err := s.move(ctx, tx, card.ID, "debit", -amount, nil, &orderID, "In-store sale", actor); err != nil {
		return "", err
	}
	return card.Last4, nil
}

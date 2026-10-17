package giftcards

// Issuing: one card per gift card unit once its order is paid (Shopify
// fulfils those lines then), cards staff issue, and refunds as a gift card.
// The code goes out by email at once, or on the date the buyer picked; it
// is kept encrypted only until then.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

// newCard is a card to create.
type newCard struct {
	Value          int64
	Currency       string
	Code           string // "" makes one
	CustomerID     *uuid.UUID
	RecipientEmail string
	RecipientName  string
	Message        string
	SendAt         *time.Time
	ExpiresOn      *time.Time
	NoExpiry       bool // skip the store's default expiry
	Source         string
	OrderID        *uuid.UUID
	OrderLineID    *uuid.UUID
	LineUnit       *int
	Note           string
	Actor          string
	// email: who gets the code now (or at SendAt); "" sends nothing.
	DeliverTo string
	Sender    string
	Locale    string
}

// create inserts a card (nil id when this order line unit has one already).
func (s *Service) create(ctx context.Context, tx db.TenantTx, n newCard) (*uuid.UUID, string, error) {
	code := n.Code
	if code == "" {
		code = NewCode()
	}
	if n.ExpiresOn == nil && !n.NoExpiry {
		if months := s.expiryMonths(ctx, tx); months > 0 {
			t := s.now().AddDate(0, months, 0)
			n.ExpiresOn = &t
		}
	}
	var codeEnc []byte
	id := ids.New()
	if n.DeliverTo != "" && n.SendAt != nil && n.SendAt.After(s.now()) && s.keyring != nil {
		enc, err := s.keyring.Encrypt([]byte(code), id[:])
		if err != nil {
			return nil, "", err
		}
		codeEnc = enc
	}
	var email *string
	if n.RecipientEmail != "" {
		email = &n.RecipientEmail
	}
	var expires *string
	if n.ExpiresOn != nil {
		d := n.ExpiresOn.Format("2006-01-02")
		expires = &d
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gift_cards (store_id, id, code_hash, last4, code_enc, initial_value, balance, currency, expires_on, customer_id,
		recipient_email, recipient_name, message, send_at, source, order_id, order_line_id, line_unit, note, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		ON CONFLICT DO NOTHING`, tx.StoreID(), id, hashCode(code), code[len(code)-4:], codeEnc, n.Value, n.Currency, expires, n.CustomerID,
		email, n.RecipientName, n.Message, n.SendAt, n.Source, n.OrderID, n.OrderLineID, n.LineUnit, n.Note, n.Actor)
	if err != nil {
		return nil, "", err
	}
	if tag.RowsAffected() == 0 {
		if n.OrderLineID != nil {
			return nil, "", nil // issued before (event redelivered)
		}
		return nil, "", errCodeExists
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gift_card_transactions (store_id, id, gift_card_id, kind, amount, balance_after, order_id, note, actor)
		VALUES ($1, $2, $3, 'issue', $4, $4, $5, $6, $7)`, tx.StoreID(), ids.New(), id, n.Value, n.OrderID, issueNote(n.Source), n.Actor); err != nil {
		return nil, "", err
	}
	if n.DeliverTo != "" && (n.SendAt == nil || !n.SendAt.After(s.now())) {
		if err := s.deliver(ctx, tx, id, code, n.DeliverTo, n.Locale, n.Sender); err != nil {
			return nil, "", err
		}
	}
	return &id, code, s.events.Emit(ctx, tx, "gift_card.created", outbox.Resource{Type: "gift_card", ID: id.String()}, nil)
}

func issueNote(source string) string {
	switch source {
	case "purchase":
		return "Bought"
	case "refund":
		return "Issued as a refund"
	}
	return "Issued"
}

func (s *Service) expiryMonths(ctx context.Context, tx db.TenantTx) int {
	if s.features == nil {
		return 0
	}
	set, err := s.features.Enabled(ctx, tx)
	if err != nil {
		return 0
	}
	return int(set.Int(features.GiftCards, "expiry_months"))
}

// deliver emails the code and marks the card sent.
func (s *Service) deliver(ctx context.Context, tx db.TenantTx, id uuid.UUID, code, to, locale, sender string) error {
	var value int64
	var currency, name, message string
	var expires *time.Time
	if err := tx.QueryRow(ctx, `SELECT initial_value, currency, recipient_name, message, expires_on FROM gift_cards WHERE id = $1`, id).
		Scan(&value, &currency, &name, &message, &expires); err != nil {
		return err
	}
	loc := i18n.Negotiate(locale, "")
	vars := map[string]string{"code": Format(code), "value": display(value, currency), "sender": sender, "message": "", "expires_note": ""}
	if expires != nil {
		vars["expires_note"] = notify.Messages.T(loc, "gift_card.expires", "date", expires.Format("2006-01-02"))
	}
	if message != "" {
		vars["message"] = notify.Messages.T(loc, "gift_card.message", "message", message)
	}
	typ := "gift_card_created"
	if sender != "" {
		typ = "gift_card_received"
	}
	if err := s.notify.Send(ctx, tx, notify.Email{Type: typ, To: to, Name: name, Locale: locale, EventID: "gift_card:" + id.String(),
		RelatedType: "gift_card", RelatedID: id.String(), Vars: vars, Link: s.storefront(ctx) + "/gift_cards/check"}); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE gift_cards SET sent_at = now(), code_enc = NULL WHERE id = $1`, id)
	return err
}

// ---------- bought gift cards ----------

// Subscribe issues cards for paid orders (worker).
func (s *Service) Subscribe(bus *outbox.Bus) {
	handle := func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a resource id we handle
		}
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err // sample data has no outside effects (specs 32)
		}
		ctx, err = s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.issueForOrder(ctx, tx, id)
	}
	bus.Subscribe("giftcards.order_created", "order.created", handle)
	bus.Subscribe("giftcards.order_paid", "order.paid", handle)
	bus.Subscribe("giftcards.order_updated", "order.updated", handle)
}

type giftLine struct {
	ID         uuid.UUID
	Quantity   int
	Refunded   int
	Price      int64
	Discount   int64
	Properties map[string]string
}

// prop reads a line item property by the names themes use.
func prop(p map[string]string, names ...string) string {
	for k, v := range p {
		for _, n := range names {
			if strings.EqualFold(strings.TrimPrefix(k, "_"), n) {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// issueForOrder issues a card per gift card unit once the order is paid.
func (s *Service) issueForOrder(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	var status, state, currency, email, locale, buyer string
	var customerID *uuid.UUID
	err := tx.QueryRow(ctx, `SELECT financial_status::text, state::text, currency, coalesce(email, ''), locale, customer_id,
		trim(coalesce(billing_address->>'first_name', '') || ' ' || coalesce(billing_address->>'last_name', ''))
		FROM orders WHERE id = $1`, orderID).Scan(&status, &state, &currency, &email, &locale, &customerID, &buyer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state == "cancelled" || (status != "paid" && status != "partially_refunded") {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id, quantity, refunded_quantity, price, total_discount, properties FROM order_lines
		WHERE order_id = $1 AND gift_card ORDER BY position`, orderID)
	if err != nil {
		return err
	}
	lines, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (giftLine, error) {
		var l giftLine
		var props []byte
		err := r.Scan(&l.ID, &l.Quantity, &l.Refunded, &l.Price, &l.Discount, &props)
		_ = json.Unmarshal(props, &l.Properties)
		return l, err
	})
	if err != nil || len(lines) == 0 {
		return err
	}
	issued := false
	for _, l := range lines {
		value := (l.Price*int64(l.Quantity) - l.Discount) / int64(l.Quantity) // what the buyer paid per card
		if value <= 0 {
			continue
		}
		recipient := strings.ToLower(prop(l.Properties, "Recipient email", "recipient_email", "recipient"))
		if !strings.Contains(recipient, "@") {
			recipient = ""
		}
		name := prop(l.Properties, "Recipient name", "recipient_name")
		message := prop(l.Properties, "Message", "gift_message")
		if len([]rune(message)) > 1000 {
			message = string([]rune(message)[:1000])
		}
		sendAt := s.sendDate(ctx, prop(l.Properties, "Send on", "send_on"))
		for unit := range l.Quantity - l.Refunded {
			u, lid, oid := unit, l.ID, orderID
			n := newCard{Value: value, Currency: currency, CustomerID: customerID, RecipientEmail: recipient, RecipientName: name, Message: message,
				Source: "purchase", OrderID: &oid, OrderLineID: &lid, LineUnit: &u, Actor: "checkout", Locale: locale, DeliverTo: email}
			if recipient != "" && recipient != strings.ToLower(email) {
				n.DeliverTo, n.Sender, n.SendAt = recipient, firstNonEmpty(buyer, email), sendAt
			}
			id, _, err := s.create(ctx, tx, n)
			if err != nil {
				return err
			}
			issued = issued || id != nil
		}
	}
	if issued {
		_, err := jobs.InsertForStore(ctx, s.jobs, tx, FulfilArgs{Store: jobs.Store{ID: tx.StoreID()}, OrderID: orderID}, nil)
		return err
	}
	return nil
}

// sendDate reads a "Send on" date (YYYY-MM-DD): 9:00 that day in the store's zone.
func (s *Service) sendDate(ctx context.Context, v string) *time.Time {
	if v == "" {
		return nil
	}
	loc, err := time.LoadLocation(current(ctx).Timezone)
	if err != nil {
		loc = time.UTC
	}
	d, err := time.ParseInLocation("2006-01-02", v, loc)
	if err != nil {
		return nil
	}
	t := d.Add(9 * time.Hour)
	if t.Before(s.now()) || t.After(s.now().AddDate(1, 0, 0)) {
		return nil
	}
	return &t
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// FulfilArgs fulfils an order's gift card lines once their cards exist.
type FulfilArgs struct {
	jobs.Store
	OrderID uuid.UUID `json:"order_id"`
}

func (FulfilArgs) Kind() string { return "giftcards.fulfil" }

type FulfilWorker struct {
	river.WorkerDefaults[FulfilArgs]
	GiftCards *Service
}

func (w *FulfilWorker) Work(ctx context.Context, j *river.Job[FulfilArgs]) error {
	s := w.GiftCards
	ctx, err := s.forStore(ctx, j.Args.ID)
	if err != nil {
		return err
	}
	return s.fulfil(system(ctx), j.Args.OrderID)
}

func (s *Service) fulfil(ctx context.Context, orderID uuid.UUID) error {
	o, err := s.orders.Get(ctx, orderID)
	if err != nil {
		return err
	}
	gift := map[uuid.UUID]bool{}
	for _, l := range o.Lines {
		if l.GiftCard {
			gift[l.ID] = true
		}
	}
	for _, f := range o.FulfillmentOrders {
		if f.Status != "open" && f.Status != "in_progress" {
			continue
		}
		var lines []orders.FulfilLine
		for _, l := range f.Lines {
			if gift[l.LineID] && l.Remaining > 0 {
				lines = append(lines, orders.FulfilLine{LineID: l.LineID, Quantity: l.Remaining})
			}
		}
		if len(lines) == 0 {
			continue
		}
		if _, err := s.orders.Fulfil(ctx, orderID, orders.FulfilInput{FulfillmentOrderID: f.ID, Lines: lines}); err != nil &&
			!errors.Is(err, orders.ErrNothingToFulfil) {
			return err
		}
	}
	return nil
}

// ---------- scheduled delivery ----------

type SendArgs struct{}

func (SendArgs) Kind() string { return "giftcards.send_due" }

type SendWorker struct {
	river.WorkerDefaults[SendArgs]
	GiftCards *Service
	Pool      *pgxpool.Pool
}

func (w *SendWorker) Work(ctx context.Context, _ *river.Job[SendArgs]) error {
	s := w.GiftCards
	rows, err := w.Pool.Query(ctx, `SELECT store_id, id FROM gift_cards WHERE sent_at IS NULL AND send_at <= now() AND code_enc IS NOT NULL LIMIT 500`)
	if err != nil {
		return err
	}
	type due struct{ store, id uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.store, &d.id)
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		if err := s.sendDue(ctx, d.store, d.id); err != nil {
			s.log.WarnContext(ctx, "gift card delivery", slog.String("store", d.store.String()), slog.Any("error", err))
		}
	}
	return nil
}

func (s *Service) sendDue(ctx context.Context, storeID, id uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var enc []byte
		var to, buyer, buyerEmail, locale string
		err := tx.QueryRow(ctx, `SELECT g.code_enc, coalesce(g.recipient_email::text, ''), coalesce(trim(coalesce(o.billing_address->>'first_name', '') || ' ' ||
			coalesce(o.billing_address->>'last_name', '')), ''), coalesce(o.email, ''), coalesce(o.locale, '')
			FROM gift_cards g LEFT JOIN orders o ON o.store_id = g.store_id AND o.id = g.order_id
			WHERE g.id = $1 AND g.sent_at IS NULL AND g.code_enc IS NOT NULL FOR UPDATE OF g`, id).Scan(&enc, &to, &buyer, &buyerEmail, &locale)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		code, err := s.keyring.Decrypt(enc, id[:])
		if err != nil {
			return err
		}
		if to == "" {
			to = buyerEmail
		}
		return s.deliver(ctx, tx, id, string(code), to, locale, firstNonEmpty(buyer, buyerEmail))
	})
}

// SendJob delivers scheduled gift cards (every 15 minutes).
func SendJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(15*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SendArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// ---------- refunds (orders.GiftCardRefunds) ----------

var _ orders.GiftCardRefunds = (*Service)(nil)

// RefundToCards gives back to the cards that paid the order, up to what
// they paid and haven't had back.
func (s *Service) RefundToCards(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, amount int64, currency, actor string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT t.gift_card_id, g.last4, -sum(t.amount) FROM gift_card_transactions t
		JOIN gift_cards g ON g.store_id = t.store_id AND g.id = t.gift_card_id
		WHERE t.order_id = $1 AND t.kind IN ('debit', 'credit') GROUP BY t.gift_card_id, g.last4, g.created_at HAVING sum(t.amount) < 0
		ORDER BY g.created_at`, orderID)
	if err != nil {
		return 0, err
	}
	type paid struct {
		id    uuid.UUID
		last4 string
		net   int64
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (paid, error) {
		var p paid
		return p, r.Scan(&p.id, &p.last4, &p.net)
	})
	if err != nil {
		return 0, err
	}
	var done int64
	for _, p := range list {
		if done >= amount {
			break
		}
		back := min(p.net, amount-done)
		if _, err := tx.Exec(ctx, `SELECT 1 FROM gift_cards WHERE id = $1 FOR UPDATE`, p.id); err != nil {
			return 0, err
		}
		oid := orderID
		if err := s.move(ctx, tx, p.id, "credit", back, nil, &oid, "Refund", actor); err != nil {
			return 0, err
		}
		txnID := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
			gateway_ref, actor) VALUES ($1, $2, $3, 'refund', 'success', 'gift_card', 'gift_card', $4, $5, $6, $7)`,
			tx.StoreID(), txnID, orderID, back, currency, "•••• "+p.last4, actor); err != nil {
			return 0, err
		}
		if err := s.events.Emit(ctx, tx, "order_transaction.created", outbox.Resource{Type: "order", ID: orderID.String()},
			map[string]any{"transaction_id": txnID}); err != nil {
			return 0, err
		}
		done += back
	}
	return done, nil
}

// IssueRefundCard refunds an amount as a new gift card for the buyer.
func (s *Service) IssueRefundCard(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, amount int64, currency, actor string) (string, error) {
	var email, locale string
	var customerID *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT coalesce(email, ''), locale, customer_id FROM orders WHERE id = $1`, orderID).Scan(&email, &locale, &customerID); err != nil {
		return "", err
	}
	oid := orderID
	id, code, err := s.create(ctx, tx, newCard{Value: amount, Currency: currency, CustomerID: customerID, Source: "refund", OrderID: &oid,
		Actor: actor, Locale: locale, DeliverTo: email, Note: "Refund"})
	if err != nil {
		return "", err
	}
	txnID := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
		gateway_ref, actor) VALUES ($1, $2, $3, 'refund', 'success', 'gift_card', 'gift_card', $4, $5, $6, $7)`,
		tx.StoreID(), txnID, orderID, amount, currency, "•••• "+code[len(code)-4:], actor); err != nil {
		return "", err
	}
	if err := s.events.Emit(ctx, tx, "order_transaction.created", outbox.Resource{Type: "order", ID: orderID.String()},
		map[string]any{"transaction_id": txnID}); err != nil {
		return "", err
	}
	_ = id
	return code[len(code)-4:], nil
}

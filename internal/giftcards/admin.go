package giftcards

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/money"
)

type GiftCard struct {
	ID             uuid.UUID     `json:"id"`
	Last4          string        `json:"last4"`
	InitialValue   int64         `json:"initial_value"`
	Balance        int64         `json:"balance"`
	Currency       string        `json:"currency"`
	Status         string        `json:"status"` // active | disabled | expired | used
	ExpiresOn      *string       `json:"expires_on"`
	CustomerID     *uuid.UUID    `json:"customer_id"`
	CustomerName   string        `json:"customer_name,omitempty"`
	CustomerEmail  string        `json:"customer_email,omitempty"`
	RecipientEmail string        `json:"recipient_email"`
	RecipientName  string        `json:"recipient_name"`
	Message        string        `json:"message"`
	SendAt         *time.Time    `json:"send_at"`
	SentAt         *time.Time    `json:"sent_at"`
	Source         string        `json:"source"`
	OrderID        *uuid.UUID    `json:"order_id"`
	OrderName      string        `json:"order_name,omitempty"`
	Note           string        `json:"note"`
	CreatedBy      string        `json:"created_by"`
	CreatedAt      time.Time     `json:"created_at"`
	DisabledAt     *time.Time    `json:"disabled_at"`
	Version        int           `json:"version"`
	Transactions   []Transaction `json:"transactions,omitempty"`
	// Code is set only in the response that issued the card.
	Code string `json:"code,omitempty"`
}

type Transaction struct {
	ID           uuid.UUID  `json:"id"`
	Kind         string     `json:"kind"`
	Amount       int64      `json:"amount"`
	BalanceAfter int64      `json:"balance_after"`
	OrderID      *uuid.UUID `json:"order_id"`
	OrderName    string     `json:"order_name,omitempty"`
	Note         string     `json:"note"`
	Actor        string     `json:"actor"`
	CreatedAt    time.Time  `json:"created_at"`
}

const cardCols = `g.id, g.last4, g.initial_value, g.balance, g.currency, g.disabled_at, to_char(g.expires_on, 'YYYY-MM-DD'), g.customer_id,
	coalesce(trim(c.first_name || ' ' || c.last_name), ''), coalesce(c.email::text, ''), coalesce(g.recipient_email::text, ''), g.recipient_name,
	g.message, g.send_at, g.sent_at, g.source, g.order_id, coalesce(o.name, ''), g.note, g.created_by, g.created_at, g.version`

const cardFrom = ` FROM gift_cards g LEFT JOIN customers c ON c.store_id = g.store_id AND c.id = g.customer_id
	LEFT JOIN orders o ON o.store_id = g.store_id AND o.id = g.order_id`

func scanCard(r pgx.CollectableRow) (GiftCard, error) {
	var g GiftCard
	err := r.Scan(&g.ID, &g.Last4, &g.InitialValue, &g.Balance, &g.Currency, &g.DisabledAt, &g.ExpiresOn, &g.CustomerID, &g.CustomerName,
		&g.CustomerEmail, &g.RecipientEmail, &g.RecipientName, &g.Message, &g.SendAt, &g.SentAt, &g.Source, &g.OrderID, &g.OrderName, &g.Note,
		&g.CreatedBy, &g.CreatedAt, &g.Version)
	switch {
	case g.DisabledAt != nil:
		g.Status = "disabled"
	case g.ExpiresOn != nil && *g.ExpiresOn < time.Now().Format("2006-01-02"):
		g.Status = "expired"
	case g.Balance == 0:
		g.Status = "used"
	default:
		g.Status = "active"
	}
	return g, err
}

type ListFilter struct {
	Query  string
	Status string // active | disabled | expired | used
	After  string
	Limit  int
}

func (s *Service) List(ctx context.Context, f ListFilter) ([]GiftCard, string, error) {
	if err := authz.Require(ctx, authz.GiftCardsView); err != nil {
		return nil, "", err
	}
	limit := min(max(f.Limit, 1), 100)
	where := []string{"true"}
	args := []any{limit + 1}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	switch f.Status {
	case "active":
		where = append(where, "g.disabled_at IS NULL AND g.balance > 0 AND (g.expires_on IS NULL OR g.expires_on >= current_date)")
	case "disabled":
		where = append(where, "g.disabled_at IS NOT NULL")
	case "expired":
		where = append(where, "g.disabled_at IS NULL AND g.expires_on < current_date")
	case "used":
		where = append(where, "g.balance = 0")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		p := arg("%" + strings.ToLower(q) + "%")
		cond := "(lower(c.first_name || ' ' || c.last_name) LIKE " + p + " OR lower(c.email::text) LIKE " + p + " OR lower(g.recipient_email::text) LIKE " + p +
			" OR lower(o.name) LIKE " + p
		if n := strings.ToUpper(strings.ReplaceAll(q, " ", "")); len(n) == 4 {
			cond += " OR g.last4 = " + arg(n)
		}
		where = append(where, cond+")")
	}
	if f.After != "" {
		if t, id, ok := strings.Cut(f.After, "_"); ok {
			if ts, err := time.Parse(time.RFC3339Nano, t); err == nil {
				if uid, err := uuid.Parse(id); err == nil {
					where = append(where, "(g.created_at, g.id) < ("+arg(ts)+", "+arg(uid)+")")
				}
			}
		}
	}
	var out []GiftCard
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+cardCols+cardFrom+` WHERE `+strings.Join(where, " AND ")+` ORDER BY g.created_at DESC, g.id DESC LIMIT $1`, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanCard)
		return err
	})
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = last.CreatedAt.Format(time.RFC3339Nano) + "_" + last.ID.String()
	}
	if out == nil {
		out = []GiftCard{}
	}
	return out, next, err
}

func (s *Service) getIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (GiftCard, error) {
	q := `SELECT ` + cardCols + cardFrom + ` WHERE g.id = $1`
	if lock {
		q += ` FOR UPDATE OF g`
	}
	rows, err := tx.Query(ctx, q, id)
	if err != nil {
		return GiftCard{}, err
	}
	g, err := pgx.CollectExactlyOneRow(rows, scanCard)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, ErrNotFound
	}
	if err != nil {
		return g, err
	}
	rows, err = tx.Query(ctx, `SELECT t.id, t.kind, t.amount, t.balance_after, t.order_id, coalesce(o.name, ''), t.note, t.actor, t.created_at
		FROM gift_card_transactions t LEFT JOIN orders o ON o.store_id = t.store_id AND o.id = t.order_id
		WHERE t.gift_card_id = $1 ORDER BY t.created_at DESC, t.id DESC LIMIT 200`, id)
	if err != nil {
		return g, err
	}
	g.Transactions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) {
		var t Transaction
		return t, r.Scan(&t.ID, &t.Kind, &t.Amount, &t.BalanceAfter, &t.OrderID, &t.OrderName, &t.Note, &t.Actor, &t.CreatedAt)
	})
	return g, err
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (GiftCard, error) {
	if err := authz.Require(ctx, authz.GiftCardsView); err != nil {
		return GiftCard{}, err
	}
	var g GiftCard
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		g, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return g, err
}

type IssueInput struct {
	Value          string     `json:"value"` // decimal, store currency
	Code           string     `json:"code"`  // optional own code
	CustomerID     *uuid.UUID `json:"customer_id"`
	RecipientEmail string     `json:"recipient_email"`
	RecipientName  string     `json:"recipient_name"`
	Message        string     `json:"message"`
	ExpiresOn      string     `json:"expires_on"` // YYYY-MM-DD, "" uses the store default
	NoExpiry       bool       `json:"no_expiry"`
	Note           string     `json:"note"`
	Notify         bool       `json:"notify"` // email the code to the recipient (else the customer)
}

func actorName(ctx context.Context) string {
	if a := audit.ActorFrom(ctx); a.Name != "" {
		return a.Name
	}
	return "Staff"
}

// Issue creates a card by hand (staff), returning its code once.
func (s *Service) Issue(ctx context.Context, in IssueInput) (GiftCard, error) {
	if err := authz.Require(ctx, authz.GiftCardsIssue); err != nil {
		return GiftCard{}, err
	}
	sc := current(ctx)
	m, err := money.Parse(strings.TrimSpace(in.Value), sc.Currency)
	if err != nil || m.Amount <= 0 {
		return GiftCard{}, fieldErr("value", "invalid", "Enter an amount like 100.00.")
	}
	if m.Amount > 100_000_000 {
		return GiftCard{}, fieldErr("value", "too_large", "That amount is too large for a gift card.")
	}
	code := ""
	if c := strings.TrimSpace(in.Code); c != "" {
		if code = customCode(c); code == "" {
			return GiftCard{}, fieldErr("code", "invalid", "Use 8 to 20 letters and numbers.")
		}
	}
	in.RecipientEmail = strings.ToLower(strings.TrimSpace(in.RecipientEmail))
	if in.RecipientEmail != "" && !strings.Contains(in.RecipientEmail, "@") {
		return GiftCard{}, fieldErr("recipient_email", "invalid", "Enter a valid email.")
	}
	if utf8.RuneCountInString(in.Message) > 1000 || utf8.RuneCountInString(in.Note) > 1000 || utf8.RuneCountInString(in.RecipientName) > 255 {
		return GiftCard{}, fieldErr("message", "too_long", "Keep it under 1,000 characters.")
	}
	var expires *time.Time
	if in.ExpiresOn != "" {
		t, err := time.Parse("2006-01-02", in.ExpiresOn)
		if err != nil || t.Before(s.now().Truncate(24*time.Hour)) {
			return GiftCard{}, fieldErr("expires_on", "invalid", "Choose a date in the future.")
		}
		expires = &t
	}
	var g GiftCard
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if !s.on(ctx, tx) {
			return ErrOff
		}
		deliverTo, locale := in.RecipientEmail, sc.PrimaryLocale
		if in.CustomerID != nil {
			var email, cl string
			err := tx.QueryRow(ctx, `SELECT coalesce(email::text, ''), locale FROM customers WHERE id = $1 AND deleted_at IS NULL`, *in.CustomerID).Scan(&email, &cl)
			if errors.Is(err, pgx.ErrNoRows) {
				return fieldErr("customer_id", "invalid", "Choose a customer.")
			}
			if err != nil {
				return err
			}
			if deliverTo == "" {
				deliverTo = email
			}
			if cl != "" {
				locale = cl
			}
		}
		if !in.Notify {
			deliverTo = ""
		}
		n := newCard{Value: m.Amount, Currency: sc.Currency, Code: code, CustomerID: in.CustomerID, RecipientEmail: in.RecipientEmail,
			RecipientName: strings.TrimSpace(in.RecipientName), Message: strings.TrimSpace(in.Message), ExpiresOn: expires, NoExpiry: in.NoExpiry,
			Source: "manual", Note: strings.TrimSpace(in.Note), Actor: actorName(ctx), DeliverTo: deliverTo, Locale: locale}
		idp, issued, err := s.create(ctx, tx, n)
		if err != nil {
			return err
		}
		id := *idp
		if err := audit.Write(ctx, tx, audit.Entry{Action: "gift_card.issued", ResourceType: "gift_card", ResourceID: id.String(),
			Metadata: map[string]any{"value": m.Amount, "currency": sc.Currency, "notified": deliverTo != ""}}); err != nil {
			return err
		}
		if g, err = s.getIn(ctx, tx, id, false); err != nil {
			return err
		}
		g.Code = Format(issued)
		return nil
	})
	return g, err
}

type UpdateInput struct {
	ExpiresOn  *string    `json:"expires_on"` // "" removes the expiry
	Note       *string    `json:"note"`
	CustomerID *uuid.UUID `json:"customer_id"`
	Version    int        `json:"version"`
}

func (s *Service) Update(ctx context.Context, id uuid.UUID, in UpdateInput) (GiftCard, error) {
	if err := authz.Require(ctx, authz.GiftCardsIssue); err != nil {
		return GiftCard{}, err
	}
	var g GiftCard
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.getIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrVersion
		}
		meta := map[string]any{}
		if in.ExpiresOn != nil {
			var v *string
			if *in.ExpiresOn != "" {
				if _, err := time.Parse("2006-01-02", *in.ExpiresOn); err != nil {
					return fieldErr("expires_on", "invalid", "Choose a date.")
				}
				v = in.ExpiresOn
			}
			if _, err := tx.Exec(ctx, `UPDATE gift_cards SET expires_on = $2::date WHERE id = $1`, id, v); err != nil {
				return err
			}
			meta["expires_on"] = v
		}
		if in.Note != nil {
			if utf8.RuneCountInString(*in.Note) > 1000 {
				return fieldErr("note", "too_long", "Keep the note under 1,000 characters.")
			}
			if _, err := tx.Exec(ctx, `UPDATE gift_cards SET note = $2 WHERE id = $1`, id, strings.TrimSpace(*in.Note)); err != nil {
				return err
			}
		}
		if in.CustomerID != nil {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1 AND deleted_at IS NULL)`, *in.CustomerID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return fieldErr("customer_id", "invalid", "Choose a customer.")
			}
			if _, err := tx.Exec(ctx, `UPDATE gift_cards SET customer_id = $2 WHERE id = $1`, id, *in.CustomerID); err != nil {
				return err
			}
			meta["customer_id"] = in.CustomerID
		}
		if _, err := tx.Exec(ctx, `UPDATE gift_cards SET version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "gift_card.updated", ResourceType: "gift_card", ResourceID: id.String(), Metadata: meta}); err != nil {
			return err
		}
		g, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return g, err
}

// SetDisabled deactivates or reactivates a card.
func (s *Service) SetDisabled(ctx context.Context, id uuid.UUID, disabled bool) (GiftCard, error) {
	if err := authz.Require(ctx, authz.GiftCardsDeactivate); err != nil {
		return GiftCard{}, err
	}
	var g GiftCard
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := s.getIn(ctx, tx, id, true); err != nil {
			return err
		}
		q := `UPDATE gift_cards SET disabled_at = NULL, version = version + 1 WHERE id = $1`
		action := "gift_card.enabled"
		if disabled {
			q = `UPDATE gift_cards SET disabled_at = coalesce(disabled_at, now()), version = version + 1 WHERE id = $1`
			action = "gift_card.disabled"
		}
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "gift_card", ResourceID: id.String()}); err != nil {
			return err
		}
		if err := s.events.Emit(ctx, tx, "gift_card.updated", outbox.Resource{Type: "gift_card", ID: id.String()}, nil); err != nil {
			return err
		}
		var err error
		g, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return g, err
}

type AdjustInput struct {
	Amount  string `json:"amount"` // signed decimal: +50.00 adds, -20.00 takes off
	Reason  string `json:"reason"`
	Version int    `json:"version"`
}

// Adjust changes a balance by hand, with a reason (audited).
func (s *Service) Adjust(ctx context.Context, id uuid.UUID, in AdjustInput) (GiftCard, error) {
	if err := authz.Require(ctx, authz.GiftCardsIssue); err != nil {
		return GiftCard{}, err
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" || utf8.RuneCountInString(in.Reason) > 500 {
		return GiftCard{}, fieldErr("reason", "required", "Say why the balance changes.")
	}
	var g GiftCard
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.getIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrVersion
		}
		raw := strings.TrimSpace(in.Amount)
		neg := strings.HasPrefix(raw, "-")
		m, err := money.Parse(strings.TrimLeft(raw, "+-"), cur.Currency)
		if err != nil || m.Amount == 0 {
			return fieldErr("amount", "invalid", "Enter an amount like 25.00 or -25.00.")
		}
		delta := m.Amount
		if neg {
			delta = -delta
		}
		if cur.Balance+delta < 0 {
			return fieldErr("amount", "too_large", "The balance can't go below zero.")
		}
		if err := s.move(ctx, tx, id, "adjust", delta, nil, nil, in.Reason, actorName(ctx)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE gift_cards SET version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "gift_card.adjusted", ResourceType: "gift_card", ResourceID: id.String(),
			Metadata: map[string]any{"amount": delta, "reason": in.Reason}}); err != nil {
			return err
		}
		g, err = s.getIn(ctx, tx, id, false)
		return err
	})
	return g, err
}

// ---------- routes ----------

func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/gift-cards", authz.Decl{Permission: authz.GiftCardsView}, s.httpList)
	rt.Post("/gift-cards", authz.Decl{Permission: authz.GiftCardsIssue}, s.httpIssue)
	rt.Get("/gift-cards/{id}", authz.Decl{Permission: authz.GiftCardsView}, s.httpGet)
	rt.Put("/gift-cards/{id}", authz.Decl{Permission: authz.GiftCardsIssue}, s.httpUpdate)
	rt.Post("/gift-cards/{id}/disable", authz.Decl{Permission: authz.GiftCardsDeactivate}, s.httpDisable)
	rt.Post("/gift-cards/{id}/enable", authz.Decl{Permission: authz.GiftCardsDeactivate}, s.httpEnable)
	rt.Post("/gift-cards/{id}/adjust", authz.Decl{Permission: authz.GiftCardsIssue}, s.httpAdjust)
}

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, next, err := s.List(r.Context(), ListFilter{Query: q.Get("q"), Status: q.Get("status"), After: q.Get("after"), Limit: limit})
	reply(w, r, http.StatusOK, map[string]any{"data": list, "page_info": map[string]any{"has_next_page": next != "", "end_cursor": next}}, err)
}

func (s *Service) httpIssue(w http.ResponseWriter, r *http.Request) {
	var in IssueInput
	if err := httpx.DecodeJSON(w, r, &in, 32<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	g, err := s.Issue(r.Context(), in)
	reply(w, r, http.StatusCreated, g, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	g, err := s.Get(r.Context(), id)
	reply(w, r, http.StatusOK, g, err)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in UpdateInput
	if err := httpx.DecodeJSON(w, r, &in, 32<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	g, err := s.Update(r.Context(), id, in)
	reply(w, r, http.StatusOK, g, err)
}

func (s *Service) httpDisable(w http.ResponseWriter, r *http.Request) { s.httpSetDisabled(w, r, true) }
func (s *Service) httpEnable(w http.ResponseWriter, r *http.Request)  { s.httpSetDisabled(w, r, false) }

func (s *Service) httpSetDisabled(w http.ResponseWriter, r *http.Request, disabled bool) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	g, err := s.SetDisabled(r.Context(), id, disabled)
	reply(w, r, http.StatusOK, g, err)
}

func (s *Service) httpAdjust(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in AdjustInput
	if err := httpx.DecodeJSON(w, r, &in, 32<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	g, err := s.Adjust(r.Context(), id, in)
	reply(w, r, http.StatusOK, g, err)
}

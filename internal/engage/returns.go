package engage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Return requests (store feature "returns_requests"): the customer asks to
// return (or exchange) delivered items from the order page, within the
// store's window; staff approve with instructions or decline, mark the
// parcel received, refund through the order's refund flow, and close.

type ReturnLine struct {
	LineID      uuid.UUID `json:"line_id"`
	Quantity    int64     `json:"quantity"`
	Reason      string    `json:"reason"`
	Note        string    `json:"note,omitempty"`
	ExchangeFor string    `json:"exchange_for,omitempty"` // "Size M", for exchanges
	Title       string    `json:"title,omitempty"`
	Variant     string    `json:"variant,omitempty"`
	Image       string    `json:"image,omitempty"`
}

type ReturnRequest struct {
	ID            uuid.UUID    `json:"id"`
	OrderID       uuid.UUID    `json:"order_id"`
	OrderName     string       `json:"order_name"`
	CustomerID    *uuid.UUID   `json:"customer_id"`
	CustomerName  string       `json:"customer_name"`
	Name          string       `json:"name"`
	Status        string       `json:"status"`
	Kind          string       `json:"kind"`
	Lines         []ReturnLine `json:"lines"`
	CustomerNote  string       `json:"customer_note"`
	DeclineReason string       `json:"decline_reason"`
	Instructions  string       `json:"instructions"`
	StaffNote     string       `json:"staff_note"`
	RefundID      *uuid.UUID   `json:"refund_id"`
	ApprovedAt    *time.Time   `json:"approved_at"`
	ReceivedAt    *time.Time   `json:"received_at"`
	ClosedAt      *time.Time   `json:"closed_at"`
	CreatedAt     time.Time    `json:"created_at"`
	Version       int          `json:"version"`
}

const returnCols = `r.id, r.order_id, o.name, r.customer_id, coalesce(o.shipping_address->>'first_name', '') || ' ' || coalesce(o.shipping_address->>'last_name', ''),
	r.name, r.status, r.kind, r.lines, r.customer_note, r.decline_reason, r.instructions, r.staff_note, r.refund_id, r.approved_at, r.received_at,
	r.closed_at, r.created_at, r.version`

const returnFrom = ` FROM return_requests r JOIN orders o ON o.store_id = r.store_id AND o.id = r.order_id`

func scanReturn(row pgx.Row) (ReturnRequest, error) {
	var r ReturnRequest
	var lines []byte
	err := row.Scan(&r.ID, &r.OrderID, &r.OrderName, &r.CustomerID, &r.CustomerName, &r.Name, &r.Status, &r.Kind, &lines, &r.CustomerNote,
		&r.DeclineReason, &r.Instructions, &r.StaffNote, &r.RefundID, &r.ApprovedAt, &r.ReceivedAt, &r.ClosedAt, &r.CreatedAt, &r.Version)
	if err == nil {
		_ = json.Unmarshal(lines, &r.Lines)
		r.CustomerName = strings.TrimSpace(r.CustomerName)
	}
	return r, err
}

// returnable is what each line can still be asked back: fulfilled, not
// refunded, not already in an open or completed request.
type returnable struct {
	Line      orders.Line
	Remaining int64
}

func returnableLines(ctx context.Context, tx db.TenantTx, o orders.Order) ([]returnable, error) {
	asked := map[uuid.UUID]int64{}
	rows, err := tx.Query(ctx, `SELECT lines FROM return_requests WHERE order_id = $1 AND status NOT IN ('declined', 'cancelled')`, o.ID)
	if err != nil {
		return nil, err
	}
	raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, err
	}
	for _, raw := range raws {
		var ls []ReturnLine
		_ = json.Unmarshal(raw, &ls)
		for _, l := range ls {
			asked[l.LineID] += l.Quantity
		}
	}
	var out []returnable
	for _, l := range o.Lines {
		if l.GiftCard {
			continue
		}
		left := l.FulfilledQuantity - l.RefundedQuantity - asked[l.ID]
		if left > 0 {
			out = append(out, returnable{Line: l, Remaining: left})
		}
	}
	return out, nil
}

// window: days left to ask, from the latest delivery (or fulfilment).
func returnWindow(o orders.Order, days int64) (open bool, until time.Time) {
	var last time.Time
	for _, f := range o.Fulfillments {
		if f.Status == "success" && f.CreatedAt.After(last) {
			last = f.CreatedAt
		}
	}
	if last.IsZero() {
		return false, time.Time{}
	}
	until = last.Add(time.Duration(days) * 24 * time.Hour)
	return time.Now().Before(until), until
}

type returnInput struct {
	Kind  string       `json:"kind"`
	Lines []ReturnLine `json:"lines"`
	Note  string       `json:"note"`
}

func (s *Service) httpReturnRequest(w http.ResponseWriter, r *http.Request) {
	set, on := s.on(r.Context(), features.ReturnsRequests)
	if !on {
		reply(w, r, 0, nil, ErrOff)
		return
	}
	in, err := decode[returnInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	rr, err := s.requestReturn(r.Context(), set, chi.URLParam(r, "token"), in)
	reply(w, r, http.StatusCreated, rr, err)
}

func (s *Service) requestReturn(ctx context.Context, set features.Set, token string, in returnInput) (ReturnRequest, error) {
	if in.Kind == "" {
		in.Kind = "refund"
	}
	if in.Kind != "refund" && in.Kind != "exchange" {
		return ReturnRequest{}, fieldErr("kind", "invalid", "Choose a refund or an exchange.")
	}
	if in.Kind == "exchange" && !set.Bool(features.ReturnsRequests, "exchanges") {
		return ReturnRequest{}, fieldErr("kind", "unavailable", "This store doesn't offer exchanges. Ask for a refund instead.")
	}
	if utf8.RuneCountInString(in.Note) > 1000 {
		return ReturnRequest{}, fieldErr("note", "too_long", "Keep the note under 1000 characters.")
	}
	reasons := set.List(features.ReturnsRequests, "reasons")
	var out ReturnRequest
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var orderID uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM orders WHERE token = $1 FOR UPDATE`, token).Scan(&orderID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		o, err := s.orders.LoadSystem(ctx, tx, orderID)
		if err != nil {
			return err
		}
		if o.CancelledAt != nil {
			return errs.Conflict("cancelled", "This order was cancelled.")
		}
		if open, _ := returnWindow(o, set.Int(features.ReturnsRequests, "window_days")); !open {
			return errs.Conflict("return_window_closed", "The return window for this order has closed.")
		}
		left, err := returnableLines(ctx, tx, o)
		if err != nil {
			return err
		}
		var lines []ReturnLine
		for _, l := range in.Lines {
			if l.Quantity <= 0 {
				continue
			}
			i := slices.IndexFunc(left, func(x returnable) bool { return x.Line.ID == l.LineID })
			if i < 0 || l.Quantity > left[i].Remaining {
				return fieldErr("lines", "invalid", "Some of these items can't be returned. Reload the page.")
			}
			if l.Reason == "" || (len(reasons) > 0 && !slices.Contains(reasons, l.Reason)) {
				return fieldErr("lines", "reason", "Choose a reason for each item.")
			}
			l.Note, l.ExchangeFor = clip(l.Note, 500), clip(l.ExchangeFor, 120)
			if in.Kind == "refund" {
				l.ExchangeFor = ""
			}
			lines = append(lines, ReturnLine{LineID: l.LineID, Quantity: l.Quantity, Reason: l.Reason, Note: l.Note, ExchangeFor: l.ExchangeFor,
				Title: left[i].Line.Title, Variant: left[i].Line.VariantTitle, Image: left[i].Line.Image})
		}
		if len(lines) == 0 {
			return fieldErr("lines", "required", "Choose the items to return.")
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM return_requests WHERE order_id = $1`, orderID).Scan(&n); err != nil {
			return err
		}
		raw, _ := json.Marshal(lines)
		id := ids.New()
		var customerID *uuid.UUID
		if o.Customer != nil {
			customerID = &o.Customer.ID
		}
		if _, err := tx.Exec(ctx, `INSERT INTO return_requests (store_id, id, order_id, customer_id, name, kind, lines, customer_note)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, tx.StoreID(), id, orderID, customerID, fmt.Sprintf("%s-R%d", o.Name, n+1), in.Kind, raw,
			strings.TrimSpace(in.Note)); err != nil {
			return err
		}
		if out, err = scanReturn(tx.QueryRow(ctx, `SELECT `+returnCols+returnFrom+` WHERE r.id = $1`, id)); err != nil {
			return err
		}
		if err := s.orders.TimelineIn(ctx, tx, orderID, "return_requested", "The customer requested a return ("+out.Name+").", map[string]any{"return_id": id}); err != nil {
			return err
		}
		if err := s.events.Emit(ctx, tx, "return.requested", outbox.Resource{Type: "return", ID: id.String()}, map[string]any{"order_id": orderID}); err != nil {
			return err
		}
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "return_requested", Permission: authz.ReturnsManage, Severity: "warning",
			Title: "Return requested for order " + o.Name, Vars: map[string]string{"order": o.Name}})
	})
	return out, err
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// ---------- staff ----------

func (s *Service) Returns(ctx context.Context, status string, orderID *uuid.UUID) ([]ReturnRequest, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, err
	}
	var out []ReturnRequest
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+returnCols+returnFrom+` WHERE ($1 = '' OR r.status = $1) AND ($2::uuid IS NULL OR r.order_id = $2)
			ORDER BY r.created_at DESC LIMIT 200`, status, orderID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReturnRequest, error) { return scanReturn(r) })
		return err
	})
	if out == nil {
		out = []ReturnRequest{}
	}
	return out, err
}

func (s *Service) Return(ctx context.Context, id uuid.UUID) (ReturnRequest, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return ReturnRequest{}, err
	}
	var out ReturnRequest
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = scanReturn(tx.QueryRow(ctx, `SELECT `+returnCols+returnFrom+` WHERE r.id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

type ReturnAction struct {
	Action       string     `json:"action"` // approve | decline | receive | close | cancel | note
	Instructions string     `json:"instructions"`
	Reason       string     `json:"reason"`
	Note         string     `json:"note"`
	RefundID     *uuid.UUID `json:"refund_id"`
	Notify       bool       `json:"notify_customer"`
	Version      int        `json:"version"`
}

// UpdateReturn moves a request along: requested → approved | declined;
// approved → received → closed (with the refund); open ones can be
// cancelled.
func (s *Service) UpdateReturn(ctx context.Context, id uuid.UUID, in ReturnAction) (ReturnRequest, error) {
	if err := authz.Require(ctx, authz.ReturnsManage); err != nil {
		return ReturnRequest{}, err
	}
	var out ReturnRequest
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := scanReturn(tx.QueryRow(ctx, `SELECT `+returnCols+returnFrom+` WHERE r.id = $1 FOR UPDATE OF r`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Version != cur.Version {
			return errs.Conflict("version_conflict", "This return changed. Reload to see the latest.")
		}
		from := map[string][]string{"approve": {"requested"}, "decline": {"requested"}, "receive": {"approved"}, "close": {"approved", "received"},
			"cancel": {"requested", "approved"}, "note": {"requested", "approved", "received", "declined", "closed", "cancelled"}}[in.Action]
		if from == nil {
			return fieldErr("action", "invalid", "Unknown action.")
		}
		if !slices.Contains(from, cur.Status) {
			return errs.Conflict("invalid_transition", "This return can't be "+in.Action+"d now.")
		}
		var q string
		args := []any{id}
		msg := ""
		switch in.Action {
		case "approve":
			q, msg = `UPDATE return_requests SET status = 'approved', approved_at = now(), instructions = $2, version = version + 1 WHERE id = $1`, "Return "+cur.Name+" was approved."
			args = append(args, clip(in.Instructions, 2000))
		case "decline":
			if strings.TrimSpace(in.Reason) == "" {
				return fieldErr("reason", "required", "Tell the customer why.")
			}
			q, msg = `UPDATE return_requests SET status = 'declined', decline_reason = $2, version = version + 1 WHERE id = $1`, "Return "+cur.Name+" was declined."
			args = append(args, clip(in.Reason, 1000))
		case "receive":
			q, msg = `UPDATE return_requests SET status = 'received', received_at = now(), version = version + 1 WHERE id = $1`, "Items for return "+cur.Name+" were received."
		case "close":
			q, msg = `UPDATE return_requests SET status = 'closed', closed_at = now(), refund_id = coalesce($2, refund_id), version = version + 1 WHERE id = $1`, "Return "+cur.Name+" was closed."
			args = append(args, in.RefundID)
		case "cancel":
			q, msg = `UPDATE return_requests SET status = 'cancelled', closed_at = now(), version = version + 1 WHERE id = $1`, "Return "+cur.Name+" was cancelled."
		case "note":
			q = `UPDATE return_requests SET staff_note = $2, version = version + 1 WHERE id = $1`
			args = append(args, clip(in.Note, 2000))
		}
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			return err
		}
		if out, err = scanReturn(tx.QueryRow(ctx, `SELECT `+returnCols+returnFrom+` WHERE r.id = $1`, id)); err != nil {
			return err
		}
		if msg != "" {
			if err := s.orders.TimelineIn(ctx, tx, cur.OrderID, "return_"+out.Status, msg, map[string]any{"return_id": id}); err != nil {
				return err
			}
		}
		if (in.Action == "approve" || in.Action == "decline") && in.Notify {
			if err := s.emailReturn(ctx, tx, out); err != nil {
				return err
			}
		}
		if err := s.events.Emit(ctx, tx, "return.updated", outbox.Resource{Type: "return", ID: id.String()}, map[string]any{"status": out.Status}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "return." + in.Action, ResourceType: "order", ResourceID: cur.OrderID.String(),
			Metadata: map[string]any{"return": out.Name, "status": out.Status}})
	})
	return out, err
}

func (s *Service) emailReturn(ctx context.Context, tx db.TenantTx, rr ReturnRequest) error {
	var email, phone, token, locale, first string
	if err := tx.QueryRow(ctx, `SELECT coalesce(email, ''), coalesce(phone, ''), token, locale, coalesce(shipping_address->>'first_name', '') FROM orders WHERE id = $1`,
		rr.OrderID).Scan(&email, &phone, &token, &locale, &first); err != nil {
		return err
	}
	typ, vars := "return_approved", map[string]string{"return": rr.Name, "order": rr.OrderName, "instructions": rr.Instructions}
	if rr.Status == "declined" {
		typ, vars = "return_declined", map[string]string{"return": rr.Name, "order": rr.OrderName, "reason": rr.DeclineReason}
	}
	return s.notify.Send(ctx, tx, notify.Email{Type: typ, To: email, Phone: phone, Name: first, Locale: locale, EventID: typ + ":" + rr.ID.String(),
		RelatedType: "order", RelatedID: rr.OrderID.String(), Link: s.links(ctx).OrderStatus(token), ButtonPath: "orders/" + token, Vars: vars})
}

// ---------- the order page ----------

type returnsPanelData struct {
	Token     string
	Lines     []returnable
	Reasons   []string
	Exchanges bool
	Until     time.Time
	Open      bool
	Requests  []ReturnRequest
}

func (s *Service) returnsPanel(ctx context.Context, tx db.TenantTx, set features.Set, o orders.Order, v *account.Viewer) *account.Panel {
	if !set.On(features.ReturnsRequests) || o.CancelledAt != nil {
		return nil
	}
	d := returnsPanelData{Token: o.Token, Reasons: set.List(features.ReturnsRequests, "reasons"), Exchanges: set.Bool(features.ReturnsRequests, "exchanges")}
	rows, err := tx.Query(ctx, `SELECT `+returnCols+returnFrom+` WHERE r.order_id = $1 ORDER BY r.created_at`, o.ID)
	if err == nil {
		d.Requests, _ = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReturnRequest, error) { return scanReturn(r) })
	}
	d.Open, d.Until = returnWindow(o, set.Int(features.ReturnsRequests, "window_days"))
	if d.Open {
		d.Lines, _ = returnableLines(ctx, tx, o)
	}
	if len(d.Requests) == 0 && (!d.Open || len(d.Lines) == 0) {
		return nil
	}
	return &account.Panel{Key: "returns", Title: t(v.Lang, "returns.title"), Body: renderHTML("returns_panel.html", view{Lang: v.Lang, Data: d}), Order: 20}
}

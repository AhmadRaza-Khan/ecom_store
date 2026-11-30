package orders

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// ---------- views (money as decimal strings) ----------

type CustomerRef struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Email       string    `json:"email,omitempty"`
	Phone       string    `json:"phone,omitempty"`
	OrdersCount int64     `json:"orders_count"`
}

type Summary struct {
	ID                uuid.UUID    `json:"id"`
	Name              string       `json:"name"`
	Number            int64        `json:"number"`
	ProcessedAt       time.Time    `json:"processed_at"`
	Customer          *CustomerRef `json:"customer"`
	Email             string       `json:"email"`
	Phone             string       `json:"phone"`
	Source            string       `json:"source"`
	Currency          string       `json:"currency"`
	Total             string       `json:"total"`
	Outstanding       string       `json:"total_outstanding"`
	FinancialStatus   string       `json:"financial_status"`
	FulfillmentStatus string       `json:"fulfillment_status"`
	State             string       `json:"state"`
	DeliveryMethod    string       `json:"delivery_method"`
	DeliveryTitle     string       `json:"delivery_title"`
	PaymentMethod     string       `json:"payment_method"`
	ItemCount         int64        `json:"item_count"`
	Tags              []string     `json:"tags"`
	CancelledAt       *time.Time   `json:"cancelled_at"`
	// Sample: sample data (specs 32), shown with a badge, never emailed.
	Sample bool `json:"sample"`
}

type Line struct {
	ID                  uuid.UUID         `json:"id"`
	VariantID           *uuid.UUID        `json:"variant_id"`
	ProductID           *uuid.UUID        `json:"product_id"`
	ProductExists       bool              `json:"product_exists"` // false once the product is deleted: no link to it
	InventoryItemID     *uuid.UUID        `json:"-"`
	LocationID          *uuid.UUID        `json:"location_id"`
	Title               string            `json:"title"`
	VariantTitle        string            `json:"variant_title"`
	SKU                 string            `json:"sku"`
	Vendor              string            `json:"vendor"`
	Image               string            `json:"image"`
	Quantity            int64             `json:"quantity"`
	Price               string            `json:"price"`
	OriginalPrice       string            `json:"original_price"`
	TotalDiscount       string            `json:"total_discount"`
	Total               string            `json:"total"` // price × quantity − discounts
	Tax                 string            `json:"tax"`
	TaxLines            json.RawMessage   `json:"tax_lines"`
	DiscountAllocations json.RawMessage   `json:"discount_allocations"`
	Properties          map[string]string `json:"properties"`
	RequiresShipping    bool              `json:"requires_shipping"`
	Taxable             bool              `json:"taxable"`
	GiftCard            bool              `json:"gift_card"`
	WeightGrams         int64             `json:"weight_grams"`
	FulfilledQuantity   int64             `json:"fulfilled_quantity"`
	RefundedQuantity    int64             `json:"refunded_quantity"`
	// ParentLineID: this line is one item of a bundle line (specs-v2/51);
	// the bundle line itself has no price and ships nothing.
	ParentLineID *uuid.UUID `json:"parent_line_id"`
	// SellingPlan: the plan it was sold on (pre-orders, specs-v2/52): category,
	// expected_ship_date, deposit, balance, released_at once stock arrived.
	SellingPlan     json.RawMessage `json:"selling_plan"`
	price, discount int64
	tax             int64
}

type LocationRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type FOLine struct {
	LineID    uuid.UUID `json:"line_id"`
	Quantity  int64     `json:"quantity"`
	Remaining int64     `json:"remaining"`
}

// FulfillmentOrder is what one location still has to send.
type FulfillmentOrder struct {
	ID             uuid.UUID    `json:"id"`
	Location       *LocationRef `json:"location"`
	DeliveryMethod string       `json:"delivery_method"`
	Status         string       `json:"status"`
	HoldReason     string       `json:"hold_reason"`
	Lines          []FOLine     `json:"lines"`
}

type FulfillmentLine struct {
	LineID   uuid.UUID `json:"line_id"`
	Quantity int64     `json:"quantity"`
}

type Fulfillment struct {
	ID                 uuid.UUID         `json:"id"`
	Name               string            `json:"name"`
	FulfillmentOrderID uuid.UUID         `json:"fulfillment_order_id"`
	Location           *LocationRef      `json:"location"`
	Status             string            `json:"status"`
	ShipmentStatus     string            `json:"shipment_status"`
	TrackingCompany    string            `json:"tracking_company"`
	TrackingNumber     string            `json:"tracking_number"`
	TrackingURL        string            `json:"tracking_url"`
	Lines              []FulfillmentLine `json:"lines"`
	CreatedAt          time.Time         `json:"created_at"`
}

type RefundLine struct {
	LineID      uuid.UUID  `json:"line_id"`
	Quantity    int64      `json:"quantity"`
	RestockType string     `json:"restock_type"`
	LocationID  *uuid.UUID `json:"location_id"`
	Subtotal    string     `json:"subtotal"`
	Tax         string     `json:"tax"`
}

type Refund struct {
	ID        uuid.UUID    `json:"id"`
	Amount    string       `json:"amount"`
	Shipping  string       `json:"shipping"`
	Note      string       `json:"note"`
	Restock   bool         `json:"restock"`
	Lines     []RefundLine `json:"lines"`
	CreatedBy string       `json:"created_by"`
	CreatedAt time.Time    `json:"created_at"`
}

type Transaction struct {
	ID         uuid.UUID `json:"id"`
	Kind       string    `json:"kind"`
	Status     string    `json:"status"`
	Provider   string    `json:"provider"`
	Method     string    `json:"method"`
	Amount     string    `json:"amount"`
	GatewayRef string    `json:"gateway_ref"`
	ErrorCode  string    `json:"error_code"`
	Test       bool      `json:"test"`
	Actor      string    `json:"actor"`
	CreatedAt  time.Time `json:"created_at"`
}

type Order struct {
	Summary
	Token                string          `json:"token"`
	StatusURL            string          `json:"status_url"`
	Locale               string          `json:"locale"`
	Subtotal             string          `json:"subtotal"`
	OrderDiscount        string          `json:"order_discount"`
	TotalDiscounts       string          `json:"total_discounts"`
	TotalShipping        string          `json:"total_shipping"`
	TotalTax             string          `json:"total_tax"`
	TaxesIncluded        bool            `json:"taxes_included"`
	Tip                  string          `json:"tip"`
	PaymentFee           string          `json:"payment_fee"`
	TotalReceived        string          `json:"total_received"`
	TotalRefunded        string          `json:"total_refunded"`
	NetPayment           string          `json:"net_payment"`
	ShippingAddress      json.RawMessage `json:"shipping_address"`
	BillingAddress       json.RawMessage `json:"billing_address"`
	ShippingLine         json.RawMessage `json:"shipping_line"`
	DiscountApplications json.RawMessage `json:"discount_applications"`
	DiscountCodes        []string        `json:"discount_codes"`
	TaxLines             json.RawMessage `json:"tax_lines"`
	Note                 string          `json:"note"`
	Gift                 bool            `json:"gift"`
	GiftMessage          string          `json:"gift_message"`
	// CODStatus: pending | confirmed | declined while the store asks
	// customers to confirm cash on delivery orders (39); "" otherwise.
	CODStatus string `json:"cod_status"`
	// ConversationID: the WhatsApp conversation the order is credited to
	// (the buyer wrote in the 7 days before ordering, specs-v2/58 f).
	ConversationID    *uuid.UUID         `json:"conversation_id"`
	Attributes        map[string]string  `json:"attributes"`
	MarketingEmail    bool               `json:"buyer_accepts_marketing"`
	CancelReason      string             `json:"cancel_reason"`
	ClosedAt          *time.Time         `json:"closed_at"`
	CheckoutID        *uuid.UUID         `json:"checkout_id"`
	DraftOrderID      *uuid.UUID         `json:"draft_order_id"`
	Lines             []Line             `json:"lines"`
	FulfillmentOrders []FulfillmentOrder `json:"fulfillment_orders"`
	Fulfillments      []Fulfillment      `json:"fulfillments"`
	Refunds           []Refund           `json:"refunds"`
	Transactions      []Transaction      `json:"transactions"`
	// Balance: what pre-orders leave to pay (specs-v2/52); nil: nothing.
	Balance *BalanceRequest `json:"balance"`
	// Channel: the marketplace the order came from (specs-v2/62).
	Channel   *OrderChannel `json:"channel"`
	Version   int           `json:"version"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`

	// raw amounts for the service
	total, received, refunded, shippingAmt, subtotal, tax int64
	customerID                                            *uuid.UUID
}

// ---------- list ----------

// Filter is the orders index query (specs 13 §9).
type Filter struct {
	Tab               string // all | unfulfilled | unpaid | open | archived | cod
	Query             string // number, email, phone, customer name, SKU or product title
	FinancialStatus   []string
	FulfillmentStatus []string
	State             string
	DeliveryMethod    string
	PaymentMethod     string
	Tag               string
	CustomerID        *uuid.UUID
	LocationID        *uuid.UUID
	ProcessedMin      *time.Time
	ProcessedMax      *time.Time
	Sort              string // -processed_at (default), processed_at, -total, total, -number, number
	Limit             int
	After             string
}

type PageInfo struct {
	HasNextPage bool   `json:"has_next_page"`
	EndCursor   string `json:"end_cursor,omitempty"`
}

type cursor struct {
	K  string    `json:"k"`
	ID uuid.UUID `json:"i"`
}

var errBadCursor = errs.Invalid("invalid_cursor", "The page cursor is invalid.")

var sorts = map[string]struct {
	col  string
	desc bool
	num  bool
}{
	"-processed_at": {"o.processed_at", true, false}, "processed_at": {"o.processed_at", false, false},
	"-total": {"o.total", true, true}, "total": {"o.total", false, true},
	"-number": {"o.number", true, true}, "number": {"o.number", false, true},
}

var (
	financialStatuses   = []string{"pending", "authorized", "partially_paid", "paid", "partially_refunded", "refunded", "voided"}
	fulfillmentStatuses = []string{"unfulfilled", "partially_fulfilled", "fulfilled", "scheduled", "on_hold"}
)

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}

func oneOf(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// scopeCondition limits staff without orders.view_all to orders their
// locations ship (specs 03: "vs only assigned location").
func scopeCondition(ctx context.Context, arg func(any) string) string {
	var conds []string
	// API apps without read_all_orders see the last 60 days (30 §2).
	if e, ok := authz.FromContext(ctx); ok && e.OrdersSince != nil {
		conds = append(conds, "o.created_at >= "+arg(*e.OrdersSince))
	}
	if scope := authz.LocationScope(ctx); scope != nil && authz.Require(ctx, authz.OrdersViewAll) != nil {
		conds = append(conds, "EXISTS (SELECT 1 FROM fulfillment_orders f WHERE f.store_id = o.store_id AND f.order_id = o.id AND f.location_id = ANY("+
			arg(scope)+"::uuid[]))")
	}
	return strings.Join(conds, " AND ")
}

func where(ctx context.Context, f Filter, args []any) ([]string, []any, error) {
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	w := []string{"true"}
	if c := scopeCondition(ctx, arg); c != "" {
		w = append(w, c)
	}
	switch f.Tab {
	case "", "all":
	case "unfulfilled":
		w = append(w, "o.fulfillment_status IN ('unfulfilled', 'partially_fulfilled', 'on_hold', 'scheduled')", "o.state = 'open'")
	case "unpaid":
		w = append(w, "o.financial_status IN ('pending', 'authorized', 'partially_paid')", "o.state <> 'cancelled'")
	case "open":
		w = append(w, "o.state = 'open'")
	case "archived":
		w = append(w, "o.state = 'archived'")
	case "cod": // cash on delivery still to collect
		w = append(w, "o.payment_method = 'cod'", "o.financial_status IN ('pending', 'partially_paid')", "o.state <> 'cancelled'")
	default:
		return nil, nil, errs.Invalid("invalid_tab", "Unknown tab.")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		n := strings.TrimLeft(q, "#")
		if num, err := strconv.ParseInt(n, 10, 64); err == nil && len(n) < 12 {
			w = append(w, "(o.number = "+arg(num)+" OR o.phone LIKE "+arg("%"+n+"%")+")")
		} else {
			like := "%" + escapeLike(strings.ToLower(q)) + "%"
			a := arg(like)
			w = append(w, "(lower(o.name) LIKE "+a+" OR lower(coalesce(o.email, '')) LIKE "+a+
				" OR lower(coalesce(o.shipping_address->>'first_name', '') || ' ' || coalesce(o.shipping_address->>'last_name', '')) LIKE "+a+
				" OR lower(coalesce(o.billing_address->>'first_name', '') || ' ' || coalesce(o.billing_address->>'last_name', '')) LIKE "+a+
				" OR EXISTS (SELECT 1 FROM order_lines l WHERE l.store_id = o.store_id AND l.order_id = o.id AND (lower(l.title) LIKE "+a+
				" OR lower(l.sku) LIKE "+a+")))")
		}
	}
	for _, s := range f.FinancialStatus {
		if !oneOf(financialStatuses, s) {
			return nil, nil, errs.Invalid("invalid_financial_status", "Unknown payment status.")
		}
	}
	if len(f.FinancialStatus) > 0 {
		w = append(w, "o.financial_status::text = ANY("+arg(f.FinancialStatus)+"::text[])")
	}
	for _, s := range f.FulfillmentStatus {
		if !oneOf(fulfillmentStatuses, s) {
			return nil, nil, errs.Invalid("invalid_fulfillment_status", "Unknown fulfillment status.")
		}
	}
	if len(f.FulfillmentStatus) > 0 {
		w = append(w, "o.fulfillment_status::text = ANY("+arg(f.FulfillmentStatus)+"::text[])")
	}
	if f.State != "" {
		if !oneOf([]string{"open", "archived", "cancelled"}, f.State) {
			return nil, nil, errs.Invalid("invalid_state", "Unknown order state.")
		}
		w = append(w, "o.state::text = "+arg(f.State))
	}
	if f.DeliveryMethod != "" {
		w = append(w, "o.delivery_method = "+arg(f.DeliveryMethod))
	}
	if f.PaymentMethod != "" {
		w = append(w, "o.payment_method = "+arg(f.PaymentMethod))
	}
	if f.Tag != "" {
		w = append(w, "EXISTS (SELECT 1 FROM order_tags t WHERE t.store_id = o.store_id AND t.order_id = o.id AND lower(t.tag) = lower("+arg(f.Tag)+"))")
	}
	if f.CustomerID != nil {
		w = append(w, "o.customer_id = "+arg(*f.CustomerID))
	}
	if f.LocationID != nil {
		w = append(w, "EXISTS (SELECT 1 FROM fulfillment_orders f WHERE f.store_id = o.store_id AND f.order_id = o.id AND f.location_id = "+
			arg(*f.LocationID)+")")
	}
	if f.ProcessedMin != nil {
		w = append(w, "o.processed_at >= "+arg(*f.ProcessedMin))
	}
	if f.ProcessedMax != nil {
		w = append(w, "o.processed_at <= "+arg(*f.ProcessedMax))
	}
	return w, args, nil
}

const summaryCols = `o.id, o.name, o.number, o.processed_at, o.customer_id, coalesce(o.email, ''), coalesce(o.phone, ''), o.source, o.currency,
	o.total, o.total_received, o.financial_status::text, o.fulfillment_status::text, o.state::text, o.delivery_method, coalesce(o.shipping_line->>'title', ''),
	o.payment_method, o.cancelled_at,
	(SELECT coalesce(sum(l.quantity), 0) FROM order_lines l WHERE l.store_id = o.store_id AND l.order_id = o.id),
	coalesce((SELECT array_agg(t.tag ORDER BY t.tag) FROM order_tags t WHERE t.store_id = o.store_id AND t.order_id = o.id), '{}'), o.is_sample`

func scanSummary(r pgx.Row, extra ...any) (Summary, *uuid.UUID, error) {
	var s Summary
	var cust *uuid.UUID
	var total, received int64
	dest := make([]any, 0, 20+len(extra))
	dest = append(dest, &s.ID, &s.Name, &s.Number, &s.ProcessedAt, &cust, &s.Email, &s.Phone, &s.Source, &s.Currency, &total, &received,
		&s.FinancialStatus, &s.FulfillmentStatus, &s.State, &s.DeliveryMethod, &s.DeliveryTitle, &s.PaymentMethod, &s.CancelledAt,
		&s.ItemCount, &s.Tags, &s.Sample)
	if err := r.Scan(append(dest, extra...)...); err != nil {
		return s, nil, err
	}
	s.Total = decimal(total, s.Currency)
	s.Outstanding = decimal(outstanding(total, received, s.State), s.Currency)
	return s, cust, nil
}

func outstanding(total, received int64, state string) int64 {
	if state == "cancelled" {
		return 0
	}
	return max(total-received, 0)
}

// customerRefs loads the customers shown on orders.
func customerRefs(ctx context.Context, tx db.TenantTx, ids []uuid.UUID) (map[uuid.UUID]*CustomerRef, error) {
	out := map[uuid.UUID]*CustomerRef{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, trim(first_name || ' ' || last_name), coalesce(email, ''), coalesce(phone, ''), orders_count
		FROM customers WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c := &CustomerRef{}
		if err := rows.Scan(&c.ID, &c.Name, &c.Email, &c.Phone, &c.OrdersCount); err != nil {
			return nil, err
		}
		if !authz.CanSeePII(ctx) {
			c.Email, c.Phone = authz.MaskEmail(c.Email), ""
		}
		out[c.ID] = c
	}
	return out, rows.Err()
}

// List returns one page of orders.
func (s *Service) List(ctx context.Context, f Filter) ([]Summary, PageInfo, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, PageInfo{}, err
	}
	if f.Sort == "" {
		f.Sort = "-processed_at"
	}
	srt, ok := sorts[f.Sort]
	if !ok {
		return nil, PageInfo{}, errs.Invalid("invalid_sort", "Unknown sort.")
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 250)
	out := []Summary{}
	var info PageInfo
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		w, args, err := where(ctx, f, nil)
		if err != nil {
			return err
		}
		arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
		cmp, dir := "<", "DESC"
		if !srt.desc {
			cmp, dir = ">", "ASC"
		}
		if f.After != "" {
			raw, err := base64.RawURLEncoding.DecodeString(f.After)
			var c cursor
			if err != nil || json.Unmarshal(raw, &c) != nil {
				return errBadCursor
			}
			var key any
			if srt.num {
				n, err := strconv.ParseInt(c.K, 10, 64)
				if err != nil {
					return errBadCursor
				}
				key = n
			} else {
				t, err := time.Parse(time.RFC3339Nano, c.K)
				if err != nil {
					return errBadCursor
				}
				key = t
			}
			w = append(w, fmt.Sprintf("(%s, o.id) %s (%s, %s)", srt.col, cmp, arg(key), arg(c.ID)))
		}
		keyExpr := srt.col + "::text"
		if !srt.num {
			keyExpr = "to_char(" + srt.col + " AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT %s, %s FROM orders o WHERE %s ORDER BY %s %s, o.id %s LIMIT %d`,
			summaryCols, keyExpr, strings.Join(w, " AND "), srt.col, dir, dir, limit+1), args...)
		if err != nil {
			return err
		}
		var keys []string
		var custs []*uuid.UUID
		for rows.Next() {
			var key string
			sm, cust, err := scanSummary(rows, &key)
			if err != nil {
				rows.Close()
				return err
			}
			out, keys, custs = append(out, sm), append(keys, key), append(custs, cust)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) > limit {
			out, info.HasNextPage = out[:limit], true
			raw, _ := json.Marshal(cursor{K: keys[limit-1], ID: out[limit-1].ID})
			info.EndCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		var cids []uuid.UUID
		for i := range out {
			if custs[i] != nil {
				cids = append(cids, *custs[i])
			}
		}
		refs, err := customerRefs(ctx, tx, cids)
		if err != nil {
			return err
		}
		for i := range out {
			if custs[i] != nil {
				out[i].Customer = refs[*custs[i]]
			}
		}
		return nil
	})
	return out, info, err
}

// Count counts the orders a list filter selects.
func (s *Service) Count(ctx context.Context, f Filter) (int64, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return 0, err
	}
	var n int64
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		w, args, err := where(ctx, f, nil)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM orders o WHERE `+strings.Join(w, " AND "), args...).Scan(&n) // nosemgrep: sql-string-concat -- where(): fixed conditions, $n values
	})
	return n, err
}

// Counts returns the number of orders in each index tab (badges).
func (s *Service) Counts(ctx context.Context) (map[string]int64, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for _, tab := range []string{"unfulfilled", "unpaid", "cod"} {
			w, args, err := where(ctx, Filter{Tab: tab}, nil)
			if err != nil {
				return err
			}
			var n int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM orders o WHERE `+strings.Join(w, " AND "), args...).Scan(&n); err != nil {
				return err
			}
			out[tab] = n
		}
		return nil
	})
	return out, err
}

// ---------- detail ----------

// Get returns an order with lines, fulfillment, refunds and transactions.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Order, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return Order{}, err
	}
	var o Order
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		o, err = s.load(ctx, tx, id, false)
		return err
	})
	return o, err
}

// load reads an order (optionally locking it) in tx.
func (s *Service) load(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Order, error) {
	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	w := []string{"o.id = " + arg(id)}
	if c := scopeCondition(ctx, arg); c != "" {
		w = append(w, c)
	}
	sql := `SELECT ` + summaryCols + `, o.token, o.locale, o.subtotal, o.order_discount, o.total_discounts, o.total_shipping, o.total_tax,
		o.taxes_included, o.tip, o.payment_fee, o.total_refunded, o.shipping_address, o.billing_address, o.shipping_line,
		o.discount_applications, o.discount_codes, o.tax_lines, o.note, o.attributes, o.marketing_email, coalesce(o.cancel_reason, ''),
		o.closed_at, o.checkout_id, o.draft_order_id, o.version, o.created_at, o.updated_at
		FROM orders o WHERE ` + strings.Join(w, " AND ")
	if lock {
		sql += " FOR UPDATE OF o"
	}
	var o Order
	var subtotal, orderDisc, totalDisc, ship, taxAmt, tip, fee int64
	var attrs []byte
	sm, cust, err := scanSummary(tx.QueryRow(ctx, sql, args...), &o.Token, &o.Locale, &subtotal, &orderDisc, &totalDisc, &ship, &taxAmt,
		&o.TaxesIncluded, &tip, &fee, &o.refunded, &o.ShippingAddress, &o.BillingAddress, &o.ShippingLine, &o.DiscountApplications,
		&o.DiscountCodes, &o.TaxLines, &o.Note, &attrs, &o.MarketingEmail, &o.CancelReason, &o.ClosedAt, &o.CheckoutID, &o.DraftOrderID,
		&o.Version, &o.CreatedAt, &o.UpdatedAt)
	if noRows(err) {
		return o, ErrNotFound
	}
	if err != nil {
		return o, err
	}
	o.Summary, o.customerID = sm, cust
	cur := o.Currency
	if err := tx.QueryRow(ctx, `SELECT total, total_received, gift, gift_message, coalesce(cod_status, ''), conversation_id FROM orders WHERE id = $1`, id).
		Scan(&o.total, &o.received, &o.Gift, &o.GiftMessage, &o.CODStatus, &o.ConversationID); err != nil {
		return o, err
	}
	o.shippingAmt, o.subtotal, o.tax = ship, subtotal, taxAmt
	o.Subtotal, o.OrderDiscount, o.TotalDiscounts = decimal(subtotal, cur), decimal(orderDisc, cur), decimal(totalDisc, cur)
	o.TotalShipping, o.TotalTax, o.Tip, o.PaymentFee = decimal(ship, cur), decimal(taxAmt, cur), decimal(tip, cur), decimal(fee, cur)
	o.TotalReceived, o.TotalRefunded = decimal(o.received, cur), decimal(o.refunded, cur)
	o.NetPayment = decimal(o.received-o.refunded, cur)
	o.StatusURL = s.statusURL(ctx, o.Token)
	o.Attributes = map[string]string{}
	_ = json.Unmarshal(attrs, &o.Attributes)
	if cust != nil {
		refs, err := customerRefs(ctx, tx, []uuid.UUID{*cust})
		if err != nil {
			return o, err
		}
		o.Customer = refs[*cust]
	}
	if o.Lines, err = loadLines(ctx, tx, id, cur); err != nil {
		return o, err
	}
	if o.FulfillmentOrders, err = loadFOs(ctx, tx, id); err != nil {
		return o, err
	}
	if o.Fulfillments, err = loadFulfillments(ctx, tx, id); err != nil {
		return o, err
	}
	if o.Refunds, err = loadRefunds(ctx, tx, id, cur); err != nil {
		return o, err
	}
	var b BalanceRequest
	var amount int64
	if err := tx.QueryRow(ctx, `SELECT amount, status, due_at, reminders_sent, paid_at FROM order_balance_requests WHERE order_id = $1 AND status <> 'cancelled'
		ORDER BY created_at DESC LIMIT 1`, id).Scan(&amount, &b.Status, &b.DueAt, &b.RemindersSent, &b.PaidAt); err == nil {
		b.Amount = decimal(amount, cur)
		o.Balance = &b
	} else if !noRows(err) {
		return o, err
	}
	if o.Channel, err = loadChannel(ctx, tx, id); err != nil {
		return o, err
	}
	o.Transactions, err = loadTransactions(ctx, tx, id)
	return o, err
}

func loadLines(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, cur string) ([]Line, error) {
	rows, err := tx.Query(ctx, `SELECT id, variant_id, product_id, inventory_item_id, location_id, title, variant_title, sku, vendor, image,
		quantity, price, original_price, total_discount, tax, tax_lines, discount_allocations, properties, requires_shipping, taxable,
		gift_card, weight_grams, fulfilled_quantity, refunded_quantity,
		EXISTS (SELECT 1 FROM products p WHERE p.store_id = order_lines.store_id AND p.id = order_lines.product_id AND p.deleted_at IS NULL),
		parent_line_id, selling_plan
		FROM order_lines WHERE order_id = $1 ORDER BY position`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Line{}
	for rows.Next() {
		var l Line
		var orig int64
		var props []byte
		if err := rows.Scan(&l.ID, &l.VariantID, &l.ProductID, &l.InventoryItemID, &l.LocationID, &l.Title, &l.VariantTitle, &l.SKU, &l.Vendor,
			&l.Image, &l.Quantity, &l.price, &orig, &l.discount, &l.tax, &l.TaxLines, &l.DiscountAllocations, &props, &l.RequiresShipping,
			&l.Taxable, &l.GiftCard, &l.WeightGrams, &l.FulfilledQuantity, &l.RefundedQuantity, &l.ProductExists, &l.ParentLineID, &l.SellingPlan); err != nil {
			return nil, err
		}
		l.Price, l.OriginalPrice, l.TotalDiscount = decimal(l.price, cur), decimal(orig, cur), decimal(l.discount, cur)
		l.Total, l.Tax = decimal(l.price*l.Quantity-l.discount, cur), decimal(l.tax, cur)
		l.Properties = map[string]string{}
		_ = json.Unmarshal(props, &l.Properties)
		out = append(out, l)
	}
	return out, rows.Err()
}

func loadFOs(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) ([]FulfillmentOrder, error) {
	rows, err := tx.Query(ctx, `SELECT f.id, f.location_id, coalesce(loc.name, ''), f.delivery_method, f.status::text, coalesce(f.hold_reason, ''),
		coalesce((SELECT json_agg(json_build_object('line_id', fl.order_line_id, 'quantity', fl.quantity, 'remaining', fl.remaining)
		  ORDER BY ol.position) FROM fulfillment_order_lines fl JOIN order_lines ol ON ol.store_id = fl.store_id AND ol.id = fl.order_line_id
		  WHERE fl.store_id = f.store_id AND fl.fulfillment_order_id = f.id), '[]')
		FROM fulfillment_orders f LEFT JOIN locations loc ON loc.store_id = f.store_id AND loc.id = f.location_id
		WHERE f.order_id = $1 ORDER BY f.created_at, f.id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FulfillmentOrder{}
	for rows.Next() {
		var f FulfillmentOrder
		var loc *uuid.UUID
		var locName string
		var lines []byte
		if err := rows.Scan(&f.ID, &loc, &locName, &f.DeliveryMethod, &f.Status, &f.HoldReason, &lines); err != nil {
			return nil, err
		}
		if loc != nil {
			f.Location = &LocationRef{ID: *loc, Name: locName}
		}
		if err := json.Unmarshal(lines, &f.Lines); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func loadFulfillments(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) ([]Fulfillment, error) {
	rows, err := tx.Query(ctx, `SELECT f.id, f.name, f.fulfillment_order_id, f.location_id, coalesce(loc.name, ''), f.status, f.shipment_status,
		f.tracking_company, f.tracking_number, f.tracking_url, f.created_at,
		coalesce((SELECT json_agg(json_build_object('line_id', l.order_line_id, 'quantity', l.quantity)) FROM fulfillment_lines l
		  WHERE l.store_id = f.store_id AND l.fulfillment_id = f.id), '[]')
		FROM fulfillments f LEFT JOIN locations loc ON loc.store_id = f.store_id AND loc.id = f.location_id
		WHERE f.order_id = $1 ORDER BY f.created_at, f.id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Fulfillment{}
	for rows.Next() {
		var f Fulfillment
		var loc *uuid.UUID
		var locName string
		var lines []byte
		if err := rows.Scan(&f.ID, &f.Name, &f.FulfillmentOrderID, &loc, &locName, &f.Status, &f.ShipmentStatus, &f.TrackingCompany,
			&f.TrackingNumber, &f.TrackingURL, &f.CreatedAt, &lines); err != nil {
			return nil, err
		}
		if loc != nil {
			f.Location = &LocationRef{ID: *loc, Name: locName}
		}
		if err := json.Unmarshal(lines, &f.Lines); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func loadRefunds(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, cur string) ([]Refund, error) {
	rows, err := tx.Query(ctx, `SELECT r.id, r.amount, r.shipping_amount, r.note, r.restock, r.created_by, r.created_at,
		coalesce((SELECT json_agg(json_build_object('line_id', l.order_line_id, 'quantity', l.quantity, 'restock_type', l.restock_type,
		  'location_id', l.location_id, 'subtotal', l.subtotal, 'tax', l.tax)) FROM refund_lines l WHERE l.store_id = r.store_id AND l.refund_id = r.id), '[]')
		FROM refunds r WHERE r.order_id = $1 ORDER BY r.created_at, r.id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Refund{}
	for rows.Next() {
		var r Refund
		var amount, ship int64
		var lines []byte
		if err := rows.Scan(&r.ID, &amount, &ship, &r.Note, &r.Restock, &r.CreatedBy, &r.CreatedAt, &lines); err != nil {
			return nil, err
		}
		r.Amount, r.Shipping = decimal(amount, cur), decimal(ship, cur)
		var raw []struct {
			LineID      uuid.UUID  `json:"line_id"`
			Quantity    int64      `json:"quantity"`
			RestockType string     `json:"restock_type"`
			LocationID  *uuid.UUID `json:"location_id"`
			Subtotal    int64      `json:"subtotal"`
			Tax         int64      `json:"tax"`
		}
		if err := json.Unmarshal(lines, &raw); err != nil {
			return nil, err
		}
		r.Lines = []RefundLine{}
		for _, l := range raw {
			r.Lines = append(r.Lines, RefundLine{LineID: l.LineID, Quantity: l.Quantity, RestockType: l.RestockType, LocationID: l.LocationID,
				Subtotal: decimal(l.Subtotal, cur), Tax: decimal(l.Tax, cur)})
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func loadTransactions(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) ([]Transaction, error) {
	rows, err := tx.Query(ctx, `SELECT id, kind::text, status::text, provider, method, amount, currency, coalesce(gateway_ref, ''),
		coalesce(error_code, ''), test, actor, created_at FROM payment_transactions WHERE order_id = $1 ORDER BY created_at, id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Transaction{}
	for rows.Next() {
		var t Transaction
		var amount int64
		var cur string
		if err := rows.Scan(&t.ID, &t.Kind, &t.Status, &t.Provider, &t.Method, &amount, &cur, &t.GatewayRef, &t.ErrorCode, &t.Test, &t.Actor,
			&t.CreatedAt); err != nil {
			return nil, err
		}
		t.Amount = decimal(amount, cur)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---------- timeline ----------

type Author struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

type Event struct {
	ID        uuid.UUID      `json:"id"`
	Kind      string         `json:"kind"`
	Message   string         `json:"message"`
	Data      map[string]any `json:"data"`
	Author    Author         `json:"author"`
	CreatedAt time.Time      `json:"created_at"`
	Editable  bool           `json:"editable"`
}

// Timeline returns the order's events and comments, newest first.
func (s *Service) Timeline(ctx context.Context, orderID uuid.UUID) ([]Event, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, err
	}
	out := []Event{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := s.load(ctx, tx, orderID, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, kind, message, data, author_type, author_id, author_name, created_at FROM order_events
			WHERE order_id = $1 ORDER BY created_at DESC, id DESC LIMIT 500`, orderID)
		if err != nil {
			return err
		}
		defer rows.Close()
		me := audit.ActorFrom(ctx)
		for rows.Next() {
			var e Event
			var data []byte
			if err := rows.Scan(&e.ID, &e.Kind, &e.Message, &data, &e.Author.Type, &e.Author.ID, &e.Author.Name, &e.CreatedAt); err != nil {
				return err
			}
			e.Data = map[string]any{}
			_ = json.Unmarshal(data, &e.Data)
			e.Editable = e.Kind == "comment" && e.Author.Type == "user" && e.Author.ID == me.ID
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// BalanceRequest is an order's pre-order balance (specs-v2/52).
type BalanceRequest struct {
	Amount        string     `json:"amount"`
	Status        string     `json:"status"` // waiting | due | paid
	DueAt         *time.Time `json:"due_at"`
	RemindersSent int        `json:"reminders_sent"`
	PaidAt        *time.Time `json:"paid_at"`
}

// CustomerID is the order's customer, if it has one.
func (o Order) CustomerID() *uuid.UUID { return o.customerID }

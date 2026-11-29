package orders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/pricing"
	"github.com/sooquna/sooquna/internal/tax"
)

var (
	ErrDraftNotFound  = errs.NotFound("draft_order_not_found", "Draft order not found.")
	ErrDraftCompleted = errs.Conflict("draft_order_completed", "This draft order was already turned into an order.")
)

// DiscountInput is a manual discount (Sooquna's "Add discount" on drafts).
type DiscountInput struct {
	Type  string `json:"type"`  // percentage | fixed_amount
	Value string `json:"value"` // "10" (percent) or "25.00"
	Title string `json:"title"` // reason shown to the buyer
}

type CustomItem struct {
	Title            string `json:"title"`
	Price            string `json:"price"`
	Taxable          bool   `json:"taxable"`
	RequiresShipping bool   `json:"requires_shipping"`
	WeightGrams      int64  `json:"weight_grams"`
}

type DraftLineInput struct {
	VariantID *uuid.UUID     `json:"variant_id,omitempty"`
	Custom    *CustomItem    `json:"custom,omitempty"`
	Quantity  int64          `json:"quantity"`
	Discount  *DiscountInput `json:"discount,omitempty"` // per item
	// UnitPrice overrides the catalog price (a marketplace order sold at
	// the marketplace's price, specs-v2/62). Not settable through the API.
	UnitPrice *int64 `json:"-"`
}

type ShippingInput struct {
	Title string `json:"title"`
	Price string `json:"price"`
}

type DraftInput struct {
	Version         int              `json:"version"`
	CustomerID      *uuid.UUID       `json:"customer_id"`
	Email           string           `json:"email"`
	Phone           string           `json:"phone"`
	Lines           []DraftLineInput `json:"lines"`
	Discount        *DiscountInput   `json:"discount"`
	Shipping        *ShippingInput   `json:"shipping"`
	ShippingAddress *address.Address `json:"shipping_address"`
	BillingAddress  *address.Address `json:"billing_address"`
	TaxExempt       bool             `json:"tax_exempt"`
	Note            string           `json:"note"`
	Tags            []string         `json:"tags"`
}

type DraftLine struct {
	VariantID        *uuid.UUID     `json:"variant_id"`
	ProductID        *uuid.UUID     `json:"product_id"`
	Custom           bool           `json:"custom"`
	Title            string         `json:"title"`
	VariantTitle     string         `json:"variant_title"`
	SKU              string         `json:"sku"`
	Image            string         `json:"image"`
	Quantity         int64          `json:"quantity"`
	Price            string         `json:"price"`
	Discount         *DiscountInput `json:"discount"`
	DiscountAmount   string         `json:"discount_amount"`
	Total            string         `json:"total"`
	Taxable          bool           `json:"taxable"`
	RequiresShipping bool           `json:"requires_shipping"`
	Available        *int           `json:"available"` // stock across locations, tracked variants only
	Missing          bool           `json:"missing"`   // the variant was deleted
}

type DraftOrder struct {
	ID              uuid.UUID        `json:"id"`
	Name            string           `json:"name"` // "#D1"
	Status          string           `json:"status"`
	Customer        *CustomerRef     `json:"customer"`
	Email           string           `json:"email"`
	Phone           string           `json:"phone"`
	Currency        string           `json:"currency"`
	Lines           []DraftLine      `json:"lines"`
	Discount        *DiscountInput   `json:"discount"`
	Shipping        *ShippingInput   `json:"shipping"`
	ShippingAddress *address.Address `json:"shipping_address"`
	BillingAddress  *address.Address `json:"billing_address"`
	TaxExempt       bool             `json:"tax_exempt"`
	Note            string           `json:"note"`
	Tags            []string         `json:"tags"`
	Subtotal        string           `json:"subtotal"`
	OrderDiscount   string           `json:"order_discount"`
	ShippingTotal   string           `json:"shipping_total"`
	Tax             string           `json:"tax"`
	TaxLines        []tax.TaxLine    `json:"tax_lines"`
	TaxesIncluded   bool             `json:"taxes_included"`
	Total           string           `json:"total"`
	ItemCount       int64            `json:"item_count"`
	OrderID         *uuid.UUID       `json:"order_id"`
	OrderName       string           `json:"order_name"`
	CompletedAt     *time.Time       `json:"completed_at"`
	// The payment link (once made): the buyer pays the draft online.
	InvoiceURL    string     `json:"invoice_url,omitempty"`
	InvoiceSentAt *time.Time `json:"invoice_sent_at"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	Version       int        `json:"version"`
}

// ---------- pricing ----------

type pricedDraft struct {
	lines         []pricedDraftLine
	subtotal      int64 // after line discounts
	orderDiscount int64
	shipping      int64
	tax           int64
	taxLines      []tax.TaxLine
	taxesIncluded bool
	total         int64
	itemCount     int64
	needsShipping bool
}

type pricedDraftLine struct {
	in       DraftLineInput
	variant  *catalog.CartVariant
	title    string
	price    int64
	lineDisc int64 // its own discount
	allDisc  int64 // own + share of the order discount
	tax      int64
	taxLines []tax.TaxLine
	taxable  bool
	shipping bool
	weight   int64
}

// discountAmount: percentages round half up; fixed amounts are per unit and
// never exceed the price.
func discountAmount(field string, d *DiscountInput, base, units int64, currency string) (int64, error) {
	if d == nil {
		return 0, nil
	}
	switch d.Type {
	case "percentage":
		pct, err := strconv.ParseFloat(strings.TrimSpace(d.Value), 64)
		if err != nil || pct < 0 || pct > 100 {
			return 0, fieldErr(field+".value", "invalid", "Enter a percentage between 0 and 100.")
		}
		bp := int64(pct*100 + 0.5) // basis points
		return (base*bp + 5000) / 10000, nil
	case "fixed_amount":
		v, err := parseAmount(field+".value", d.Value, currency)
		if err != nil {
			return 0, err
		}
		return min(v*units, base), nil
	}
	return 0, fieldErr(field+".type", "invalid", "Choose percentage or amount.")
}

func (s *Service) priceDraft(ctx context.Context, tx db.TenantTx, currency string, in DraftInput) (pricedDraft, error) {
	var p pricedDraft
	var vids []uuid.UUID
	for _, l := range in.Lines {
		if l.VariantID != nil {
			vids = append(vids, *l.VariantID)
		}
	}
	variants, err := s.catalog.CartVariants(ctx, tx, vids)
	if err != nil {
		return p, err
	}
	if err := refuseBundles(ctx, tx, vids, "lines"); err != nil {
		return p, err
	}
	for i, l := range in.Lines {
		field := fmt.Sprintf("lines[%d]", i)
		if l.Quantity <= 0 || l.Quantity > 100000 {
			return p, fieldErr(field+".quantity", "invalid", "Enter a quantity of at least 1.")
		}
		pl := pricedDraftLine{in: l}
		switch {
		case l.VariantID != nil && l.Custom == nil:
			if v, ok := variants[*l.VariantID]; ok {
				pl.variant = &v
				pl.title, pl.price, pl.taxable, pl.shipping, pl.weight = v.ProductTitle, v.Price, v.Taxable && !v.GiftCard, v.RequiresShipping, v.WeightGrams
				if l.UnitPrice != nil {
					pl.price = *l.UnitPrice
				}
			}
		case l.Custom != nil && l.VariantID == nil:
			title := clean(l.Custom.Title, 255)
			if title == "" {
				return p, fieldErr(field+".custom.title", "required", "Enter the item's name.")
			}
			price, err := parseAmount(field+".custom.price", l.Custom.Price, currency)
			if err != nil {
				return p, err
			}
			pl.title, pl.price, pl.taxable, pl.shipping, pl.weight = title, price, l.Custom.Taxable, l.Custom.RequiresShipping, max(l.Custom.WeightGrams, 0)
		default:
			return p, fieldErr(field, "invalid", "Choose a product or add a custom item.")
		}
		gross := pl.price * l.Quantity
		if pl.lineDisc, err = discountAmount(field+".discount", l.Discount, gross, l.Quantity, currency); err != nil {
			return p, err
		}
		p.subtotal += gross - pl.lineDisc
		p.itemCount += l.Quantity
		p.needsShipping = p.needsShipping || pl.shipping
		p.lines = append(p.lines, pl)
	}
	if p.orderDiscount, err = discountAmount("discount", in.Discount, p.subtotal, 1, currency); err != nil {
		return p, err
	}
	if in.Discount != nil && in.Discount.Type == "fixed_amount" {
		p.orderDiscount = min(p.orderDiscount, p.subtotal) // an order discount is one amount, not per unit
	}
	if in.Shipping != nil {
		if strings.TrimSpace(in.Shipping.Title) == "" {
			return p, fieldErr("shipping.title", "required", "Name the shipping rate.")
		}
		if p.shipping, err = parseAmount("shipping.price", in.Shipping.Price, currency); err != nil {
			return p, err
		}
	}
	country, region := current(ctx).Country, ""
	if a := in.ShippingAddress; a != nil && a.CountryCode != "" {
		country, region = a.CountryCode, a.ProvinceCode
	}
	tin := tax.Input{Currency: currency, Country: country, Region: region, OrderDiscount: p.orderDiscount, CustomerExempt: in.TaxExempt}
	for i, l := range p.lines {
		tl := tax.Line{Key: strconv.Itoa(i), Quantity: l.in.Quantity, UnitPrice: l.price, Discount: l.lineDisc, Taxable: l.taxable}
		if l.variant != nil {
			tl.ProductID, tl.TaxCode = l.variant.ProductID, l.variant.TaxCode
			if l.variant.GiftCard {
				tl.TaxCode = "exempt"
			}
		}
		tin.Lines = append(tin.Lines, tl)
	}
	if in.Shipping != nil {
		tin.Shipping = []tax.ShippingLine{{Key: "shipping", Title: in.Shipping.Title, Amount: p.shipping}}
	}
	tr, err := s.tax.Calculate(ctx, tx, time.Now(), tin)
	if err != nil {
		return p, err
	}
	p.tax, p.taxesIncluded, p.taxLines = tr.Tax, tr.PricesIncludeTax, tr.Summary
	if p.taxLines == nil {
		p.taxLines = []tax.TaxLine{}
	}
	for i := range p.lines {
		p.lines[i].allDisc = p.lines[i].lineDisc
		if i < len(tr.Lines) {
			p.lines[i].allDisc, p.lines[i].tax, p.lines[i].taxLines = tr.Lines[i].Discount, tr.Lines[i].Tax, tr.Lines[i].TaxLines
		}
	}
	p.total = p.subtotal - p.orderDiscount + p.shipping
	if !p.taxesIncluded {
		p.total += p.tax
	}
	return p, nil
}

// ---------- storage ----------

type draftRow struct {
	id          uuid.UUID
	number      int
	status      string
	customerID  *uuid.UUID
	email       string
	phone       string
	currency    string
	in          DraftInput
	orderID     *uuid.UUID
	completedAt *time.Time
	invoiceTok  *string
	invoiceSent *time.Time
	createdAt   time.Time
	updatedAt   time.Time
	version     int
}

func loadDraft(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (draftRow, error) {
	sql := `SELECT id, number, status, customer_id, coalesce(email, ''), coalesce(phone, ''), currency, lines, discount, shipping,
		shipping_address, billing_address, tax_exempt, note, tags, order_id, completed_at, invoice_token, invoice_sent_at, created_at, updated_at, version
		FROM draft_orders WHERE id = $1`
	if lock {
		sql += " FOR UPDATE"
	}
	var d draftRow
	var lines, disc, ship, sa, ba []byte
	err := tx.QueryRow(ctx, sql, id).Scan(&d.id, &d.number, &d.status, &d.customerID, &d.email, &d.phone, &d.currency, &lines, &disc, &ship,
		&sa, &ba, &d.in.TaxExempt, &d.in.Note, &d.in.Tags, &d.orderID, &d.completedAt, &d.invoiceTok, &d.invoiceSent, &d.createdAt, &d.updatedAt, &d.version)
	if noRows(err) {
		return d, ErrDraftNotFound
	}
	if err != nil {
		return d, err
	}
	d.in.CustomerID, d.in.Email, d.in.Phone, d.in.Version = d.customerID, d.email, d.phone, d.version
	for _, x := range []struct {
		raw []byte
		dst any
	}{{lines, &d.in.Lines}, {disc, &d.in.Discount}, {ship, &d.in.Shipping}, {sa, &d.in.ShippingAddress}, {ba, &d.in.BillingAddress}} {
		if len(x.raw) > 0 {
			if err := json.Unmarshal(x.raw, x.dst); err != nil {
				return d, err
			}
		}
	}
	return d, nil
}

func (s *Service) draftView(ctx context.Context, tx db.TenantTx, d draftRow) (DraftOrder, error) {
	cur := d.currency
	out := DraftOrder{ID: d.id, Name: fmt.Sprintf("#D%d", d.number), Status: d.status, Email: d.email, Phone: d.phone, Currency: cur,
		Lines: []DraftLine{}, Discount: d.in.Discount, Shipping: d.in.Shipping, ShippingAddress: d.in.ShippingAddress, BillingAddress: d.in.BillingAddress,
		TaxExempt: d.in.TaxExempt, Note: d.in.Note, Tags: d.in.Tags, OrderID: d.orderID, CompletedAt: d.completedAt, CreatedAt: d.createdAt,
		UpdatedAt: d.updatedAt, Version: d.version, TaxLines: []tax.TaxLine{}}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	if d.customerID != nil {
		refs, err := customerRefs(ctx, tx, []uuid.UUID{*d.customerID})
		if err != nil {
			return out, err
		}
		out.Customer = refs[*d.customerID]
	}
	if d.orderID != nil {
		out.OrderName = s.OrderName(ctx, tx, *d.orderID)
	}
	if d.invoiceTok != nil {
		out.InvoiceURL, out.InvoiceSentAt = s.invoiceURL(ctx, *d.invoiceTok), d.invoiceSent
	}
	// Lines whose variant was deleted can't be priced: show them, flagged.
	in := d.in
	var keep []DraftLineInput
	var missing []DraftLineInput
	vids := []uuid.UUID{}
	for _, l := range in.Lines {
		if l.VariantID != nil {
			vids = append(vids, *l.VariantID)
		}
	}
	variants, err := s.catalog.CartVariants(ctx, tx, vids)
	if err != nil {
		return out, err
	}
	for _, l := range in.Lines {
		if l.VariantID != nil {
			if _, ok := variants[*l.VariantID]; !ok {
				missing = append(missing, l)
				continue
			}
		}
		keep = append(keep, l)
	}
	in.Lines = keep
	p, err := s.priceDraft(ctx, tx, cur, in)
	if err != nil {
		return out, err
	}
	stock, err := s.inventory.AvailabilityOf(ctx, tx, vids)
	if err != nil {
		return out, err
	}
	for _, l := range p.lines {
		dl := DraftLine{VariantID: l.in.VariantID, Custom: l.in.Custom != nil, Title: l.title, Quantity: l.in.Quantity, Price: decimal(l.price, cur),
			Discount: l.in.Discount, DiscountAmount: decimal(l.lineDisc, cur), Total: decimal(l.price*l.in.Quantity-l.lineDisc, cur),
			Taxable: l.taxable, RequiresShipping: l.shipping}
		if v := l.variant; v != nil {
			pid := v.ProductID
			dl.ProductID, dl.VariantTitle, dl.SKU, dl.Image = &pid, v.VariantTitle, v.SKU, v.Image
			if a, ok := stock[v.VariantID]; ok && a.Limited {
				n := a.Available
				dl.Available = &n
			}
		}
		out.Lines = append(out.Lines, dl)
	}
	for _, l := range missing {
		out.Lines = append(out.Lines, DraftLine{VariantID: l.VariantID, Title: "Deleted product", Quantity: l.Quantity, Price: decimal(0, cur),
			DiscountAmount: decimal(0, cur), Total: decimal(0, cur), Missing: true})
	}
	out.Subtotal, out.OrderDiscount, out.ShippingTotal = decimal(p.subtotal, cur), decimal(p.orderDiscount, cur), decimal(p.shipping, cur)
	out.Tax, out.TaxLines, out.TaxesIncluded, out.Total, out.ItemCount = decimal(p.tax, cur), p.taxLines, p.taxesIncluded, decimal(p.total, cur), p.itemCount
	return out, nil
}

// normalizeDraft validates and fills the contact from the customer.
func (s *Service) normalizeDraft(ctx context.Context, tx db.TenantTx, in *DraftInput) error {
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	if in.Email != "" && (!strings.Contains(in.Email, "@") || len(in.Email) > 254) {
		return fieldErr("email", "invalid", "Enter a valid email address.")
	}
	in.Phone = clean(in.Phone, 32)
	in.Note = strings.TrimSpace(in.Note)
	if len(in.Lines) > 250 {
		return fieldErr("lines", "too_many", "A draft order can have at most 250 items.")
	}
	tags, err := normalizeTags(in.Tags)
	if err != nil {
		return err
	}
	in.Tags = tags
	if in.CustomerID != nil {
		var email, phone string
		err := tx.QueryRow(ctx, `SELECT coalesce(email, ''), coalesce(phone, '') FROM customers WHERE id = $1 AND deleted_at IS NULL`, *in.CustomerID).
			Scan(&email, &phone)
		if noRows(err) {
			return fieldErr("customer_id", "invalid", "Customer not found.")
		}
		if err != nil {
			return err
		}
		if in.Email == "" {
			in.Email = email
		}
		if in.Phone == "" {
			in.Phone = phone
		}
	}
	for _, a := range []struct {
		f string
		a *address.Address
	}{{"shipping_address", in.ShippingAddress}, {"billing_address", in.BillingAddress}} {
		if a.a != nil {
			if err := validAddress(a.f, a.a); err != nil {
				return err
			}
		}
	}
	return nil
}

func jsonOrNil(v any) []byte {
	b, _ := json.Marshal(v)
	if string(b) == "null" {
		return nil
	}
	return b
}

// ---------- API ----------

type DraftFilter struct {
	Status string // open | invoice_sent | completed
	Query  string
	Limit  int
	Offset int
}

type DraftSummary struct {
	ID        uuid.UUID    `json:"id"`
	Name      string       `json:"name"`
	Status    string       `json:"status"`
	Customer  *CustomerRef `json:"customer"`
	Email     string       `json:"email"`
	Currency  string       `json:"currency"`
	ItemCount int64        `json:"item_count"`
	Total     string       `json:"total"`
	OrderID   *uuid.UUID   `json:"order_id"`
	OrderName string       `json:"order_name"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// ListDrafts returns draft orders, newest first.
func (s *Service) ListDrafts(ctx context.Context, f DraftFilter) ([]DraftSummary, int64, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	out := []DraftSummary{}
	var total int64
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		args := []any{}
		arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
		w := []string{"true"}
		if f.Status != "" {
			if !oneOf([]string{"open", "invoice_sent", "completed"}, f.Status) {
				return errs.Invalid("invalid_status", "Unknown status.")
			}
			w = append(w, "d.status = "+arg(f.Status))
		}
		if q := strings.TrimSpace(f.Query); q != "" {
			n := strings.TrimPrefix(strings.TrimPrefix(strings.ToUpper(q), "#"), "D")
			like := "%" + escapeLike(strings.ToLower(q)) + "%"
			cond := "(lower(coalesce(d.email, '')) LIKE " + arg(like) + " OR EXISTS (SELECT 1 FROM customers c WHERE c.id = d.customer_id AND lower(c.first_name || ' ' || c.last_name) LIKE " + arg(like) + ")"
			if num, err := strconv.Atoi(n); err == nil {
				cond += " OR d.number = " + arg(num)
			}
			w = append(w, cond+")")
		}
		where := strings.Join(w, " AND ")
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM draft_orders d WHERE `+where, args...).Scan(&total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT d.id FROM draft_orders d WHERE `+where+fmt.Sprintf(` ORDER BY d.updated_at DESC, d.id LIMIT %d OFFSET %d`,
			limit, max(f.Offset, 0)), args...)
		if err != nil {
			return err
		}
		var list []uuid.UUID
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			list = append(list, id)
		}
		rows.Close()
		for _, id := range list {
			d, err := loadDraft(ctx, tx, id, false)
			if err != nil {
				return err
			}
			v, err := s.draftView(ctx, tx, d)
			if err != nil {
				return err
			}
			out = append(out, DraftSummary{ID: v.ID, Name: v.Name, Status: v.Status, Customer: v.Customer, Email: v.Email, Currency: v.Currency,
				ItemCount: v.ItemCount, Total: v.Total, OrderID: v.OrderID, OrderName: v.OrderName, UpdatedAt: v.UpdatedAt})
		}
		return nil
	})
	return out, total, err
}

// GetDraft returns a draft order with live prices.
func (s *Service) GetDraft(ctx context.Context, id uuid.UUID) (DraftOrder, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return DraftOrder{}, err
	}
	var out DraftOrder
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		d, err := loadDraft(ctx, tx, id, false)
		if err != nil {
			return err
		}
		out, err = s.draftView(ctx, tx, d)
		return err
	})
	return out, err
}

// CalculateDraft prices unsaved draft input (the editor's live summary).
func (s *Service) CalculateDraft(ctx context.Context, in DraftInput) (DraftOrder, error) {
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return DraftOrder{}, err
	}
	var out DraftOrder
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.normalizeDraft(ctx, tx, &in); err != nil {
			return err
		}
		var err error
		out, err = s.draftView(ctx, tx, draftRow{status: "open", customerID: in.CustomerID, email: in.Email, phone: in.Phone,
			currency: current(ctx).Currency, in: in, createdAt: now(), updatedAt: now()})
		return err
	})
	return out, err
}

// SaveDraft creates (id nil) or updates an open draft order.
func (s *Service) SaveDraft(ctx context.Context, id *uuid.UUID, in DraftInput) (DraftOrder, error) {
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return DraftOrder{}, err
	}
	var out DraftOrder
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.normalizeDraft(ctx, tx, &in); err != nil {
			return err
		}
		cur := current(ctx).Currency
		if _, err := s.priceDraft(ctx, tx, cur, in); err != nil {
			return err
		}
		lines := jsonOrNil(in.Lines)
		if lines == nil {
			lines = []byte("[]")
		}
		var did uuid.UUID
		if id == nil {
			var err error
			if did, err = insertDraft(ctx, tx, cur, in); err != nil {
				return err
			}
		} else {
			did = *id
			d, err := loadDraft(ctx, tx, did, true)
			if err != nil {
				return err
			}
			if d.status == "completed" {
				return ErrDraftCompleted
			}
			if in.Version != d.version {
				return ErrVersionConflict
			}
			if _, err := tx.Exec(ctx, `UPDATE draft_orders SET customer_id = $2, email = nullif($3, ''), phone = nullif($4, ''), lines = $5, discount = $6,
				shipping = $7, shipping_address = $8, billing_address = $9, tax_exempt = $10, note = $11, tags = $12, version = version + 1 WHERE id = $1`,
				did, in.CustomerID, in.Email, in.Phone, lines, jsonOrNil(in.Discount), jsonOrNil(in.Shipping), jsonOrNil(in.ShippingAddress),
				jsonOrNil(in.BillingAddress), in.TaxExempt, in.Note, in.Tags); err != nil {
				return err
			}
		}
		action := "draft_order.updated"
		if id == nil {
			action = "draft_order.created"
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "draft_order", ResourceID: did.String()}); err != nil {
			return err
		}
		d, err := loadDraft(ctx, tx, did, false)
		if err != nil {
			return err
		}
		out, err = s.draftView(ctx, tx, d)
		return err
	})
	return out, err
}

// insertDraft adds a draft (numbered #D1, #D2… per store), in tx.
func insertDraft(ctx context.Context, tx db.TenantTx, currency string, in DraftInput) (uuid.UUID, error) {
	lines := jsonOrNil(in.Lines)
	if lines == nil {
		lines = []byte("[]")
	}
	did := ids.New()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('draft_orders:' || $1::text))`, tx.StoreID()); err != nil {
		return did, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO draft_orders (store_id, id, number, customer_id, email, phone, currency, lines, discount, shipping,
		shipping_address, billing_address, tax_exempt, note, tags)
		VALUES ($1, $2, (SELECT coalesce(max(number), 0) + 1 FROM draft_orders), $3, nullif($4, ''), nullif($5, ''), $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		tx.StoreID(), did, in.CustomerID, in.Email, in.Phone, currency, lines, jsonOrNil(in.Discount), jsonOrNil(in.Shipping),
		jsonOrNil(in.ShippingAddress), jsonOrNil(in.BillingAddress), in.TaxExempt, in.Note, in.Tags)
	return did, err
}

// DeleteDraft deletes an open draft order.
func (s *Service) DeleteDraft(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		d, err := loadDraft(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d.status == "completed" {
			return ErrDraftCompleted
		}
		if _, err := tx.Exec(ctx, `DELETE FROM draft_orders WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "draft_order.deleted", ResourceType: "draft_order", ResourceID: id.String()})
	})
}

type CompleteDraftInput struct {
	// PaymentPending: the buyer pays later (cash on delivery, bank transfer);
	// otherwise the order is marked as paid.
	PaymentPending bool `json:"payment_pending"`
}

// CompleteDraft turns a draft into an order, committing its stock.
func (s *Service) CompleteDraft(ctx context.Context, id uuid.UUID, in CompleteDraftInput) (Order, error) {
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return Order{}, err
	}
	var orderID uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		d, err := loadDraft(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d.status == "completed" {
			return ErrDraftCompleted
		}
		orderID, err = s.place(ctx, tx, placement{in: d.in, currency: d.currency, customerID: d.customerID, draftID: &d.id,
			source: "draft", method: "manual", provider: "manual", pending: in.PaymentPending, idempotency: "draft:" + d.id.String()})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE draft_orders SET status = 'completed', order_id = $2, completed_at = now(), version = version + 1 WHERE id = $1`,
			d.id, orderID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "draft_order.completed", ResourceType: "draft_order", ResourceID: d.id.String(),
			Metadata: map[string]any{"order_id": orderID, "payment_pending": in.PaymentPending}})
	})
	if err != nil {
		return Order{}, err
	}
	return s.Get(ctx, orderID)
}

// placement is what turns priced lines into an order: a completed draft, or
// a sample order (specs 32) with its own source and payment method.
type placement struct {
	in          DraftInput
	currency    string
	customerID  *uuid.UUID
	draftID     *uuid.UUID
	source      string // draft | sample
	method      string // payment_method: manual | card | cod
	provider    string // payment transaction provider
	pending     bool   // the buyer pays later
	sample      bool
	codes       []string
	applied     []checkout.AppliedDiscount
	locale      string
	paidEvent   string // timeline line for the payment ("" = marked as paid)
	idempotency string
	noReceipt   bool // don't email the buyer the confirmation (API imports)
	// Marketplace orders (specs-v2/62): noStock takes no stock (the
	// marketplace shipped it from its own warehouse); shortOK still places
	// the order when stock is short (it was already sold there).
	noStock   bool
	shortOK   bool
	shortNote *bool
	// A payment taken online (the draft's payment link).
	attemptID  *uuid.UUID
	gatewayRef string
	test       bool
	// Point of sale (specs-v2/39): lines are sold from posLocation unless
	// posShip; oversell lets an offline sale take stock below zero; tenders
	// are its payments (one transaction each); tip is added to the total.
	posLocation uuid.UUID
	posShip     map[int]bool
	oversell    bool
	tenders     []Tender
	tip         int64
	received    *int64 // what was actually paid, when it isn't the total (offline POS)
}

// place prices the lines, commits stock and inserts the order (with its
// payment when paid), in tx.
func (s *Service) place(ctx context.Context, tx db.TenantTx, pl placement) (uuid.UUID, error) {
	if len(pl.in.Lines) == 0 {
		return uuid.Nil, fieldErr("lines", "required", "Add at least one item.")
	}
	p, err := s.priceDraft(ctx, tx, pl.currency, pl.in)
	if err != nil {
		return uuid.Nil, err
	}
	for i, l := range p.lines {
		if l.in.VariantID != nil && l.variant == nil {
			return uuid.Nil, fieldErr(fmt.Sprintf("lines[%d].variant_id", i), "missing", "A product on this draft was deleted. Remove it first.")
		}
	}
	orderID := ids.New()
	// Stock first: the engine picks each line's location.
	var stock []inventory.Line
	var stockIdx []int
	for i, l := range p.lines {
		if l.variant != nil && l.variant.InventoryItemID != nil {
			sl := inventory.Line{ItemID: *l.variant.InventoryItemID, Qty: int(l.in.Quantity)}
			if pl.posLocation != uuid.Nil && !pl.posShip[i] {
				sl.LocationID = pl.posLocation // sold from the till's location
			}
			stock = append(stock, sl)
			stockIdx = append(stockIdx, i)
		}
	}
	locs := map[int]uuid.UUID{}
	if len(stock) > 0 && pl.noStock {
		stock = nil
	}
	if len(stock) > 0 {
		var sp pgx.Tx
		if pl.shortOK {
			var err error
			if sp, err = tx.PgxTx().Begin(ctx); err != nil {
				return uuid.Nil, err
			}
		}
		var committed []inventory.Line
		var err error
		if pl.posLocation != uuid.Nil {
			committed, err = s.inventory.SellAt(ctx, tx, orderID, stock, pl.oversell)
		} else {
			committed, err = s.inventory.CommitDirect(ctx, tx, orderID, stock)
		}
		if ie := (*inventory.InsufficientError)(nil); errors.As(err, &ie) && sp != nil && pl.shortNote != nil {
			if rbErr := sp.Rollback(ctx); rbErr != nil {
				return uuid.Nil, rbErr
			}
			*pl.shortNote = true // placed without taking stock; the timeline says so
			committed, err, sp = nil, nil, nil
		} else if errors.As(err, &ie) {
			return uuid.Nil, ie.AsProblem()
		}
		if sp != nil && err == nil {
			if err := sp.Commit(ctx); err != nil {
				return uuid.Nil, err
			}
		}
		if err != nil {
			return uuid.Nil, err
		}
		for j, l := range committed {
			locs[stockIdx[j]] = l.LocationID
		}
	}
	locale := pl.locale
	if locale == "" {
		locale = current(ctx).PrimaryLocale
	}
	o := newOrder{ID: orderID, DraftID: pl.draftID, Email: pl.in.Email, Phone: pl.in.Phone, Currency: pl.currency, Locale: locale,
		Source: pl.source, PaymentMethod: pl.method, Sample: pl.sample, Codes: pl.codes, DiscountApps: pl.applied,
		Subtotal: p.subtotal, OrderDiscount: p.orderDiscount, Shipping: p.shipping, Tax: p.tax,
		TaxesIncluded: p.taxesIncluded, Total: p.total, ShippingAddr: pl.in.ShippingAddress, BillingAddr: pl.in.BillingAddress,
		TaxLines: p.taxLines, Note: pl.in.Note, Tags: pl.in.Tags, DeliveryMethod: "none", NoReceipt: pl.noReceipt}
	if o.BillingAddr == nil {
		o.BillingAddr = o.ShippingAddr
	}
	o.Buyer = customers.OrderBuyer{CustomerID: pl.customerID, Email: pl.in.Email, Phone: pl.in.Phone, Address: pl.in.ShippingAddress}
	if a := o.BillingAddr; a != nil {
		o.Buyer.FirstName, o.Buyer.LastName = a.FirstName, a.LastName
	}
	if p.needsShipping {
		o.DeliveryMethod = "shipping"
	}
	if pl.posLocation != uuid.Nil {
		o.DeliveryMethod = "none"
		for i := range p.lines {
			if pl.posShip[i] && p.lines[i].shipping {
				o.DeliveryMethod = "shipping"
			}
		}
		o.Tip, o.Total = pl.tip, p.total+pl.tip
	}
	if pl.in.Shipping != nil {
		o.ShippingLine = map[string]any{"title": clean(pl.in.Shipping.Title, 255), "price": p.shipping, "kind": "shipping", "final": p.shipping}
	}
	var lineDiscounts int64
	for i, l := range p.lines {
		nl := newLine{Title: l.title, Quantity: l.in.Quantity, Price: l.price, OriginalPrice: l.price, Discount: l.allDisc, Tax: l.tax,
			TaxLines: l.taxLines, RequiresShipping: l.shipping, Taxable: l.taxable, WeightGrams: l.weight}
		lineDiscounts += l.lineDisc
		if l.in.Discount != nil && l.lineDisc > 0 {
			nl.Allocations = append(nl.Allocations, checkout.DiscountAllocation{Title: l.in.Discount.Title, Class: pricing.ClassProduct, Amount: l.lineDisc})
		}
		if l.allDisc > l.lineDisc {
			nl.Allocations = append(nl.Allocations, checkout.DiscountAllocation{Title: pl.in.Discount.Title, Class: pricing.ClassOrder,
				Amount: l.allDisc - l.lineDisc})
		}
		if v := l.variant; v != nil {
			vid, pid := v.VariantID, v.ProductID
			nl.VariantID, nl.ProductID, nl.InventoryItemID = &vid, &pid, v.InventoryItemID
			nl.VariantTitle, nl.SKU, nl.Vendor, nl.Image, nl.GiftCard = v.VariantTitle, v.SKU, v.Vendor, v.Image, v.GiftCard
			if v.CompareAt > v.Price {
				nl.OriginalPrice = v.CompareAt
			}
		}
		if loc, ok := locs[i]; ok {
			nl.LocationID = &loc
		}
		o.Lines = append(o.Lines, nl)
	}
	o.TotalDiscounts = lineDiscounts + p.orderDiscount
	for i := range o.DiscountApps {
		if o.DiscountApps[i].Amount == 0 {
			o.DiscountApps[i].Amount = p.orderDiscount
		}
	}
	if !pl.pending {
		o.Received = o.Total
		if pl.received != nil {
			o.Received = *pl.received
		}
		o.PaymentEvent = "A " + display(p.total, pl.currency) + " payment was manually marked as paid."
		if pl.paidEvent != "" {
			o.PaymentEvent = pl.paidEvent
		}
	}
	if _, err := s.insertOrder(ctx, tx, o); err != nil {
		return uuid.Nil, err
	}
	if !pl.pending && len(pl.tenders) > 0 {
		// The till's payments, one transaction each (cash, card on a terminal, gift card).
		for i, t := range pl.tenders {
			provider := firstNonEmpty(t.Provider, map[string]string{"cash": "cash", "card_present": "terminal", "gift_card": "gift_card"}[t.Method], "pos")
			if _, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
				actor, idempotency_key, gateway_ref) VALUES ($1, $2, $3, 'sale', 'success', $4, $5, $6, $7, $8, $9, nullif($10, ''))`,
				tx.StoreID(), ids.New(), orderID, provider, t.Method, t.Amount, pl.currency, actorName(ctx),
				fmt.Sprintf("pos:%s:%d", orderID, i), clean(t.Reference, 100)); err != nil {
				return uuid.Nil, err
			}
		}
	} else if !pl.pending && p.total > 0 {
		// Sample payments are test transactions: no gateway volume.
		if _, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
			actor, idempotency_key, test, attempt_id, gateway_ref) VALUES ($1, $2, $3, 'sale', 'success', $8, $9, $4, $5, $6, $7, $10, $11, nullif($12, ''))`,
			tx.StoreID(), ids.New(), orderID, p.total, pl.currency, actorName(ctx), pl.idempotency, pl.provider, pl.method, pl.sample || pl.test,
			pl.attemptID, pl.gatewayRef); err != nil {
			return uuid.Nil, err
		}
	}
	return orderID, nil
}

// DuplicateAsDraft starts a draft from an order (Sooquna "Duplicate").
func (s *Service) DuplicateAsDraft(ctx context.Context, orderID uuid.UUID) (DraftOrder, error) {
	o, err := s.Get(ctx, orderID)
	if err != nil {
		return DraftOrder{}, err
	}
	in := DraftInput{CustomerID: o.customerID, Email: o.Email, Phone: o.Phone, Note: o.Note, Tags: o.Tags}
	for _, raw := range []struct {
		r   json.RawMessage
		dst **address.Address
	}{{o.ShippingAddress, &in.ShippingAddress}, {o.BillingAddress, &in.BillingAddress}} {
		if len(raw.r) > 0 && string(raw.r) != "null" {
			var a address.Address
			if json.Unmarshal(raw.r, &a) == nil {
				*raw.dst = &a
			}
		}
	}
	for _, l := range o.Lines {
		if l.VariantID != nil {
			in.Lines = append(in.Lines, DraftLineInput{VariantID: l.VariantID, Quantity: l.Quantity})
		} else {
			in.Lines = append(in.Lines, DraftLineInput{Quantity: l.Quantity, Custom: &CustomItem{Title: l.Title, Price: l.Price, Taxable: l.Taxable,
				RequiresShipping: l.RequiresShipping, WeightGrams: l.WeightGrams}})
		}
	}
	return s.SaveDraft(ctx, nil, in)
}

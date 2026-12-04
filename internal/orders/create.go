package orders

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/phone"
	"github.com/sooquna/sooquna/internal/pricing"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/tax"
)

// newOrder is everything an order is made of (checkout or draft).
type newOrder struct {
	ID             uuid.UUID // preset when stock was committed first (drafts)
	Token          string
	CheckoutID     *uuid.UUID
	DraftID        *uuid.UUID
	Buyer          customers.OrderBuyer
	Email, Phone   string
	Currency       string
	Locale         string
	Source         string
	DeliveryMethod string
	PaymentMethod  string
	Lines          []newLine
	Subtotal       int64
	OrderDiscount  int64
	TotalDiscounts int64
	Shipping       int64
	Tax            int64
	TaxesIncluded  bool
	Tip            int64
	Fee            int64
	Total          int64
	Received       int64 // paid at creation
	ShippingAddr   *address.Address
	BillingAddr    *address.Address
	ShippingLine   map[string]any
	DiscountApps   []checkout.AppliedDiscount
	Codes          []string
	TaxLines       []tax.TaxLine
	Note           string
	Gift           bool
	GiftMessage    string
	Attributes     map[string]string
	Tags           []string
	MarketingEmail bool
	ShipFrom       *uuid.UUID // pickup / local delivery location
	PaymentEvent   string     // timeline line for the payment
	Sample         bool       // sample data (specs 32)
	NoReceipt      bool       // no confirmation to the buyer (API imports)
	// HoldReceiptUntil: a post-purchase offer shows first; the confirmation
	// waits for it (ReleaseReceipt), until then at most.
	HoldReceiptUntil *time.Time
	// BalanceLater: what pre-orders leave to pay (a balance request).
	BalanceLater int64
}

type newLine struct {
	VariantID        *uuid.UUID
	ProductID        *uuid.UUID
	InventoryItemID  *uuid.UUID
	LocationID       *uuid.UUID
	Title            string
	VariantTitle     string
	SKU              string
	Vendor           string
	Image            string
	Quantity         int64
	Price            int64
	OriginalPrice    int64
	Discount         int64
	Allocations      []checkout.DiscountAllocation
	Tax              int64
	TaxLines         []tax.TaxLine
	Properties       map[string]string
	RequiresShipping bool
	Taxable          bool
	GiftCard         bool
	WeightGrams      int64
	// Parent: 1 + the index of the bundle line this component belongs to
	// (specs-v2/51), 0 for a line of its own.
	Parent int
	// PreOrder: sold on a pre-order plan (specs-v2/52): it waits for stock.
	PreOrder *checkout.PreOrderLine
}

// CreateFromCheckout implements checkout.Orders: the order is made in the
// checkout's transaction, before its stock holds become committed.
func (s *Service) CreateFromCheckout(ctx context.Context, tx db.TenantTx, c checkout.Completed) (uuid.UUID, error) {
	co, b := c.Checkout, c.Pricing
	o := newOrder{Token: co.Token, CheckoutID: &co.ID, Email: co.Email, Phone: co.Phone, Currency: co.Currency, Locale: co.Locale, Source: "web",
		PaymentMethod: co.PaymentMethod, Subtotal: b.Subtotal, OrderDiscount: b.OrderDiscount, TotalDiscounts: b.DiscountTotal,
		Shipping: b.ShippingTotal, Tax: b.Tax, TaxesIncluded: b.PricesIncludeTax, Tip: b.Tip, Fee: b.PaymentFee, Total: b.Total,
		ShippingAddr: co.ShippingAddress, DiscountApps: b.Discounts, Codes: co.DiscountCodes, TaxLines: b.Taxes, Note: co.Note, Gift: co.Gift, GiftMessage: co.GiftMessage,
		Attributes: co.Attributes, MarketingEmail: co.MarketingEmail, DeliveryMethod: "none", HoldReceiptUntil: c.HoldReceiptUntil, BalanceLater: b.BalanceLater}
	o.BillingAddr = co.BillingAddress
	if co.BillingSame && co.DeliveryMethod == "shipping" {
		o.BillingAddr = co.ShippingAddress
	}
	o.Buyer = customers.OrderBuyer{CustomerID: co.CustomerID, Email: co.Email, Phone: co.Phone, AcceptsMarketing: co.MarketingEmail,
		Address: co.ShippingAddress}
	if a := o.BillingAddr; a != nil {
		o.Buyer.FirstName, o.Buyer.LastName = a.FirstName, a.LastName
	}
	if co.MarketingSMS {
		o.Buyer.AcceptsSMS = true
		o.Buyer.AcceptsWhatsApp = s.waMarketing != nil && s.waMarketing(ctx, tx)
	}
	if b.RequiresShipping && co.ShippingLine != nil {
		sl := co.ShippingLine
		o.DeliveryMethod = string(sl.Kind)
		if sl.Kind == shipping.KindShipping {
			o.DeliveryMethod = "shipping"
		}
		line := map[string]any{"title": sl.Title, "price": sl.Price, "kind": sl.Kind, "handle": sl.Handle, "transit": sl.Transit}
		if b.Shipping != nil {
			line["discount"], line["final"] = b.Shipping.Discount, b.Shipping.Final
		}
		if sl.LocationID != nil {
			line["location_id"] = sl.LocationID
			if sl.Kind != shipping.KindShipping {
				o.ShipFrom = sl.LocationID
			}
		}
		if co.DeliverySlot != nil {
			line["slot"] = co.DeliverySlot
		}
		if sl.Kind == shipping.KindPickup {
			line["address"] = sl.Address
		}
		o.ShippingLine = line
	}
	if c.Payment != nil {
		switch c.Payment.Status {
		case "paid", "authorized":
			o.Received = c.Payment.Amount
			o.PaymentEvent = fmt.Sprintf("A %s payment was processed by %s.", display(c.Payment.Amount, co.Currency), providerName(c.Payment.Method))
		default:
			o.PaymentEvent = fmt.Sprintf("Payment of %s is pending on %s.", display(b.Total-b.GiftCardTotal, co.Currency), providerName(c.Payment.Method))
		}
	}
	// Gift cards paid their part already (16 §4).
	if b.GiftCardTotal > 0 {
		o.Received += b.GiftCardTotal
		ev := fmt.Sprintf("A %s payment was made with gift cards.", display(b.GiftCardTotal, co.Currency))
		if o.PaymentEvent != "" {
			ev = o.PaymentEvent + " " + ev
		}
		o.PaymentEvent = ev
	}

	// Where each line ships from: where checkout reserved it.
	locs, err := s.inventory.ReservedLocations(ctx, tx, co.ID)
	if err != nil {
		return uuid.Nil, err
	}
	vids := make([]uuid.UUID, 0, len(b.Lines))
	for _, l := range b.Lines {
		vids = append(vids, l.VariantID)
		for _, c := range l.Components {
			vids = append(vids, c.VariantID)
		}
	}
	items := map[uuid.UUID]uuid.UUID{}
	rows, err := tx.Query(ctx, `SELECT id, inventory_item_id FROM variants WHERE id = ANY($1) AND inventory_item_id IS NOT NULL`, vids)
	if err != nil {
		return uuid.Nil, err
	}
	for rows.Next() {
		var v, it uuid.UUID
		if err := rows.Scan(&v, &it); err != nil {
			rows.Close()
			return uuid.Nil, err
		}
		items[v] = it
	}
	rows.Close()
	for _, l := range b.Lines {
		if len(l.Components) > 0 {
			o.Lines = append(o.Lines, bundleLines(l, co.Currency, items, locs, len(o.Lines))...)
			continue
		}
		nl := newLine{Title: l.ProductTitle, VariantTitle: l.VariantTitle, SKU: l.SKU, Vendor: l.Vendor, Image: l.Image, Quantity: l.Quantity,
			Price: l.UnitPrice, OriginalPrice: max(l.CompareAtPrice, l.UnitPrice), Discount: l.LineDiscount + l.OrderDiscount,
			Allocations: l.Discounts, Tax: l.Tax, TaxLines: l.TaxLines, Properties: l.Properties, RequiresShipping: l.RequiresShipping,
			Taxable: l.Taxable, GiftCard: l.GiftCard, WeightGrams: l.WeightGrams, PreOrder: l.PreOrder}
		vid, pid := l.VariantID, l.ProductID
		nl.VariantID, nl.ProductID = &vid, &pid
		if it, ok := items[l.VariantID]; ok {
			nl.InventoryItemID = &it
			if loc, ok := locs[it]; ok {
				nl.LocationID = &loc
			}
		}
		o.Lines = append(o.Lines, nl)
	}
	return s.insertOrder(ctx, tx, o)
}

func providerName(method string) string {
	if n, ok := gatewayNames[method]; ok {
		return n
	}
	switch method {
	case "cod":
		return "Cash on Delivery (COD)"
	case "gift_card":
		return "gift card"
	case "bank_transfer":
		return "bank transfer"
	case "manual":
		return "a manual payment"
	}
	return method
}

// gatewayNames: providers that took the money online (refunds go back
// through their portals).
var gatewayNames = map[string]string{"skipcash": "SkipCash", "qnb": "QNB", "sadad": "Sadad", "myfatoorah": "MyFatoorah", "tap": "Tap Payments",
	"paylater": "PayLater", "tabby": "Tabby", "tamara": "Tamara"}

func gatewayPaid(method string) bool { _, ok := gatewayNames[method]; return ok }

// insertOrder writes the order, its lines, tags, fulfillment orders and
// timeline; links the customer; counts discount uses; and sends emails.
func (s *Service) insertOrder(ctx context.Context, tx db.TenantTx, o newOrder) (uuid.UUID, error) {
	var number int64
	var prefix, suffix string
	if err := tx.QueryRow(ctx, `UPDATE store_settings SET next_order_number = next_order_number + 1 RETURNING next_order_number - 1, order_prefix, order_suffix`).
		Scan(&number, &prefix, &suffix); err != nil {
		return uuid.Nil, err
	}
	name := prefix + fmt.Sprint(number) + suffix
	customerID, err := s.customers.CustomerForOrder(ctx, tx, o.Buyer)
	if err != nil {
		return uuid.Nil, err
	}
	id := o.ID
	if id == uuid.Nil {
		id = ids.New()
	}
	if o.Token == "" {
		o.Token = strings.ReplaceAll(ids.New().String(), "-", "")
	}
	js := func(v any) []byte {
		b, _ := json.Marshal(v)
		if string(b) == "null" {
			return nil
		}
		return b
	}
	apps := js(o.DiscountApps)
	if apps == nil {
		apps = []byte("[]")
	}
	taxLines := js(o.TaxLines)
	if taxLines == nil {
		taxLines = []byte("[]")
	}
	attrs := js(o.Attributes)
	if attrs == nil {
		attrs = []byte("{}")
	}
	if o.Codes == nil {
		o.Codes = []string{}
	}
	fin := financialStatus(o.Total, o.Received, 0, false)
	if _, err := tx.Exec(ctx, `INSERT INTO orders (store_id, id, number, name, token, checkout_id, draft_order_id, customer_id, email, phone, currency,
		locale, source, financial_status, delivery_method, payment_method, subtotal, order_discount, total_discounts, total_shipping, total_tax,
		taxes_included, tip, payment_fee, total, total_received, shipping_address, billing_address, shipping_line, discount_applications,
		discount_codes, tax_lines, note, attributes, marketing_email, is_sample)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''), nullif($10, ''), $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23,
		  $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36)`,
		tx.StoreID(), id, number, name, o.Token, o.CheckoutID, o.DraftID, customerID, o.Email, o.Phone, o.Currency, o.Locale, o.Source, fin,
		o.DeliveryMethod, o.PaymentMethod, o.Subtotal, o.OrderDiscount, o.TotalDiscounts, o.Shipping, o.Tax, o.TaxesIncluded, o.Tip, o.Fee,
		o.Total, o.Received, js(o.ShippingAddr), js(o.BillingAddr), js(o.ShippingLine), apps, o.Codes, taxLines, o.Note, attrs,
		o.MarketingEmail, o.Sample); err != nil {
		return uuid.Nil, err
	}

	// Lines, and what each location has to send.
	defaultLoc, err := s.defaultLocation(ctx, tx)
	if err != nil {
		return uuid.Nil, err
	}
	type foLine struct {
		line uuid.UUID
		qty  int64
	}
	byLoc := map[uuid.UUID][]foLine{}
	var noLoc []foLine
	var lineIDs []uuid.UUID
	type preKey struct {
		loc  uuid.UUID
		date string
	}
	byPre := map[preKey][]foLine{}
	var preOrder []preKey
	for i, l := range o.Lines {
		lid := ids.New()
		loc := l.LocationID
		if o.ShipFrom != nil {
			loc = o.ShipFrom
		}
		if loc == nil {
			loc = defaultLoc
		}
		fulfilled := int64(0)
		if !l.RequiresShipping {
			fulfilled = l.Quantity // nothing to send: done at once (Sooquna auto-fulfils digital items)
		}
		props := js(l.Properties)
		if props == nil {
			props = []byte("{}")
		}
		alloc := js(l.Allocations)
		if alloc == nil {
			alloc = []byte("[]")
		}
		tl := js(l.TaxLines)
		if tl == nil {
			tl = []byte("[]")
		}
		lineIDs = append(lineIDs, lid)
		var parent *uuid.UUID
		if l.Parent > 0 && l.Parent <= len(lineIDs)-1 {
			parent = &lineIDs[l.Parent-1]
		}
		if _, err := tx.Exec(ctx, `INSERT INTO order_lines (store_id, id, order_id, position, variant_id, product_id, inventory_item_id, location_id,
			title, variant_title, sku, vendor, image, quantity, price, original_price, total_discount, discount_allocations, tax, tax_lines,
			properties, requires_shipping, taxable, gift_card, weight_grams, fulfilled_quantity, parent_line_id, selling_plan)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28)`,
			tx.StoreID(), lid, id, i, l.VariantID, l.ProductID, l.InventoryItemID, loc, l.Title, l.VariantTitle, l.SKU, l.Vendor, l.Image,
			l.Quantity, l.Price, l.OriginalPrice, l.Discount, alloc, l.Tax, tl, props, l.RequiresShipping, l.Taxable, l.GiftCard,
			l.WeightGrams, fulfilled, parent, sellingPlan(l.PreOrder)); err != nil {
			return uuid.Nil, err
		}
		if l.RequiresShipping && l.PreOrder != nil {
			// Pre-orders wait in their own fulfillment order (specs-v2/52).
			k := preKey{loc: uuid.Nil, date: l.PreOrder.ExpectedShipDate}
			if loc != nil {
				k.loc = *loc
			}
			if _, ok := byPre[k]; !ok {
				preOrder = append(preOrder, k)
			}
			byPre[k] = append(byPre[k], foLine{lid, l.Quantity})
		} else if l.RequiresShipping {
			if loc != nil {
				byLoc[*loc] = append(byLoc[*loc], foLine{lid, l.Quantity})
			} else {
				noLoc = append(noLoc, foLine{lid, l.Quantity})
			}
		}
	}
	fo := func(loc *uuid.UUID, lines []foLine) error {
		foID := ids.New()
		method := o.DeliveryMethod
		if method == "none" {
			method = "shipping"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO fulfillment_orders (store_id, id, order_id, location_id, delivery_method) VALUES ($1, $2, $3, $4, $5)`,
			tx.StoreID(), foID, id, loc, method); err != nil {
			return err
		}
		for _, l := range lines {
			if _, err := tx.Exec(ctx, `INSERT INTO fulfillment_order_lines (store_id, fulfillment_order_id, order_line_id, quantity, remaining)
				VALUES ($1, $2, $3, $4, $4)`, tx.StoreID(), foID, l.line, l.qty); err != nil {
				return err
			}
		}
		return nil
	}
	locIDs := make([]uuid.UUID, 0, len(byLoc))
	for l := range byLoc {
		locIDs = append(locIDs, l)
	}
	sort.Slice(locIDs, func(i, j int) bool { return locIDs[i].String() < locIDs[j].String() })
	for _, l := range locIDs {
		if err := fo(&l, byLoc[l]); err != nil {
			return uuid.Nil, err
		}
	}
	if len(noLoc) > 0 {
		if err := fo(nil, noLoc); err != nil {
			return uuid.Nil, err
		}
	}
	for _, k := range preOrder {
		var loc *uuid.UUID
		if k.loc != uuid.Nil {
			l := k.loc
			loc = &l
		}
		if err := fo(loc, byPre[k]); err != nil {
			return uuid.Nil, err
		}
		var at *time.Time
		if d, err := time.Parse("2006-01-02", k.date); err == nil {
			at = &d
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = 'on_hold', hold_reason = $2, fulfill_at = $3
			WHERE order_id = $1 AND id = (SELECT f.fulfillment_order_id FROM fulfillment_order_lines f WHERE f.order_line_id = $4 LIMIT 1)`,
			id, HoldReasonPreorder, at, byPre[k][0].line); err != nil {
			return uuid.Nil, err
		}
	}
	// What pre-orders leave to pay, asked for on release or the plan's date
	// (online payments; cash on delivery collects it all at the door).
	if o.BalanceLater > 0 && gatewayPaid(o.PaymentMethod) {
		var due *time.Time
		for _, l := range o.Lines {
			if l.PreOrder != nil && l.PreOrder.BalanceDue == "date" && l.PreOrder.BalanceDueAt != nil && (due == nil || l.PreOrder.BalanceDueAt.Before(*due)) {
				d := *l.PreOrder.BalanceDueAt
				due = &d
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO order_balance_requests (store_id, id, order_id, amount, currency, due_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), ids.New(), id, o.BalanceLater, o.Currency, due); err != nil {
			return uuid.Nil, err
		}
	}
	if len(o.Tags) > 0 {
		if err := setTags(ctx, tx, id, o.Tags); err != nil {
			return uuid.Nil, err
		}
	}
	if err := refreshStatuses(ctx, tx, id); err != nil {
		return uuid.Nil, err
	}

	// Customer stats, discount uses, timeline, notifications.
	if customerID != nil {
		if err := s.customers.RecordOrder(ctx, tx, *customerID, o.Total, now()); err != nil {
			return uuid.Nil, err
		}
	}
	var applied []discounts.AppliedDiscount
	for _, d := range o.DiscountApps {
		applied = append(applied, discounts.AppliedDiscount{DiscountID: d.DiscountID, Code: d.Code, Amount: d.Amount})
	}
	if err := s.discounts.RedeemApplied(ctx, tx, id, customerID, o.Email, o.Phone, o.Currency, applied); err != nil {
		return uuid.Nil, err
	}
	placed := "Order placed on the online store."
	switch o.Source {
	case "draft":
		placed = "Order created from a draft order."
	case "sample":
		placed = "Sample order, added with the store's sample data."
	}
	if ch, ok := strings.CutPrefix(o.Source, "marketplace_"); ok && ch != "" {
		placed = "Order placed on " + strings.ToUpper(ch[:1]) + ch[1:] + "." // a marketplace (specs-v2/62)
	}
	if err := event(ctx, tx, id, "placed", placed, nil); err != nil {
		return uuid.Nil, err
	}
	if err := s.attribute(ctx, tx, id, o.Phone, customerID); err != nil {
		return uuid.Nil, err
	}
	if o.PaymentEvent != "" {
		if err := event(ctx, tx, id, "payment", o.PaymentEvent, nil); err != nil {
			return uuid.Nil, err
		}
	}
	if o.Gift {
		if _, err := tx.Exec(ctx, `UPDATE orders SET gift = true, gift_message = $2 WHERE id = $1`, id, o.GiftMessage); err != nil {
			return uuid.Nil, err
		}
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "order.created", ResourceType: "order", ResourceID: id.String(),
		Metadata: map[string]any{"name": name, "source": o.Source, "total": decimal(o.Total, o.Currency)}}); err != nil {
		return uuid.Nil, err
	}
	if s.downloads != nil && o.Source != "sample" {
		if err := s.downloads.Grant(ctx, tx, id); err != nil {
			return uuid.Nil, err
		}
	}
	if err := s.notifyPlaced(ctx, tx, id, name, o); err != nil {
		return uuid.Nil, err
	}
	return id, s.emit(ctx, tx, "order.created", id)
}

func (s *Service) defaultLocation(ctx context.Context, tx db.TenantTx) (*uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM locations WHERE is_active ORDER BY fulfils_online_orders DESC, position, id LIMIT 1`).Scan(&id)
	if noRows(err) {
		return nil, nil
	}
	return &id, err
}

// summary is the order table for buyer emails.
func summaryOf(o newOrder) *notify.Summary {
	sum := &notify.Summary{}
	for i, l := range o.Lines {
		if l.Parent > 0 {
			continue // shown inside its bundle
		}
		detail := l.VariantTitle
		amount := l.Price*l.Quantity - l.Discount
		// A bundle: its items as the detail, their total as the amount.
		var parts []string
		for _, c := range o.Lines {
			if c.Parent == i+1 {
				amount += c.Price*c.Quantity - c.Discount
				parts = append(parts, fmt.Sprintf("%d × %s", c.Quantity, c.Title))
			}
		}
		if len(parts) > 0 {
			detail = strings.TrimSpace(strings.Join(append([]string{detail}, parts...), " · "))
			detail = strings.TrimPrefix(detail, "· ")
		}
		if l.PreOrder != nil {
			pre := "Pre-order"
			if l.PreOrder.ExpectedShipDate != "" {
				pre += ", ships around " + l.PreOrder.ExpectedShipDate
			}
			detail = strings.TrimPrefix(strings.TrimSpace(detail+" · "+pre), "· ")
		}
		sum.Lines = append(sum.Lines, notify.SummaryLine{Title: l.Title, Detail: detail, Quantity: int(l.Quantity),
			Amount: display(amount, o.Currency), Image: l.Image})
	}
	sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Subtotal", Amount: display(o.Subtotal-o.OrderDiscount, o.Currency)})
	if o.DeliveryMethod != "none" {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Shipping", Amount: display(o.Shipping, o.Currency)})
	}
	if o.Tax > 0 && !o.TaxesIncluded {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Taxes", Amount: display(o.Tax, o.Currency)})
	}
	if o.Fee > 0 {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Payment fee", Amount: display(o.Fee, o.Currency)})
	}
	if o.Tip > 0 {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Tip", Amount: display(o.Tip, o.Currency)})
	}
	sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Total", Amount: display(o.Total, o.Currency), Strong: true})
	if o.BalanceLater > 0 {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Paid now", Amount: display(o.Total-o.BalanceLater, o.Currency)},
			notify.SummaryTotal{Label: "To pay when it ships", Amount: display(o.BalanceLater, o.Currency)})
	}
	return sum
}

func (s *Service) notifyPlaced(ctx context.Context, tx db.TenantTx, id uuid.UUID, name string, o newOrder) error {
	phone := o.Phone
	if phone == "" && o.ShippingAddr != nil {
		phone = o.ShippingAddr.Phone
	}
	// Cash on delivery orders the customer must confirm get the
	// confirmation request on WhatsApp instead (store feature, 39).
	if o.PaymentMethod == "cod" && s.codConfirm != nil && s.codConfirm(ctx, tx) {
		phone = ""
	}
	if !o.NoReceipt && o.HoldReceiptUntil != nil {
		if err := holdReceipt(ctx, tx, id, *o.HoldReceiptUntil); err != nil {
			return err
		}
	} else if !o.NoReceipt {
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "order_confirmation", To: o.Email, Phone: phone, Name: o.Buyer.FirstName, Locale: o.Locale,
			EventID: "order_confirmation:" + id.String(), RelatedType: "order", RelatedID: id.String(), Link: s.statusURL(ctx, o.Token),
			ButtonPath: "orders/" + o.Token, Vars: map[string]string{"order": name, "total": display(o.Total, o.Currency)}, Summary: summaryOf(o)}); err != nil {
			return err
		}
	}
	return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "new_order", Title: "New order " + name,
		Body: display(o.Total, o.Currency), Link: s.adminURL(ctx, "/orders/"+id.String()), Permission: "orders.view",
		Vars: map[string]string{"order": name, "total": display(o.Total, o.Currency)}})
}

func (s *Service) adminURL(ctx context.Context, path string) string {
	if s.cfg.AdminURL == "" {
		return ""
	}
	return strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + current(ctx).Handle + path
}

// attribute credits the order to the buyer's recent WhatsApp conversation.
func (s *Service) attribute(ctx context.Context, tx db.TenantTx, id uuid.UUID, rawPhone string, customerID *uuid.UUID) error {
	if s.chats == nil {
		return nil
	}
	ph, _ := phone.Normalize(rawPhone, current(ctx).Country)
	conv, err := s.chats.ConversationFor(ctx, tx, ph, customerID)
	if err != nil || conv == nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE orders SET conversation_id = $2 WHERE id = $1`, id, *conv)
	return err
}

// bundleLines turns a bundle line into the order's lines (specs-v2/51): the
// bundle itself, a grouping line at no price that ships nothing, and a line
// per component carrying its share of the bundle's price, discounts and
// tax, and the stock. Each component line's price is its share per unit
// rounded up; the rounding goes back as a "bundle" allocation, so the lines
// add up to the bundle's price exactly.
func bundleLines(l checkout.PricedLine, currency string, items map[uuid.UUID]uuid.UUID, locs map[uuid.UUID]uuid.UUID, at int) []newLine {
	props := map[string]string{}
	for k, v := range l.Properties {
		props[k] = v
	}
	props["_bundle_price"] = display(l.UnitPrice, currency)
	vid, pid := l.VariantID, l.ProductID
	out := make([]newLine, 0, 1+len(l.Components))
	out = append(out, newLine{VariantID: &vid, ProductID: &pid, Title: l.ProductTitle, VariantTitle: l.VariantTitle, SKU: l.SKU, Vendor: l.Vendor,
		Image: l.Image, Quantity: l.Quantity, Properties: props, Allocations: []checkout.DiscountAllocation{}, TaxLines: []tax.TaxLine{}})
	gross := checkout.ComponentGross(l, currency)
	shares := checkout.ComponentDiscounts(l, currency)
	for i, c := range l.Components {
		q := max(c.Quantity, 1)
		price := (gross[i] + q - 1) / q
		alloc := append([]checkout.DiscountAllocation{}, shares[i]...)
		disc := int64(0)
		for _, a := range alloc {
			disc += a.Amount
		}
		if round := price*q - gross[i]; round > 0 {
			alloc = append(alloc, checkout.DiscountAllocation{Title: "Bundle", Class: pricing.ClassBundle, Amount: round})
			disc += round
		}
		cvid, cpid := c.VariantID, c.ProductID
		nl := newLine{VariantID: &cvid, ProductID: &cpid, Title: c.ProductTitle, VariantTitle: c.VariantTitle, SKU: c.SKU, Image: c.Image,
			Quantity: q, Price: price, OriginalPrice: max(c.UnitPrice, price), Discount: disc, Allocations: alloc, Tax: c.Tax, TaxLines: c.TaxLines,
			RequiresShipping: c.RequiresShipping, Taxable: c.Taxable, WeightGrams: c.WeightGrams, Parent: at + 1, Properties: map[string]string{}}
		if it, ok := items[c.VariantID]; ok {
			nl.InventoryItemID = &it
			if loc, ok := locs[it]; ok {
				nl.LocationID = &loc
			}
		}
		out = append(out, nl)
	}
	return out
}

// HoldReasonPreorder: a fulfillment order waiting for pre-ordered stock.
const HoldReasonPreorder = "preorder"

// sellingPlan is the order line's snapshot of its plan (nil: none).
func sellingPlan(p *checkout.PreOrderLine) []byte {
	if p == nil {
		return nil
	}
	b, _ := json.Marshal(map[string]any{"category": "pre_order", "plan_id": p.PlanID, "name": p.PlanName,
		"expected_ship_date": p.ExpectedShipDate, "deposit_type": p.DepositType, "deposit": p.Deposit, "balance": p.Balance})
	return b
}

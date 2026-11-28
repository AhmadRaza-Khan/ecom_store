package orders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/pricing"
	"github.com/sooquna/sooquna/internal/tax"
)

// Editing a placed order (the standard order-edit flow): add items, change
// quantities. Stock, fulfillment orders, taxes, totals and the payment
// status follow; the money already received stays, so the order may end up
// owing more (partially paid) or owing a refund (a negative outstanding).

// OrderEditInput is one edit.
type OrderEditInput struct {
	Add         []EditAddLine  `json:"add"`
	SetQuantity []EditQuantity `json:"set_quantity"`
	StaffNote   string         `json:"staff_note"`
}

// EditAddLine adds a catalog variant or a custom item.
type EditAddLine struct {
	VariantID *uuid.UUID  `json:"variant_id,omitempty"`
	Custom    *CustomItem `json:"custom,omitempty"`
	Quantity  int64       `json:"quantity"`
}

// EditQuantity changes a line's quantity; 0 removes it (the line stays on
// the order with quantity 0). It can't go below what was fulfilled or
// refunded.
type EditQuantity struct {
	LineID   uuid.UUID `json:"line_id"`
	Quantity int64     `json:"quantity"`
}

var (
	ErrOrderInvoiced = errs.Conflict("order_invoiced", "This order has an invoice: it can't be edited. Refund it and create a new order instead.")
	errPreview       = errors.New("orders: edit preview")
)

// EditOrder applies an edit. With preview, nothing is saved: the order is
// returned as the edit would leave it.
func (s *Service) EditOrder(ctx context.Context, id uuid.UUID, in OrderEditInput, preview bool) (Order, error) {
	if err := authz.Require(ctx, authz.OrdersEdit); err != nil {
		return Order{}, err
	}
	if len(in.Add) == 0 && len(in.SetQuantity) == 0 {
		return Order{}, fieldErr("add", "required", "Add an item or change a quantity.")
	}
	var out Order
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := s.load(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if o.State == "cancelled" {
			return ErrCancelled
		}
		var invoiced bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invoices WHERE order_id = $1 AND kind = 'invoice')`, id).Scan(&invoiced); err != nil {
			return err
		}
		if invoiced {
			return ErrOrderInvoiced
		}
		var changes []string
		for i, q := range in.SetQuantity {
			c, err := s.setLineQuantity(ctx, tx, id, q, fmt.Sprintf("set_quantity[%d]", i))
			if err != nil {
				return err
			}
			changes = append(changes, c)
		}
		if len(in.Add) > 0 {
			c, err := s.addLines(ctx, tx, id, o, in.Add)
			if err != nil {
				return err
			}
			changes = append(changes, c...)
		}
		if err := s.retax(ctx, tx, id); err != nil {
			return err
		}
		if err := refreshStatuses(ctx, tx, id); err != nil {
			return err
		}
		if preview {
			out, err = s.load(ctx, tx, id, false)
			if err != nil {
				return err
			}
			return errPreview
		}
		msg := "The order was edited."
		if len(changes) > 0 {
			msg = "The order was edited: " + joinChanges(changes) + "."
		}
		if note := clean(in.StaffNote, 500); note != "" {
			msg += " " + note
		}
		if err := event(ctx, tx, id, "edited", msg, map[string]any{"changes": changes}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.edited", ResourceType: "order", ResourceID: id.String(),
			Metadata: map[string]any{"changes": changes}}); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, "order.edited", id); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, "order.updated", id); err != nil {
			return err
		}
		out, err = s.load(ctx, tx, id, false)
		return err
	})
	if errors.Is(err, errPreview) {
		return out, nil
	}
	return out, err
}

func joinChanges(c []string) string {
	out := ""
	for i, x := range c {
		if i > 0 {
			out += "; "
		}
		out += x
	}
	return out
}

// editLine is an order line as the edit sees it.
type editLine struct {
	id                    uuid.UUID
	variantID, productID  *uuid.UUID
	itemID, locationID    *uuid.UUID
	title                 string
	quantity, fulfilled   int64
	refunded              int64
	price                 int64
	allocations           []checkout.DiscountAllocation
	taxable, ships, gcard bool
	bundle                bool // part of a bundle (specs-v2/51): not edited line by line
}

func loadEditLines(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, lineID *uuid.UUID) ([]editLine, error) {
	q := `SELECT id, variant_id, product_id, inventory_item_id, location_id, title, quantity, fulfilled_quantity, refunded_quantity, price,
		discount_allocations, taxable, requires_shipping, gift_card,
		parent_line_id IS NOT NULL OR EXISTS (SELECT 1 FROM order_lines c WHERE c.store_id = order_lines.store_id AND c.parent_line_id = order_lines.id)
		FROM order_lines WHERE order_id = $1 AND ($2::uuid IS NULL OR id = $2)
		ORDER BY position FOR UPDATE`
	rows, err := tx.Query(ctx, q, orderID, lineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []editLine
	for rows.Next() {
		var l editLine
		var alloc []byte
		if err := rows.Scan(&l.id, &l.variantID, &l.productID, &l.itemID, &l.locationID, &l.title, &l.quantity, &l.fulfilled, &l.refunded,
			&l.price, &alloc, &l.taxable, &l.ships, &l.gcard, &l.bundle); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(alloc, &l.allocations)
		out = append(out, l)
	}
	return out, rows.Err()
}

// setLineQuantity changes one line: stock, fulfillment order, and its
// product discounts scaled to the new quantity.
func (s *Service) setLineQuantity(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, in EditQuantity, field string) (string, error) {
	lines, err := loadEditLines(ctx, tx, orderID, &in.LineID)
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", fieldErr(field+".line_id", "unknown", "That line isn't on this order.")
	}
	l := lines[0]
	if l.bundle {
		return "", ErrBundleEdit
	}
	if l.gcard {
		return "", fieldErr(field+".line_id", "invalid", "Gift cards on an order can't be changed: refund them instead.")
	}
	// Items with nothing to send count as fulfilled at once: only refunds
	// hold them.
	floor := l.refunded
	if l.ships {
		floor = max(l.fulfilled, l.refunded)
	}
	if in.Quantity < floor || in.Quantity > 100000 {
		return "", fieldErr(field+".quantity", "invalid",
			fmt.Sprintf("The quantity can't go below %d: that many were already fulfilled or refunded.", floor))
	}
	delta := in.Quantity - l.quantity
	if delta == 0 {
		return l.title + " unchanged", nil
	}
	// Stock: the unfulfilled units are committed at the line's location.
	if l.itemID != nil && l.locationID != nil {
		line := []inventory.Line{{ItemID: *l.itemID, LocationID: *l.locationID, Qty: int(absInt(delta))}}
		if delta > 0 {
			if _, err := s.inventory.CommitDirect(ctx, tx, orderID, line); err != nil {
				return "", stockErr(err)
			}
		} else if err := s.inventory.CancelCommitted(ctx, tx, orderID, line); err != nil {
			return "", err
		}
	}
	if l.ships {
		if err := s.adjustFulfillmentLine(ctx, tx, orderID, l, delta); err != nil {
			return "", err
		}
	}
	// Product discounts per unit stay the same; the order discount share is
	// recomputed with the taxes.
	alloc := scaleProductAllocations(l.allocations, l.quantity, in.Quantity)
	raw, _ := json.Marshal(alloc)
	fulfilled := l.fulfilled
	if !l.ships {
		fulfilled = in.Quantity // nothing to send: done at once, as at placement
	}
	if _, err := tx.Exec(ctx, `UPDATE order_lines SET quantity = $2, discount_allocations = $3, fulfilled_quantity = $4 WHERE id = $1`,
		l.id, in.Quantity, raw, fulfilled); err != nil {
		return "", err
	}
	if in.Quantity == 0 {
		return l.title + " removed", nil
	}
	return fmt.Sprintf("%s quantity %d → %d", l.title, l.quantity, in.Quantity), nil
}

// adjustFulfillmentLine changes what's left to send for a line.
func (s *Service) adjustFulfillmentLine(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, l editLine, delta int64) error {
	var foID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT fl.fulfillment_order_id FROM fulfillment_order_lines fl
		JOIN fulfillment_orders f ON f.store_id = fl.store_id AND f.id = fl.fulfillment_order_id
		WHERE fl.order_line_id = $1 AND f.status IN ('open', 'in_progress', 'on_hold') ORDER BY f.created_at LIMIT 1`, l.id).Scan(&foID)
	if errors.Is(err, pgx.ErrNoRows) {
		if delta < 0 {
			return nil
		}
		foID, err = s.openFulfillmentOrder(ctx, tx, orderID, l.locationID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO fulfillment_order_lines (store_id, fulfillment_order_id, order_line_id, quantity, remaining)
			VALUES ($1, $2, $3, $4, $4)`, tx.StoreID(), foID, l.id, delta)
		return err
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE fulfillment_order_lines SET quantity = quantity + $3, remaining = remaining + $3
		WHERE fulfillment_order_id = $1 AND order_line_id = $2`, foID, l.id, delta); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM fulfillment_order_lines WHERE fulfillment_order_id = $1 AND order_line_id = $2 AND quantity = 0`,
		foID, l.id); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM fulfillment_orders f WHERE f.id = $1
		AND NOT EXISTS (SELECT 1 FROM fulfillment_order_lines fl WHERE fl.store_id = f.store_id AND fl.fulfillment_order_id = f.id)`, foID)
	return err
}

// openFulfillmentOrder finds the order's open fulfillment order at a
// location, or opens one.
func (s *Service) openFulfillmentOrder(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, loc *uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM fulfillment_orders WHERE order_id = $1 AND location_id IS NOT DISTINCT FROM $2 AND status = 'open'
		ORDER BY created_at LIMIT 1`, orderID, loc).Scan(&id)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	var method string
	if err := tx.QueryRow(ctx, `SELECT delivery_method FROM orders WHERE id = $1`, orderID).Scan(&method); err != nil {
		return id, err
	}
	if method == "none" || method == "" {
		method = "shipping"
	}
	id = ids.New()
	_, err = tx.Exec(ctx, `INSERT INTO fulfillment_orders (store_id, id, order_id, location_id, delivery_method) VALUES ($1, $2, $3, $4, $5)`,
		tx.StoreID(), id, orderID, loc, method)
	return id, err
}

// addLines adds catalog variants and custom items.
func (s *Service) addLines(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, o Order, add []EditAddLine) ([]string, error) {
	var vids []uuid.UUID
	for _, a := range add {
		if a.VariantID != nil {
			vids = append(vids, *a.VariantID)
		}
	}
	variants, err := s.catalog.CartVariants(ctx, tx, vids)
	if err != nil {
		return nil, err
	}
	if err := refuseBundles(ctx, tx, vids, "add"); err != nil {
		return nil, err
	}
	var pos int
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(position), -1) + 1 FROM order_lines WHERE order_id = $1`, orderID).Scan(&pos); err != nil {
		return nil, err
	}
	var changes []string
	for i, a := range add {
		field := fmt.Sprintf("add[%d]", i)
		if a.Quantity <= 0 || a.Quantity > 100000 {
			return nil, fieldErr(field+".quantity", "invalid", "Enter a quantity of at least 1.")
		}
		nl := newLine{Quantity: a.Quantity}
		var itemID *uuid.UUID
		switch {
		case a.VariantID != nil && a.Custom == nil:
			v, ok := variants[*a.VariantID]
			if !ok {
				return nil, fieldErr(field+".variant_id", "unknown", "That variant doesn't exist.")
			}
			if v.GiftCard {
				return nil, fieldErr(field+".variant_id", "invalid", "Gift cards can't be added to a placed order.")
			}
			vid, pid := v.VariantID, v.ProductID
			nl.VariantID, nl.ProductID, nl.InventoryItemID = &vid, &pid, v.InventoryItemID
			nl.Title, nl.VariantTitle, nl.SKU, nl.Vendor, nl.Image = v.ProductTitle, v.VariantTitle, v.SKU, v.Vendor, v.Image
			nl.Price, nl.OriginalPrice, nl.Taxable, nl.RequiresShipping, nl.WeightGrams = v.Price, v.Price, v.Taxable, v.RequiresShipping, v.WeightGrams
			if v.CompareAt > v.Price {
				nl.OriginalPrice = v.CompareAt
			}
			itemID = v.InventoryItemID
		case a.Custom != nil && a.VariantID == nil:
			title := clean(a.Custom.Title, 255)
			if title == "" {
				return nil, fieldErr(field+".custom.title", "required", "Enter the item's name.")
			}
			price, err := parseAmount(field+".custom.price", a.Custom.Price, o.Currency)
			if err != nil {
				return nil, err
			}
			nl.Title, nl.Price, nl.OriginalPrice, nl.Taxable, nl.RequiresShipping = title, price, price, a.Custom.Taxable, a.Custom.RequiresShipping
			nl.WeightGrams = max(a.Custom.WeightGrams, 0)
		default:
			return nil, fieldErr(field, "invalid", "Give a variant_id or a custom item.")
		}
		lineID := ids.New()
		var loc *uuid.UUID
		if itemID != nil {
			committed, err := s.inventory.CommitDirect(ctx, tx, orderID, []inventory.Line{{ItemID: *itemID, Qty: int(a.Quantity)}})
			if err != nil {
				return nil, stockErr(err)
			}
			if len(committed) > 0 {
				loc = &committed[0].LocationID
			}
		}
		if loc == nil {
			if loc, err = s.defaultLocation(ctx, tx); err != nil {
				return nil, err
			}
		}
		fulfilled := int64(0)
		if !nl.RequiresShipping {
			fulfilled = nl.Quantity
		}
		if _, err := tx.Exec(ctx, `INSERT INTO order_lines (store_id, id, order_id, position, variant_id, product_id, inventory_item_id, location_id,
			title, variant_title, sku, vendor, image, quantity, price, original_price, requires_shipping, taxable, weight_grams, fulfilled_quantity)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`,
			tx.StoreID(), lineID, orderID, pos+i, nl.VariantID, nl.ProductID, nl.InventoryItemID, loc, nl.Title, nl.VariantTitle, nl.SKU,
			nl.Vendor, nl.Image, nl.Quantity, nl.Price, nl.OriginalPrice, nl.RequiresShipping, nl.Taxable, nl.WeightGrams, fulfilled); err != nil {
			return nil, err
		}
		if nl.RequiresShipping {
			foID, err := s.openFulfillmentOrder(ctx, tx, orderID, loc)
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO fulfillment_order_lines (store_id, fulfillment_order_id, order_line_id, quantity, remaining)
				VALUES ($1, $2, $3, $4, $4)`, tx.StoreID(), foID, lineID, nl.Quantity); err != nil {
				return nil, err
			}
		}
		changes = append(changes, fmt.Sprintf("%d × %s added", nl.Quantity, nl.Title))
	}
	return changes, nil
}

// retax recomputes the lines' discounts and taxes and the order's totals
// from its lines (current tax rates). Shipping, tip and payment fee stay;
// the order discount keeps its amount (capped at the new subtotal).
func (s *Service) retax(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	lines, err := loadEditLines(ctx, tx, orderID, nil)
	if err != nil {
		return err
	}
	var currency string
	var subtotal, orderDisc, shipping, oldTax, total int64
	var shipAddr []byte
	var shipLine []byte
	var exempt bool
	var included bool
	if err := tx.QueryRow(ctx, `SELECT o.currency, o.subtotal, o.order_discount, o.total_shipping, o.total_tax, o.total, o.taxes_included,
		o.shipping_address, o.shipping_line, coalesce(c.tax_exempt, false)
		FROM orders o LEFT JOIN customers c ON c.store_id = o.store_id AND c.id = o.customer_id WHERE o.id = $1`, orderID).
		Scan(&currency, &subtotal, &orderDisc, &shipping, &oldTax, &total, &included, &shipAddr, &shipLine, &exempt); err != nil {
		return err
	}
	var addr struct {
		CountryCode  string `json:"country_code"`
		ProvinceCode string `json:"province_code"`
	}
	_ = json.Unmarshal(shipAddr, &addr)
	country := addr.CountryCode
	if country == "" {
		country = current(ctx).Country
	}
	var vids []uuid.UUID
	for _, l := range lines {
		if l.variantID != nil {
			vids = append(vids, *l.variantID)
		}
	}
	variants, err := s.catalog.CartVariants(ctx, tx, vids)
	if err != nil {
		return err
	}
	newSubtotal, productDisc := int64(0), int64(0)
	tin := tax.Input{Currency: currency, Country: country, Region: addr.ProvinceCode, CustomerExempt: exempt}
	productOf := make([]int64, len(lines))
	orderTitle := "Order discount"
	for i, l := range lines {
		for _, a := range l.allocations {
			if a.Class == pricing.ClassOrder && a.Title != "" {
				orderTitle = a.Title
			}
		}
		pd := productAllocation(l.allocations)
		productOf[i] = pd
		newSubtotal += l.price*l.quantity - pd
		productDisc += pd - bundleRounding(l.allocations)
		tl := tax.Line{Key: strconv.Itoa(i), Quantity: l.quantity, UnitPrice: l.price, Discount: pd, Taxable: l.taxable}
		if l.productID != nil {
			tl.ProductID = *l.productID
		}
		if l.variantID != nil {
			if v, ok := variants[*l.variantID]; ok {
				tl.TaxCode = v.TaxCode
			}
		}
		if l.gcard {
			tl.TaxCode = "exempt"
		}
		tin.Lines = append(tin.Lines, tl)
	}
	newOrderDisc := min(orderDisc, newSubtotal)
	tin.OrderDiscount = newOrderDisc
	if shipping > 0 {
		var sl struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(shipLine, &sl)
		tin.Shipping = []tax.ShippingLine{{Key: "shipping", Title: sl.Title, Amount: shipping}}
	}
	tr, err := s.tax.Calculate(ctx, tx, time.Now(), tin)
	if err != nil {
		return err
	}
	for i, l := range lines {
		if i >= len(tr.Lines) {
			break
		}
		r := tr.Lines[i]
		alloc := []checkout.DiscountAllocation{}
		for _, a := range l.allocations {
			if a.Class != pricing.ClassOrder {
				alloc = append(alloc, a)
			}
		}
		if share := r.Discount - productOf[i]; share > 0 {
			alloc = append(alloc, checkout.DiscountAllocation{Title: orderTitle, Class: pricing.ClassOrder, Amount: share})
		}
		rawAlloc, _ := json.Marshal(alloc)
		taxLines := r.TaxLines
		if taxLines == nil {
			taxLines = []tax.TaxLine{}
		}
		rawTax, _ := json.Marshal(taxLines)
		if _, err := tx.Exec(ctx, `UPDATE order_lines SET total_discount = $2, discount_allocations = $3, tax = $4, tax_lines = $5 WHERE id = $1`,
			l.id, r.Discount, rawAlloc, r.Tax, rawTax); err != nil {
			return err
		}
	}
	summary := tr.Summary
	if summary == nil {
		summary = []tax.TaxLine{}
	}
	rawSummary, _ := json.Marshal(summary)
	// Totals move by the difference, so tip and payment fee stay as they were.
	newTotal := total + (newSubtotal - subtotal) - (newOrderDisc - orderDisc)
	if !tr.PricesIncludeTax {
		newTotal += tr.Tax - oldTax
	}
	_, err = tx.Exec(ctx, `UPDATE orders SET subtotal = $2, order_discount = $3, total_discounts = $4, total_tax = $5, tax_lines = $6,
		taxes_included = $7, total = $8 WHERE id = $1`,
		orderID, newSubtotal, newOrderDisc, productDisc+newOrderDisc, tr.Tax, rawSummary, tr.PricesIncludeTax, newTotal)
	return err
}

// bundleRounding is a bundle component's rounding (not a discount).
func bundleRounding(alloc []checkout.DiscountAllocation) int64 {
	var n int64
	for _, a := range alloc {
		if a.Class == pricing.ClassBundle {
			n += a.Amount
		}
	}
	return n
}

// ErrBundleEdit: bundle lines change as a whole (refund or cancel instead).
var ErrBundleEdit = errs.Invalid("invalid_bundle_edit", "Items in a bundle can't be changed one by one. Refund or cancel the bundle instead.",
	errs.FieldError{Field: "set_quantity", Code: "bundle", Message: "Items in a bundle can't be changed one by one."})

func productAllocation(alloc []checkout.DiscountAllocation) int64 {
	var n int64
	for _, a := range alloc {
		if a.Class != pricing.ClassOrder {
			n += a.Amount
		}
	}
	return n
}

// scaleProductAllocations keeps product discounts per unit: they scale with
// the quantity. Order discount shares are dropped (retax recomputes them).
func scaleProductAllocations(alloc []checkout.DiscountAllocation, from, to int64) []checkout.DiscountAllocation {
	out := []checkout.DiscountAllocation{}
	for _, a := range alloc {
		if a.Class == pricing.ClassOrder || from == 0 {
			continue
		}
		a.Amount = a.Amount * to / from
		out = append(out, a)
	}
	return out
}

func stockErr(err error) error {
	if ie := (*inventory.InsufficientError)(nil); errors.As(err, &ie) {
		return ie.AsProblem()
	}
	return err
}

func absInt(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// refuseBundles: bundles and boxes are sold through checkout, where they
// become their items (specs-v2/51); a draft or an edit would sell them
// without taking their items' stock.
func refuseBundles(ctx context.Context, tx db.TenantTx, variantIDs []uuid.UUID, field string) error {
	if len(variantIDs) == 0 {
		return nil
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1) AND p.kind <> 'standard'`, variantIDs).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fieldErr(field, "bundle", "Bundles are sold through checkout. Add their items instead.")
	}
	return nil
}

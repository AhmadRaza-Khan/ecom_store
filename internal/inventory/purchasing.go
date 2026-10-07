package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/inventory/inventorydb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/money"
	"github.com/ecom-platform/ecom/internal/platform/pdf"
)

var (
	ErrSupplierNotFound = errs.NotFound("supplier_not_found", "Supplier not found.")
	ErrPONotFound       = errs.NotFound("purchase_order_not_found", "Purchase order not found.")
)

// ---------- suppliers ----------

type Contact struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
}

type SupplierInput struct {
	Name     string  `json:"name"`
	Contact  Contact `json:"contact"`
	Address  Address `json:"address"`
	Currency string  `json:"currency"`
	Notes    string  `json:"notes"`
	Version  int32   `json:"version"`
}

type Supplier struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Contact  Contact   `json:"contact"`
	Address  Address   `json:"address"`
	Currency string    `json:"currency"`
	Notes    string    `json:"notes"`
	Version  int32     `json:"version"`
}

func supplierView(s inventorydb.Supplier) Supplier {
	out := Supplier{ID: s.ID, Name: s.Name, Currency: s.Currency, Notes: s.Notes, Version: s.Version}
	_ = json.Unmarshal(s.Contact, &out.Contact)
	_ = json.Unmarshal(s.Address, &out.Address)
	return out
}

func (in *SupplierInput) validate(ctx context.Context) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return fieldErr("name", "required", "Enter a supplier name.")
	}
	in.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	if in.Currency == "" {
		in.Currency = current(ctx).Currency
	}
	if !money.Currency(in.Currency).Valid() {
		return fieldErr("currency", "invalid", "Unknown currency.")
	}
	return nil
}

func (s *Service) Suppliers(ctx context.Context) ([]Supplier, error) {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return nil, err
	}
	out := []Supplier{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *inventorydb.Queries) error {
		rows, err := q.ListSuppliers(ctx)
		for _, r := range rows {
			out = append(out, supplierView(r))
		}
		return err
	})
	return out, err
}

func (s *Service) SaveSupplier(ctx context.Context, id *uuid.UUID, in SupplierInput) (Supplier, error) {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return Supplier{}, err
	}
	if err := in.validate(ctx); err != nil {
		return Supplier{}, err
	}
	contact, _ := json.Marshal(in.Contact)
	addr, _ := json.Marshal(in.Address)
	var out Supplier
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		var r inventorydb.Supplier
		var err error
		action := "supplier.created"
		if id == nil {
			r, err = q.InsertSupplier(ctx, inventorydb.InsertSupplierParams{StoreID: tx.StoreID(), ID: ids.New(), Name: in.Name, Contact: contact,
				Address: addr, Currency: in.Currency, Notes: strings.TrimSpace(in.Notes)})
		} else {
			action = "supplier.updated"
			r, err = q.UpdateSupplier(ctx, inventorydb.UpdateSupplierParams{ID: *id, Name: in.Name, Contact: contact, Address: addr,
				Currency: in.Currency, Notes: strings.TrimSpace(in.Notes), Version: in.Version})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.Conflict("version_conflict", "This supplier was changed by someone else.")
			}
		}
		if isUnique(err) {
			return fieldErr("name", "taken", "Another supplier has this name.")
		}
		if err != nil {
			return err
		}
		out = supplierView(r)
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "supplier", ResourceID: r.ID.String(), Metadata: map[string]any{"name": r.Name}})
	})
	return out, err
}

func (s *Service) DeleteSupplier(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		n, err := q.DeleteSupplier(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.Invalid("supplier_in_use", "This supplier has purchase orders and can't be deleted.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "supplier.deleted", ResourceType: "supplier", ResourceID: id.String()})
	})
}

// ---------- purchase orders ----------

type POInput struct {
	SupplierID    *uuid.UUID  `json:"supplier_id"`
	DestinationID uuid.UUID   `json:"destination_location_id"`
	Currency      string      `json:"currency"`
	PaymentTerms  string      `json:"payment_terms"`
	ExpectedAt    *time.Time  `json:"expected_at"`
	ShippingCost  string      `json:"shipping_cost"`
	Reference     string      `json:"reference"`
	Notes         string      `json:"notes"`
	Lines         []LineInput `json:"lines"`
	Version       int32       `json:"version"`
}

type PurchaseOrder struct {
	ID            uuid.UUID  `json:"id"`
	Number        int64      `json:"number"`
	Name          string     `json:"name"` // "#PO1001"
	SupplierID    *uuid.UUID `json:"supplier_id"`
	SupplierName  string     `json:"supplier_name,omitempty"`
	DestinationID uuid.UUID  `json:"destination_location_id"`
	DestName      string     `json:"destination_name,omitempty"`
	Status        string     `json:"status"`
	Currency      string     `json:"currency"`
	PaymentTerms  string     `json:"payment_terms"`
	ExpectedAt    *time.Time `json:"expected_at"`
	ShippingCost  string     `json:"shipping_cost"`
	Reference     string     `json:"reference"`
	Notes         string     `json:"notes"`
	OrderedAt     *time.Time `json:"ordered_at"`
	TotalQty      int64      `json:"total_qty"`
	ReceivedQty   int64      `json:"received_qty"`
	Subtotal      string     `json:"subtotal,omitempty"`
	Total         string     `json:"total,omitempty"`
	Lines         []DocLine  `json:"lines,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	Version       int32      `json:"version"`
}

func poView(p inventorydb.PurchaseOrder) PurchaseOrder {
	return PurchaseOrder{ID: p.ID, Number: p.Number, Name: fmt.Sprintf("#PO%d", p.Number), SupplierID: p.SupplierID, DestinationID: p.DestinationLocationID,
		Status: string(p.Status), Currency: p.Currency, PaymentTerms: p.PaymentTerms, ExpectedAt: fromDate(p.ExpectedAt),
		ShippingCost: formatMoney(p.ShippingCost, p.Currency), Reference: p.Reference, Notes: p.Notes, OrderedAt: p.OrderedAt,
		CreatedAt: p.CreatedAt, Version: p.Version}
}

type parsedPO struct {
	currency string
	shipping int64
	costs    []int64
}

func (in *POInput) validate(ctx context.Context) (parsedPO, error) {
	var p parsedPO
	if err := requireLocation(ctx, in.DestinationID); err != nil {
		return p, err
	}
	if err := validateLines(in.Lines); err != nil {
		return p, err
	}
	p.currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	if p.currency == "" {
		p.currency = current(ctx).Currency
	}
	if !money.Currency(p.currency).Valid() {
		return p, fieldErr("currency", "invalid", "Unknown currency.")
	}
	parse := func(field, v string) (int64, error) {
		if strings.TrimSpace(v) == "" {
			return 0, nil
		}
		m, err := money.Parse(v, p.currency)
		if err != nil || m.Amount < 0 {
			return 0, fieldErr(field, "invalid", "Enter a valid amount.")
		}
		return m.Amount, nil
	}
	var err error
	if p.shipping, err = parse("shipping_cost", in.ShippingCost); err != nil {
		return p, err
	}
	for i, l := range in.Lines {
		c, err := parse(fmt.Sprintf("lines[%d].cost", i), l.Cost)
		if err != nil {
			return p, err
		}
		p.costs = append(p.costs, c)
	}
	in.PaymentTerms, in.Reference, in.Notes = strings.TrimSpace(in.PaymentTerms), strings.TrimSpace(in.Reference), strings.TrimSpace(in.Notes)
	return p, nil
}

func writePOLines(ctx context.Context, tx db.TenantTx, q *inventorydb.Queries, id uuid.UUID, lines []LineInput, costs []int64) error {
	if err := q.DeletePurchaseOrderLines(ctx, id); err != nil {
		return err
	}
	for i, l := range lines {
		if err := q.InsertPurchaseOrderLine(ctx, inventorydb.InsertPurchaseOrderLineParams{StoreID: tx.StoreID(), ID: ids.New(), PurchaseOrderID: id,
			InventoryItemID: l.ItemID, Qty: int32(l.Qty), Cost: costs[i], Position: int32(i + 1)}); err != nil { //nolint:gosec // validated
			return fkErr(err)
		}
	}
	return nil
}

func (s *Service) CreatePurchaseOrder(ctx context.Context, in POInput) (PurchaseOrder, error) {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return PurchaseOrder{}, err
	}
	p, err := in.validate(ctx)
	if err != nil {
		return PurchaseOrder{}, err
	}
	var id uuid.UUID
	err = s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		n, err := nextNumber(ctx, tx, "purchase_order")
		if err != nil {
			return err
		}
		e, _ := authz.FromContext(ctx)
		po, err := q.InsertPurchaseOrder(ctx, inventorydb.InsertPurchaseOrderParams{StoreID: tx.StoreID(), ID: ids.New(), Number: n,
			SupplierID: in.SupplierID, DestinationLocationID: in.DestinationID, Currency: p.currency, PaymentTerms: in.PaymentTerms,
			ExpectedAt: toDate(in.ExpectedAt), ShippingCost: p.shipping, Reference: in.Reference, Notes: in.Notes, CreatedBy: &e.UserID})
		if err != nil {
			return fkErr(err)
		}
		id = po.ID
		if err := writePOLines(ctx, tx, q, po.ID, in.Lines, p.costs); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "purchase_order.created", ResourceType: "purchase_order", ResourceID: po.ID.String(),
			Metadata: map[string]any{"number": po.Number, "lines": len(in.Lines)}})
	})
	if err != nil {
		return PurchaseOrder{}, err
	}
	return s.GetPurchaseOrder(ctx, id)
}

func (s *Service) UpdatePurchaseOrder(ctx context.Context, id uuid.UUID, in POInput) (PurchaseOrder, error) {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return PurchaseOrder{}, err
	}
	p, err := in.validate(ctx)
	if err != nil {
		return PurchaseOrder{}, err
	}
	err = s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		cur, err := q.GetPurchaseOrderForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPONotFound
		}
		if err != nil {
			return err
		}
		if cur.Status != inventorydb.PurchaseOrderStatusDraft {
			return errs.Invalid("purchase_order_not_draft", "Only draft purchase orders can be edited.")
		}
		if _, err := q.UpdatePurchaseOrder(ctx, inventorydb.UpdatePurchaseOrderParams{ID: id, SupplierID: in.SupplierID, DestinationLocationID: in.DestinationID,
			Currency: p.currency, PaymentTerms: in.PaymentTerms, ExpectedAt: toDate(in.ExpectedAt), ShippingCost: p.shipping, Reference: in.Reference,
			Notes: in.Notes, Version: in.Version}); errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This purchase order was changed by someone else.")
		} else if err != nil {
			return fkErr(err)
		}
		if err := writePOLines(ctx, tx, q, id, in.Lines, p.costs); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "purchase_order.updated", ResourceType: "purchase_order", ResourceID: id.String()})
	})
	if err != nil {
		return PurchaseOrder{}, err
	}
	return s.GetPurchaseOrder(ctx, id)
}

func (s *Service) GetPurchaseOrder(ctx context.Context, id uuid.UUID) (PurchaseOrder, error) {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return PurchaseOrder{}, err
	}
	var out PurchaseOrder
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		po, err := q.GetPurchaseOrder(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !allowedLocation(ctx, po.DestinationLocationID)) {
			return ErrPONotFound
		}
		if err != nil {
			return err
		}
		out = poView(po)
		if po.SupplierID != nil {
			if sup, err := q.GetSupplier(ctx, *po.SupplierID); err == nil {
				out.SupplierName = sup.Name
			}
		}
		if l, err := q.GetLocation(ctx, po.DestinationLocationID); err == nil {
			out.DestName = l.Name
		}
		out.Lines, err = docLines(ctx, tx, `SELECT x.id, x.inventory_item_id, x.qty, x.received_qty, x.rejected_qty, x.cost FROM purchase_order_lines x WHERE x.purchase_order_id = $1`, id, po.Currency)
		if err != nil {
			return err
		}
		var sub int64
		var subErr error
		rows, err := tx.Query(ctx, `SELECT qty, cost FROM purchase_order_lines WHERE purchase_order_id = $1`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var qty int32
			var cost int64
			if subErr = rows.Scan(&qty, &cost); subErr != nil {
				break
			}
			sub += int64(qty) * cost
		}
		rows.Close()
		if subErr != nil {
			return subErr
		}
		for _, l := range out.Lines {
			out.TotalQty += int64(l.Qty)
			out.ReceivedQty += int64(l.Received)
		}
		out.Subtotal, out.Total = formatMoney(sub, po.Currency), formatMoney(sub+po.ShippingCost, po.Currency)
		return nil
	})
	return out, err
}

type POList struct {
	Data    []PurchaseOrder `json:"data"`
	HasMore bool            `json:"has_more"`
}

func (s *Service) ListPurchaseOrders(ctx context.Context, status string, limit, offset int) (POList, error) {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return POList{}, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	p := inventorydb.ListPurchaseOrdersParams{Lim: int32(limit + 1), Off: int32(max(offset, 0))} //nolint:gosec // clamped
	if status != "" {
		st := inventorydb.PurchaseOrderStatus(status)
		if !st.Valid() {
			return POList{}, errs.Invalid("invalid_status", "Unknown status.")
		}
		p.Status = &st
	}
	out := POList{Data: []PurchaseOrder{}}
	err := s.inStore(ctx, func(_ db.TenantTx, q *inventorydb.Queries) error {
		rows, err := q.ListPurchaseOrders(ctx, p)
		if len(rows) > limit {
			rows, out.HasMore = rows[:limit], true
		}
		for _, r := range rows {
			if !allowedLocation(ctx, r.DestinationLocationID) {
				continue
			}
			po := PurchaseOrder{ID: r.ID, Number: r.Number, Name: fmt.Sprintf("#PO%d", r.Number), SupplierID: r.SupplierID,
				DestinationID: r.DestinationLocationID, DestName: r.DestinationName, Status: string(r.Status), Currency: r.Currency,
				ExpectedAt: fromDate(r.ExpectedAt), Reference: r.Reference, OrderedAt: r.OrderedAt, TotalQty: r.TotalQty, ReceivedQty: r.ReceivedQty,
				CreatedAt: r.CreatedAt, Version: r.Version, ShippingCost: formatMoney(r.ShippingCost, r.Currency)}
			if r.SupplierName != nil {
				po.SupplierName = *r.SupplierName
			}
			out.Data = append(out.Data, po)
		}
		return err
	})
	return out, err
}

func (s *Service) poAction(ctx context.Context, id uuid.UUID, action string,
	fn func(tx db.TenantTx, q *inventorydb.Queries, po inventorydb.PurchaseOrder, lines []inventorydb.PurchaseOrderLine) error) (PurchaseOrder, error) {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return PurchaseOrder{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		po, err := q.GetPurchaseOrderForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPONotFound
		}
		if err != nil {
			return err
		}
		if err := requireLocation(ctx, po.DestinationLocationID); err != nil {
			return err
		}
		lines, err := q.PurchaseOrderLines(ctx, id)
		if err != nil {
			return err
		}
		if err := fn(tx, q, po, lines); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "purchase_order", ResourceID: id.String(), Metadata: map[string]any{"number": po.Number}})
	})
	if err != nil {
		return PurchaseOrder{}, err
	}
	return s.GetPurchaseOrder(ctx, id)
}

// MarkOrdered sends the PO: its quantities become incoming at the destination.
func (s *Service) MarkOrdered(ctx context.Context, id uuid.UUID) (PurchaseOrder, error) {
	return s.poAction(ctx, id, "purchase_order.ordered", func(tx db.TenantTx, q *inventorydb.Queries, po inventorydb.PurchaseOrder, lines []inventorydb.PurchaseOrderLine) error {
		if po.Status != inventorydb.PurchaseOrderStatusDraft {
			return errs.Invalid("purchase_order_not_draft", "This purchase order was already ordered.")
		}
		var changes []Change
		for _, l := range lines {
			changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: po.DestinationLocationID, State: Incoming, Delta: int(l.Qty),
				Reason: "received", RefType: "purchase_order", RefID: po.ID.String(), Note: "ordered"})
		}
		if _, err := s.Apply(ctx, tx, changes); err != nil {
			return err
		}
		_, err := q.SetPurchaseOrderStatus(ctx, inventorydb.SetPurchaseOrderStatusParams{ID: po.ID, Status: inventorydb.PurchaseOrderStatusOrdered})
		return err
	})
}

type POReceiveInput struct {
	Lines      []ReceiveLine `json:"lines"`
	UpdateCost bool          `json:"update_cost"` // weighted average cost onto the variant
}

// ReceivePurchaseOrder books accepted units into available (rejected ones go
// back to the supplier and leave incoming).
func (s *Service) ReceivePurchaseOrder(ctx context.Context, id uuid.UUID, in POReceiveInput) (PurchaseOrder, error) {
	return s.poAction(ctx, id, "purchase_order.received", func(tx db.TenantTx, q *inventorydb.Queries, po inventorydb.PurchaseOrder, lines []inventorydb.PurchaseOrderLine) error {
		if po.Status != inventorydb.PurchaseOrderStatusOrdered && po.Status != inventorydb.PurchaseOrderStatusPartiallyReceived {
			return errs.Invalid("purchase_order_not_ordered", "Mark the purchase order as ordered before receiving.")
		}
		byID := map[uuid.UUID]inventorydb.PurchaseOrderLine{}
		for _, l := range lines {
			byID[l.ID] = l
		}
		ref := po.ID.String()
		var changes []Change
		for i, r := range in.Lines {
			l, ok := byID[r.LineID]
			if !ok || r.Accepted < 0 || r.Rejected < 0 || r.Accepted+r.Rejected == 0 {
				return fieldErr(fmt.Sprintf("lines[%d]", i), "invalid", "Enter quantities for a line of this purchase order.")
			}
			if int32(r.Accepted+r.Rejected) > l.Qty-l.ReceivedQty-l.RejectedQty { //nolint:gosec // bounded
				return fieldErr(fmt.Sprintf("lines[%d]", i), "too_many", "More than the remaining quantity.")
			}
			if in.UpdateCost && r.Accepted > 0 && po.Currency == current(ctx).Currency {
				if err := updateAverageCost(ctx, tx, l.InventoryItemID, l.Cost, r.Accepted); err != nil {
					return err
				}
			}
			changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: po.DestinationLocationID, State: Incoming, Delta: -(r.Accepted + r.Rejected),
				Reason: "received", RefType: "purchase_order", RefID: ref})
			if r.Accepted > 0 {
				changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: po.DestinationLocationID, State: Available, Delta: r.Accepted,
					Reason: "received", RefType: "purchase_order", RefID: ref})
			}
			if err := q.ReceivePurchaseOrderLine(ctx, inventorydb.ReceivePurchaseOrderLineParams{ID: l.ID, ReceivedQty: int32(r.Accepted), RejectedQty: int32(r.Rejected)}); err != nil { //nolint:gosec // bounded
				return err
			}
			l.ReceivedQty += int32(r.Accepted) //nolint:gosec // bounded
			l.RejectedQty += int32(r.Rejected) //nolint:gosec // bounded
			byID[l.ID] = l
		}
		if _, err := s.Apply(ctx, tx, changes); err != nil {
			return err
		}
		status := inventorydb.PurchaseOrderStatusReceived
		for _, l := range byID {
			if l.ReceivedQty+l.RejectedQty < l.Qty {
				status = inventorydb.PurchaseOrderStatusPartiallyReceived
			}
		}
		_, err := q.SetPurchaseOrderStatus(ctx, inventorydb.SetPurchaseOrderStatusParams{ID: po.ID, Status: status})
		return err
	})
}

// updateAverageCost: new cost = (old cost × units on hand + PO cost × received)
// / (on hand + received), rounded half to even. A variant without a cost (or
// with nothing on hand) takes the PO cost.
func updateAverageCost(ctx context.Context, tx db.TenantTx, itemID uuid.UUID, unitCost int64, received int) error {
	var variantID uuid.UUID
	var oldCost *int64
	var onHand int64
	if err := tx.QueryRow(ctx, `SELECT v.id, v.cost, coalesce((SELECT sum(available + committed + reserved + damaged + safety_stock + quality_control)
		FROM inventory_levels WHERE inventory_item_id = i.id), 0) FROM inventory_items i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
		WHERE i.id = $1 FOR UPDATE OF v`, itemID).Scan(&variantID, &oldCost, &onHand); err != nil {
		return err
	}
	newCost := unitCost
	if oldCost != nil && onHand > 0 {
		m := money.Money{Amount: *oldCost*onHand + unitCost*int64(received), Currency: money.Currency(current(ctx).Currency)}
		r, err := m.MulRatio(1, onHand+int64(received))
		if err != nil {
			return err
		}
		newCost = r.Amount
	}
	_, err := tx.Exec(ctx, `UPDATE variants SET cost = $2, version = version + 1 WHERE id = $1`, variantID, newCost)
	return err
}

// ClosePurchaseOrder stops receiving: what's still incoming is dropped.
// Drafts become cancelled.
func (s *Service) ClosePurchaseOrder(ctx context.Context, id uuid.UUID) (PurchaseOrder, error) {
	return s.poAction(ctx, id, "purchase_order.closed", func(tx db.TenantTx, q *inventorydb.Queries, po inventorydb.PurchaseOrder, lines []inventorydb.PurchaseOrderLine) error {
		status := inventorydb.PurchaseOrderStatusClosed
		switch po.Status {
		case inventorydb.PurchaseOrderStatusDraft:
			status = inventorydb.PurchaseOrderStatusCancelled
		case inventorydb.PurchaseOrderStatusOrdered, inventorydb.PurchaseOrderStatusPartiallyReceived:
			var changes []Change
			for _, l := range lines {
				if rem := int(l.Qty - l.ReceivedQty - l.RejectedQty); rem > 0 {
					changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: po.DestinationLocationID, State: Incoming, Delta: -rem,
						Reason: "other", RefType: "purchase_order", RefID: po.ID.String(), Note: "purchase order closed"})
				}
			}
			if _, err := s.Apply(ctx, tx, changes); err != nil {
				return err
			}
			if po.Status == inventorydb.PurchaseOrderStatusOrdered {
				status = inventorydb.PurchaseOrderStatusCancelled
			}
		default:
			return errs.Invalid("purchase_order_closed", "This purchase order is already closed.")
		}
		_, err := q.SetPurchaseOrderStatus(ctx, inventorydb.SetPurchaseOrderStatusParams{ID: po.ID, Status: status})
		return err
	})
}

func (s *Service) DeletePurchaseOrder(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.PurchaseOrdersManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		n, err := q.DeletePurchaseOrder(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.Invalid("purchase_order_not_draft", "Only drafts can be deleted; close ordered purchase orders instead.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "purchase_order.deleted", ResourceType: "purchase_order", ResourceID: id.String()})
	})
}

// ---------- PDF ----------

var poTemplate = template.Must(template.New("po").Parse(`<!doctype html>
<html lang="{{.Lang}}" dir="{{.Dir}}"><head><meta charset="utf-8"><style>
body{font-family:"Noto Sans Arabic","Noto Sans","DejaVu Sans",sans-serif;font-size:12px;color:#1c1917;margin:0}
h1{font-size:22px;margin:0 0 4px}.muted{color:#78716c}.grid{display:flex;gap:24px;margin:20px 0}.grid>div{flex:1}
table{width:100%;border-collapse:collapse;margin-top:12px}th,td{padding:6px 8px;border-bottom:1px solid #e7e5e4;text-align:start}
th{background:#f5f5f4;font-size:11px;text-transform:uppercase}.num{text-align:end}.totals td{border:0}.totals .label{text-align:end}
.ltr{direction:ltr;unicode-bidi:embed}
</style></head><body>
<div style="display:flex;justify-content:space-between"><div><h1>{{.T.title}} {{.PO.Name}}</h1><div class="muted">{{.Store}}</div></div>
<div class="muted">{{.T.status}}: {{.PO.Status}}<br>{{.T.created}}: {{.Created}}{{if .Expected}}<br>{{.T.expected}}: {{.Expected}}{{end}}</div></div>
<div class="grid">
 <div><strong>{{.T.supplier}}</strong><br>{{if .Supplier}}{{.Supplier.Name}}<br>{{.Supplier.Contact.Name}} {{.Supplier.Contact.Email}} <span class="ltr">{{.Supplier.Contact.Phone}}</span>{{else}}—{{end}}</div>
 <div><strong>{{.T.ship_to}}</strong><br>{{.PO.DestName}}{{range .DestLines}}<br>{{.}}{{end}}</div>
 <div><strong>{{.T.terms}}</strong><br>{{if .PO.PaymentTerms}}{{.PO.PaymentTerms}}{{else}}—{{end}}{{if .PO.Reference}}<br>{{.T.reference}}: {{.PO.Reference}}{{end}}</div>
</div>
<table><thead><tr><th>{{.T.product}}</th><th>SKU</th><th class="num">{{.T.qty}}</th><th class="num">{{.T.cost}}</th><th class="num">{{.T.total}}</th></tr></thead><tbody>
{{range .Lines}}<tr><td>{{.Title}}</td><td class="ltr">{{.SKU}}</td><td class="num">{{.Qty}}</td><td class="num ltr">{{.Cost}}</td><td class="num ltr">{{.Total}}</td></tr>{{end}}
</tbody></table>
<table class="totals"><tr><td class="label">{{.T.subtotal}}</td><td class="num ltr" style="width:140px">{{.PO.Subtotal}} {{.PO.Currency}}</td></tr>
<tr><td class="label">{{.T.shipping}}</td><td class="num ltr">{{.PO.ShippingCost}} {{.PO.Currency}}</td></tr>
<tr><td class="label"><strong>{{.T.total}}</strong></td><td class="num ltr"><strong>{{.PO.Total}} {{.PO.Currency}}</strong></td></tr></table>
{{if .PO.Notes}}<p><strong>{{.T.notes}}</strong><br>{{.PO.Notes}}</p>{{end}}
</body></html>`))

var poLabels = map[string]map[string]string{
	"en": {"title": "Purchase order", "status": "Status", "created": "Date", "expected": "Expected", "supplier": "Supplier", "ship_to": "Ship to",
		"terms": "Payment terms", "reference": "Reference", "product": "Product", "qty": "Qty", "cost": "Unit cost", "total": "Total",
		"subtotal": "Subtotal", "shipping": "Shipping", "notes": "Notes"},
	"ar": {"title": "أمر شراء", "status": "الحالة", "created": "التاريخ", "expected": "التاريخ المتوقع", "supplier": "المورّد", "ship_to": "الشحن إلى",
		"terms": "شروط الدفع", "reference": "المرجع", "product": "المنتج", "qty": "الكمية", "cost": "سعر الوحدة", "total": "الإجمالي",
		"subtotal": "المجموع الفرعي", "shipping": "الشحن", "notes": "ملاحظات"},
}

// PurchaseOrderPDF renders the PO in the store's primary language.
func (s *Service) PurchaseOrderPDF(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	po, err := s.GetPurchaseOrder(ctx, id)
	if err != nil {
		return nil, "", err
	}
	sc := current(ctx)
	lang := "en"
	if strings.HasPrefix(sc.PrimaryLocale, "ar") {
		lang = "ar"
	}
	data := map[string]any{"Lang": lang, "Dir": map[string]string{"en": "ltr", "ar": "rtl"}[lang], "T": poLabels[lang], "PO": po, "Store": sc.Name,
		"Created": po.CreatedAt.Format("2006-01-02")}
	if po.ExpectedAt != nil {
		data["Expected"] = po.ExpectedAt.Format("2006-01-02")
	}
	if po.SupplierID != nil {
		sups, err := s.Suppliers(ctx)
		if err != nil {
			return nil, "", err
		}
		for _, sp := range sups {
			if sp.ID == *po.SupplierID {
				data["Supplier"] = sp
			}
		}
	}
	if loc, err := s.Location(ctx, po.DestinationID); err == nil {
		lang, _ := data["Lang"].(string)
		data["DestLines"] = loc.Address.Lines(lang, func(code string) string { return regionName(lang, code) })
	}
	type row struct {
		Title, SKU, Cost, Total string
		Qty                     int32
	}
	var rows []row
	for _, l := range po.Lines {
		title := l.ProductTitle
		if l.VariantTitle != "Default Title" {
			title += " — " + l.VariantTitle
		}
		c, _ := money.Parse(l.Cost, po.Currency)
		rows = append(rows, row{Title: title, SKU: l.SKU, Qty: l.Qty, Cost: l.Cost, Total: formatMoney(c.Amount*int64(l.Qty), po.Currency)})
	}
	data["Lines"] = rows
	var buf bytes.Buffer
	if err := poTemplate.Execute(&buf, data); err != nil {
		return nil, "", errs.Internal(err)
	}
	out, err := pdf.New(s.cfg.GotenbergURL).Render(ctx, buf.String())
	if errors.Is(err, pdf.ErrUnavailable) {
		return nil, "", errs.Unavailable("pdf_unavailable", "PDF export isn't available right now.", err)
	}
	if err != nil {
		return nil, "", errs.Internal(err)
	}
	return out, fmt.Sprintf("purchase-order-%d.pdf", po.Number), nil
}

// regionName is a country's name in the document language ("Qatar", "قطر").
func regionName(lang, code string) string {
	r, err := language.ParseRegion(code)
	if err != nil {
		return code
	}
	t := language.English
	if lang == "ar" {
		t = language.Arabic
	}
	if n := display.Regions(t).Name(r); n != "" {
		return n
	}
	return code
}

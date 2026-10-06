package inventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/inventory/inventorydb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

var ErrTransferNotFound = errs.NotFound("transfer_not_found", "Transfer not found.")

type LineInput struct {
	ItemID uuid.UUID `json:"inventory_item_id"`
	Qty    int       `json:"qty"`
	Cost   string    `json:"cost,omitempty"` // purchase orders: per unit, PO currency
}

type TransferInput struct {
	OriginID      uuid.UUID   `json:"origin_location_id"`
	DestinationID uuid.UUID   `json:"destination_location_id"`
	ExpectedAt    *time.Time  `json:"expected_at"`
	Reference     string      `json:"reference"`
	Notes         string      `json:"notes"`
	Lines         []LineInput `json:"lines"`
	Version       int32       `json:"version"`
}

type DocLine struct {
	ID           uuid.UUID `json:"id"`
	ItemID       uuid.UUID `json:"inventory_item_id"`
	ProductTitle string    `json:"product_title"`
	VariantTitle string    `json:"variant_title"`
	SKU          string    `json:"sku"`
	Barcode      string    `json:"barcode"`
	Qty          int32     `json:"qty"`
	Received     int32     `json:"received_qty"`
	Rejected     int32     `json:"rejected_qty"`
	Cost         string    `json:"cost,omitempty"`
}

type Transfer struct {
	ID            uuid.UUID  `json:"id"`
	Number        int64      `json:"number"`
	Name          string     `json:"name"` // "#T1001"
	OriginID      uuid.UUID  `json:"origin_location_id"`
	DestinationID uuid.UUID  `json:"destination_location_id"`
	OriginName    string     `json:"origin_name,omitempty"`
	DestName      string     `json:"destination_name,omitempty"`
	Status        string     `json:"status"`
	ExpectedAt    *time.Time `json:"expected_at"`
	Reference     string     `json:"reference"`
	Notes         string     `json:"notes"`
	ShippedAt     *time.Time `json:"shipped_at"`
	TotalQty      int64      `json:"total_qty"`
	ReceivedQty   int64      `json:"received_qty"`
	Lines         []DocLine  `json:"lines,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	Version       int32      `json:"version"`
}

func transferView(t inventorydb.InventoryTransfer) Transfer {
	return Transfer{ID: t.ID, Number: t.Number, Name: fmt.Sprintf("#T%d", t.Number), OriginID: t.OriginLocationID, DestinationID: t.DestinationLocationID,
		Status: string(t.Status), ExpectedAt: fromDate(t.ExpectedAt), Reference: t.Reference, Notes: t.Notes, ShippedAt: t.ShippedAt,
		CreatedAt: t.CreatedAt, Version: t.Version}
}

func validateLines(lines []LineInput) error {
	if len(lines) == 0 || len(lines) > 500 {
		return fieldErr("lines", "count", "Add 1 to 500 items.")
	}
	seen := map[uuid.UUID]bool{}
	for i, l := range lines {
		if l.Qty <= 0 || l.Qty > 1_000_000 {
			return fieldErr(fmt.Sprintf("lines[%d].qty", i), "invalid", "Quantities must be at least 1.")
		}
		if seen[l.ItemID] {
			return fieldErr(fmt.Sprintf("lines[%d]", i), "duplicate", "Each item can appear once.")
		}
		seen[l.ItemID] = true
	}
	return nil
}

func (s *Service) checkTransferInput(ctx context.Context, in *TransferInput) error {
	if in.OriginID == in.DestinationID {
		return fieldErr("destination_location_id", "same", "Choose two different locations.")
	}
	for _, id := range []uuid.UUID{in.OriginID, in.DestinationID} {
		if err := requireLocation(ctx, id); err != nil {
			return err
		}
	}
	in.Reference, in.Notes = strings.TrimSpace(in.Reference), strings.TrimSpace(in.Notes)
	return validateLines(in.Lines)
}

func (s *Service) CreateTransfer(ctx context.Context, in TransferInput) (Transfer, error) {
	if err := authz.Require(ctx, authz.InventoryTransfer); err != nil {
		return Transfer{}, err
	}
	if err := s.checkTransferInput(ctx, &in); err != nil {
		return Transfer{}, err
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		n, err := nextNumber(ctx, tx, "transfer")
		if err != nil {
			return err
		}
		e, _ := authz.FromContext(ctx)
		t, err := q.InsertTransfer(ctx, inventorydb.InsertTransferParams{StoreID: tx.StoreID(), ID: ids.New(), Number: n,
			OriginLocationID: in.OriginID, DestinationLocationID: in.DestinationID, ExpectedAt: toDate(in.ExpectedAt), Reference: in.Reference,
			Notes: in.Notes, CreatedBy: &e.UserID})
		if err != nil {
			return fkErr(err)
		}
		id = t.ID
		if err := writeTransferLines(ctx, tx, q, t.ID, in.Lines); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "transfer.created", ResourceType: "transfer", ResourceID: t.ID.String(),
			Metadata: map[string]any{"number": t.Number, "lines": len(in.Lines)}})
	})
	if err != nil {
		return Transfer{}, err
	}
	return s.GetTransfer(ctx, id)
}

func fkErr(err error) error {
	var pg interface{ SQLState() string }
	if errors.As(err, &pg) && pg.SQLState() == "23503" {
		return errs.Invalid("unknown_reference", "A location, supplier or item doesn't exist.")
	}
	return err
}

func writeTransferLines(ctx context.Context, tx db.TenantTx, q *inventorydb.Queries, id uuid.UUID, lines []LineInput) error {
	if err := q.DeleteTransferLines(ctx, id); err != nil {
		return err
	}
	for i, l := range lines {
		if err := q.InsertTransferLine(ctx, inventorydb.InsertTransferLineParams{StoreID: tx.StoreID(), ID: ids.New(), TransferID: id,
			InventoryItemID: l.ItemID, Qty: int32(l.Qty), Position: int32(i + 1)}); err != nil { //nolint:gosec // validated
			return fkErr(err)
		}
	}
	return nil
}

func (s *Service) UpdateTransfer(ctx context.Context, id uuid.UUID, in TransferInput) (Transfer, error) {
	if err := authz.Require(ctx, authz.InventoryTransfer); err != nil {
		return Transfer{}, err
	}
	if err := s.checkTransferInput(ctx, &in); err != nil {
		return Transfer{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		cur, err := q.GetTransferForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTransferNotFound
		}
		if err != nil {
			return err
		}
		if cur.Status != inventorydb.InventoryTransferStatusDraft {
			return errs.Invalid("transfer_not_draft", "Only draft transfers can be edited.")
		}
		if _, err := q.UpdateTransfer(ctx, inventorydb.UpdateTransferParams{ID: id, OriginLocationID: in.OriginID, DestinationLocationID: in.DestinationID,
			ExpectedAt: toDate(in.ExpectedAt), Reference: in.Reference, Notes: in.Notes, Version: in.Version}); errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This transfer was changed by someone else.")
		} else if err != nil {
			return fkErr(err)
		}
		if err := writeTransferLines(ctx, tx, q, id, in.Lines); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "transfer.updated", ResourceType: "transfer", ResourceID: id.String()})
	})
	if err != nil {
		return Transfer{}, err
	}
	return s.GetTransfer(ctx, id)
}

func (s *Service) GetTransfer(ctx context.Context, id uuid.UUID) (Transfer, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return Transfer{}, err
	}
	var out Transfer
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		t, err := q.GetTransfer(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !allowedLocation(ctx, t.OriginLocationID) && !allowedLocation(ctx, t.DestinationLocationID)) {
			return ErrTransferNotFound
		}
		if err != nil {
			return err
		}
		out = transferView(t)
		for _, loc := range []struct {
			id  uuid.UUID
			dst *string
		}{{t.OriginLocationID, &out.OriginName}, {t.DestinationLocationID, &out.DestName}} {
			if l, err := q.GetLocation(ctx, loc.id); err == nil {
				*loc.dst = l.Name
			}
		}
		out.Lines, err = docLines(ctx, tx, `SELECT x.id, x.inventory_item_id, x.qty, x.received_qty, x.rejected_qty, 0::bigint FROM inventory_transfer_lines x WHERE x.transfer_id = $1`, id, "")
		for _, l := range out.Lines {
			out.TotalQty += int64(l.Qty)
			out.ReceivedQty += int64(l.Received)
		}
		return err
	})
	return out, err
}

// docLines loads lines with product/variant names. sql selects
// (id, item, qty, received, rejected, cost) and takes the document id as $1.
func docLines(ctx context.Context, tx db.TenantTx, sql string, docID uuid.UUID, currency string) ([]DocLine, error) {
	rows, err := tx.Query(ctx, `SELECT l.id, l.item, l.qty, l.received, l.rejected, l.cost, p.title, v.title, v.sku, v.barcode
		FROM (`+sql+`) AS l(id, item, qty, received, rejected, cost)
		JOIN inventory_items i ON i.id = l.item
		JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
		JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		ORDER BY p.title, v.position`, docID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DocLine{}
	for rows.Next() {
		var l DocLine
		var cost int64
		if err := rows.Scan(&l.ID, &l.ItemID, &l.Qty, &l.Received, &l.Rejected, &cost, &l.ProductTitle, &l.VariantTitle, &l.SKU, &l.Barcode); err != nil {
			return nil, err
		}
		if currency != "" {
			l.Cost = formatMoney(cost, currency)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

type TransferList struct {
	Data    []Transfer `json:"data"`
	HasMore bool       `json:"has_more"`
}

func (s *Service) ListTransfers(ctx context.Context, status string, limit, offset int) (TransferList, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return TransferList{}, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	p := inventorydb.ListTransfersParams{Lim: int32(limit + 1), Off: int32(max(offset, 0))} //nolint:gosec // clamped
	if status != "" {
		st := inventorydb.InventoryTransferStatus(status)
		if !st.Valid() {
			return TransferList{}, errs.Invalid("invalid_status", "Unknown status.")
		}
		p.Status = &st
	}
	out := TransferList{Data: []Transfer{}}
	err := s.inStore(ctx, func(_ db.TenantTx, q *inventorydb.Queries) error {
		rows, err := q.ListTransfers(ctx, p)
		if len(rows) > limit {
			rows, out.HasMore = rows[:limit], true
		}
		for _, r := range rows {
			if !allowedLocation(ctx, r.OriginLocationID) && !allowedLocation(ctx, r.DestinationLocationID) {
				continue
			}
			t := Transfer{ID: r.ID, Number: r.Number, Name: fmt.Sprintf("#T%d", r.Number), OriginID: r.OriginLocationID, DestinationID: r.DestinationLocationID,
				OriginName: r.OriginName, DestName: r.DestinationName, Status: string(r.Status), ExpectedAt: fromDate(r.ExpectedAt), Reference: r.Reference,
				ShippedAt: r.ShippedAt, TotalQty: r.TotalQty, ReceivedQty: r.ReceivedQty, CreatedAt: r.CreatedAt, Version: r.Version}
			out.Data = append(out.Data, t)
		}
		return err
	})
	return out, err
}

// ShipTransfer marks a draft in transit: origin available -> destination incoming.
func (s *Service) ShipTransfer(ctx context.Context, id uuid.UUID) (Transfer, error) {
	return s.transferAction(ctx, id, "transfer.shipped", func(tx db.TenantTx, q *inventorydb.Queries, t inventorydb.InventoryTransfer, lines []inventorydb.InventoryTransferLine) error {
		if t.Status != inventorydb.InventoryTransferStatusDraft {
			return errs.Invalid("transfer_not_draft", "Only draft transfers can be shipped.")
		}
		ref := t.ID.String()
		var changes []Change
		for _, l := range lines {
			changes = append(changes,
				Change{ItemID: l.InventoryItemID, LocationID: t.OriginLocationID, State: Available, Delta: -int(l.Qty), Reason: "transfer_out", RefType: "transfer", RefID: ref},
				Change{ItemID: l.InventoryItemID, LocationID: t.DestinationLocationID, State: Incoming, Delta: int(l.Qty), Reason: "transfer_out", RefType: "transfer", RefID: ref})
		}
		if _, err := s.Apply(ctx, tx, changes); err != nil {
			return err
		}
		_, err := q.SetTransferStatus(ctx, inventorydb.SetTransferStatusParams{ID: t.ID, Status: inventorydb.InventoryTransferStatusInTransit})
		return err
	})
}

type ReceiveLine struct {
	LineID   uuid.UUID `json:"line_id"`
	Accepted int       `json:"accepted"`
	Rejected int       `json:"rejected"`
}

// ReceiveTransfer takes delivery: accepted units become available at the
// destination, rejected ones are booked as damaged there (still on hand).
func (s *Service) ReceiveTransfer(ctx context.Context, id uuid.UUID, in []ReceiveLine) (Transfer, error) {
	return s.transferAction(ctx, id, "transfer.received", func(tx db.TenantTx, q *inventorydb.Queries, t inventorydb.InventoryTransfer, lines []inventorydb.InventoryTransferLine) error {
		if t.Status != inventorydb.InventoryTransferStatusInTransit && t.Status != inventorydb.InventoryTransferStatusPartiallyReceived {
			return errs.Invalid("transfer_not_in_transit", "Only shipped transfers can be received.")
		}
		byID := map[uuid.UUID]inventorydb.InventoryTransferLine{}
		for _, l := range lines {
			byID[l.ID] = l
		}
		ref := t.ID.String()
		var changes []Change
		for i, r := range in {
			l, ok := byID[r.LineID]
			if !ok || r.Accepted < 0 || r.Rejected < 0 || r.Accepted+r.Rejected == 0 {
				return fieldErr(fmt.Sprintf("lines[%d]", i), "invalid", "Enter quantities for a line of this transfer.")
			}
			if int32(r.Accepted+r.Rejected) > l.Qty-l.ReceivedQty-l.RejectedQty { //nolint:gosec // bounded by line qty
				return fieldErr(fmt.Sprintf("lines[%d]", i), "too_many", "More than the remaining quantity.")
			}
			changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: t.DestinationLocationID, State: Incoming,
				Delta: -(r.Accepted + r.Rejected), Reason: "transfer_in", RefType: "transfer", RefID: ref})
			if r.Accepted > 0 {
				changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: t.DestinationLocationID, State: Available, Delta: r.Accepted,
					Reason: "transfer_in", RefType: "transfer", RefID: ref})
			}
			if r.Rejected > 0 {
				changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: t.DestinationLocationID, State: Damaged, Delta: r.Rejected,
					Reason: "damaged", RefType: "transfer", RefID: ref})
			}
			if err := q.ReceiveTransferLine(ctx, inventorydb.ReceiveTransferLineParams{ID: l.ID, ReceivedQty: int32(r.Accepted), RejectedQty: int32(r.Rejected)}); err != nil { //nolint:gosec // bounded
				return err
			}
			l.ReceivedQty += int32(r.Accepted) //nolint:gosec // bounded
			l.RejectedQty += int32(r.Rejected) //nolint:gosec // bounded
			byID[l.ID] = l
		}
		if _, err := s.Apply(ctx, tx, changes); err != nil {
			return err
		}
		status := inventorydb.InventoryTransferStatusReceived
		for _, l := range byID {
			if l.ReceivedQty+l.RejectedQty < l.Qty {
				status = inventorydb.InventoryTransferStatusPartiallyReceived
			}
		}
		_, err := q.SetTransferStatus(ctx, inventorydb.SetTransferStatusParams{ID: t.ID, Status: status})
		return err
	})
}

// CancelTransfer: drafts are simply cancelled; shipped transfers return
// whatever wasn't received to the origin.
func (s *Service) CancelTransfer(ctx context.Context, id uuid.UUID) (Transfer, error) {
	return s.transferAction(ctx, id, "transfer.cancelled", func(tx db.TenantTx, q *inventorydb.Queries, t inventorydb.InventoryTransfer, lines []inventorydb.InventoryTransferLine) error {
		switch t.Status {
		case inventorydb.InventoryTransferStatusDraft:
		case inventorydb.InventoryTransferStatusInTransit, inventorydb.InventoryTransferStatusPartiallyReceived:
			ref := t.ID.String()
			var changes []Change
			for _, l := range lines {
				rem := int(l.Qty - l.ReceivedQty - l.RejectedQty)
				if rem <= 0 {
					continue
				}
				changes = append(changes,
					Change{ItemID: l.InventoryItemID, LocationID: t.DestinationLocationID, State: Incoming, Delta: -rem, Reason: "transfer_in", RefType: "transfer", RefID: ref},
					Change{ItemID: l.InventoryItemID, LocationID: t.OriginLocationID, State: Available, Delta: rem, Reason: "transfer_in", RefType: "transfer", RefID: ref, Note: "transfer cancelled"})
			}
			if _, err := s.Apply(ctx, tx, changes); err != nil {
				return err
			}
		default:
			return errs.Invalid("transfer_closed", "This transfer can no longer be cancelled.")
		}
		_, err := q.SetTransferStatus(ctx, inventorydb.SetTransferStatusParams{ID: t.ID, Status: inventorydb.InventoryTransferStatusCancelled})
		return err
	})
}

func (s *Service) DeleteTransfer(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.InventoryTransfer); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		n, err := q.DeleteTransfer(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.Invalid("transfer_not_draft", "Only draft transfers can be deleted; cancel shipped ones.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "transfer.deleted", ResourceType: "transfer", ResourceID: id.String()})
	})
}

func (s *Service) transferAction(ctx context.Context, id uuid.UUID, action string,
	fn func(tx db.TenantTx, q *inventorydb.Queries, t inventorydb.InventoryTransfer, lines []inventorydb.InventoryTransferLine) error) (Transfer, error) {
	if err := authz.Require(ctx, authz.InventoryTransfer); err != nil {
		return Transfer{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		t, err := q.GetTransferForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTransferNotFound
		}
		if err != nil {
			return err
		}
		for _, loc := range []uuid.UUID{t.OriginLocationID, t.DestinationLocationID} {
			if err := requireLocation(ctx, loc); err != nil {
				return err
			}
		}
		lines, err := q.TransferLines(ctx, id)
		if err != nil {
			return err
		}
		if err := fn(tx, q, t, lines); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "transfer", ResourceID: id.String(), Metadata: map[string]any{"number": t.Number}})
	})
	if err != nil {
		return Transfer{}, err
	}
	return s.GetTransfer(ctx, id)
}

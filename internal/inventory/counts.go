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

var ErrCountNotFound = errs.NotFound("stock_count_not_found", "Stock count not found.")

type CountLine struct {
	ItemID       uuid.UUID  `json:"inventory_item_id"`
	ProductTitle string     `json:"product_title"`
	VariantTitle string     `json:"variant_title"`
	SKU          string     `json:"sku"`
	Barcode      string     `json:"barcode"`
	Expected     int32      `json:"expected"`
	Counted      *int32     `json:"counted"`
	Variance     *int32     `json:"variance"`
	CountedAt    *time.Time `json:"counted_at"`
}

type StockCount struct {
	ID           uuid.UUID   `json:"id"`
	Number       int64       `json:"number"`
	Name         string      `json:"name"`
	Label        string      `json:"label"` // "#C1001"
	LocationID   uuid.UUID   `json:"location_id"`
	LocationName string      `json:"location_name,omitempty"`
	Status       string      `json:"status"`
	Lines        int64       `json:"lines_count"`
	CountedLines int64       `json:"counted_count"`
	AppliedAt    *time.Time  `json:"applied_at"`
	CreatedAt    time.Time   `json:"created_at"`
	Items        []CountLine `json:"lines,omitempty"`
}

type CountInput struct {
	LocationID uuid.UUID   `json:"location_id"`
	Name       string      `json:"name"`
	ItemIDs    []uuid.UUID `json:"inventory_item_ids"` // empty: every tracked item at the location
}

// CreateCount starts a count, snapshotting what the system expects.
func (s *Service) CreateCount(ctx context.Context, in CountInput) (StockCount, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return StockCount{}, err
	}
	if err := requireLocation(ctx, in.LocationID); err != nil {
		return StockCount{}, err
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		if _, err := q.GetLocation(ctx, in.LocationID); errors.Is(err, pgx.ErrNoRows) {
			return ErrLocationNotFound
		}
		n, err := nextNumber(ctx, tx, "stock_count")
		if err != nil {
			return err
		}
		e, _ := authz.FromContext(ctx)
		c, err := q.InsertStockCount(ctx, inventorydb.InsertStockCountParams{StoreID: tx.StoreID(), ID: ids.New(), Number: n, LocationID: in.LocationID,
			Name: strings.TrimSpace(in.Name), CreatedBy: &e.UserID})
		if err != nil {
			return err
		}
		id = c.ID
		items := in.ItemIDs
		if items == nil {
			items = []uuid.UUID{}
		}
		lines, err := q.SnapshotCountLines(ctx, inventorydb.SnapshotCountLinesParams{CountID: c.ID, LocationID: in.LocationID, ItemIds: items})
		if err != nil {
			return err
		}
		if lines == 0 {
			return errs.Invalid("nothing_to_count", "No tracked items at this location.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "stock_count.created", ResourceType: "stock_count", ResourceID: c.ID.String(),
			Metadata: map[string]any{"number": n, "lines": lines}})
	})
	if err != nil {
		return StockCount{}, err
	}
	return s.GetCount(ctx, id)
}

func (s *Service) GetCount(ctx context.Context, id uuid.UUID) (StockCount, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return StockCount{}, err
	}
	var out StockCount
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		c, err := q.GetStockCount(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !allowedLocation(ctx, c.LocationID)) {
			return ErrCountNotFound
		}
		if err != nil {
			return err
		}
		out = StockCount{ID: c.ID, Number: c.Number, Name: c.Name, Label: fmt.Sprintf("#C%d", c.Number), LocationID: c.LocationID,
			Status: string(c.Status), AppliedAt: c.AppliedAt, CreatedAt: c.CreatedAt, Items: []CountLine{}}
		if l, err := q.GetLocation(ctx, c.LocationID); err == nil {
			out.LocationName = l.Name
		}
		rows, err := tx.Query(ctx, `SELECT x.inventory_item_id, p.title, v.title, v.sku, v.barcode, x.expected, x.counted, x.counted_at
			FROM stock_count_lines x
			JOIN inventory_items i ON i.id = x.inventory_item_id
			JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			WHERE x.stock_count_id = $1 ORDER BY p.title, v.position`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l CountLine
			if err := rows.Scan(&l.ItemID, &l.ProductTitle, &l.VariantTitle, &l.SKU, &l.Barcode, &l.Expected, &l.Counted, &l.CountedAt); err != nil {
				return err
			}
			if l.Counted != nil {
				v := *l.Counted - l.Expected
				l.Variance = &v
				out.CountedLines++
			}
			out.Lines++
			out.Items = append(out.Items, l)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) ListCounts(ctx context.Context, limit, offset int) ([]StockCount, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	out := []StockCount{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *inventorydb.Queries) error {
		rows, err := q.ListStockCounts(ctx, inventorydb.ListStockCountsParams{Lim: int32(limit), Off: int32(max(offset, 0))}) //nolint:gosec // clamped
		for _, c := range rows {
			if !allowedLocation(ctx, c.LocationID) {
				continue
			}
			out = append(out, StockCount{ID: c.ID, Number: c.Number, Name: c.Name, Label: fmt.Sprintf("#C%d", c.Number), LocationID: c.LocationID,
				LocationName: c.LocationName, Status: string(c.Status), Lines: c.Lines, CountedLines: c.CountedLines, AppliedAt: c.AppliedAt, CreatedAt: c.CreatedAt})
		}
		return err
	})
	return out, err
}

func (s *Service) openCount(ctx context.Context, q *inventorydb.Queries, id uuid.UUID) (inventorydb.StockCount, error) {
	c, err := q.GetStockCountForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrCountNotFound
	}
	if err != nil {
		return c, err
	}
	if err := requireLocation(ctx, c.LocationID); err != nil {
		return c, err
	}
	if c.Status != inventorydb.StockCountStatusOpen {
		return c, errs.Invalid("stock_count_closed", "This count is no longer open.")
	}
	return c, nil
}

type CountEntry struct {
	ItemID  uuid.UUID `json:"inventory_item_id"`
	Counted *int32    `json:"counted"` // null clears
}

// RecordCounts saves counted quantities (an entry per scanned or typed item).
func (s *Service) RecordCounts(ctx context.Context, id uuid.UUID, entries []CountEntry) (StockCount, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return StockCount{}, err
	}
	if len(entries) == 0 || len(entries) > 1000 {
		return StockCount{}, errs.Invalid("invalid_entries", "Send 1 to 1000 counts.")
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		if _, err := s.openCount(ctx, q, id); err != nil {
			return err
		}
		for i, en := range entries {
			if en.Counted != nil && *en.Counted < 0 {
				return fieldErr(fmt.Sprintf("entries[%d].counted", i), "invalid", "Counts can't be negative.")
			}
			n, err := q.SetCount(ctx, inventorydb.SetCountParams{Counted: en.Counted, CountID: id, ItemID: en.ItemID})
			if err != nil {
				return err
			}
			if n == 0 {
				return fieldErr(fmt.Sprintf("entries[%d]", i), "not_in_count", "This item isn't part of the count.")
			}
		}
		return nil
	})
	if err != nil {
		return StockCount{}, err
	}
	return s.GetCount(ctx, id)
}

// Scan adds one unit for the item whose barcode or SKU matches code
// (barcode scanner / camera workflow). Returns the item counted.
func (s *Service) Scan(ctx context.Context, id uuid.UUID, code string) (CountLine, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return CountLine{}, err
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return CountLine{}, errs.Invalid("code_required", "Scan or enter a barcode.")
	}
	var item uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		if _, err := s.openCount(ctx, q, id); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `UPDATE stock_count_lines x SET counted = coalesce(x.counted, 0) + 1, counted_at = now()
			FROM inventory_items i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
			WHERE x.stock_count_id = $1 AND i.id = x.inventory_item_id AND (v.barcode = $2 OR lower(v.sku) = lower($2))
			RETURNING x.inventory_item_id`, id, code).Scan(&item)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("code_not_found", "No item in this count has that barcode or SKU.")
		}
		return err
	})
	if err != nil {
		return CountLine{}, err
	}
	c, err := s.GetCount(ctx, id)
	for _, l := range c.Items {
		if l.ItemID == item {
			return l, err
		}
	}
	return CountLine{}, err
}

// ApplyCount books variances as cycle_count adjustments. It applies the
// difference (counted - expected) to today's available, so sales made while
// the count was running aren't erased.
func (s *Service) ApplyCount(ctx context.Context, id uuid.UUID) (StockCount, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return StockCount{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		c, err := s.openCount(ctx, q, id)
		if err != nil {
			return err
		}
		lines, err := q.CountLinesForApply(ctx, id)
		if err != nil {
			return err
		}
		if len(lines) == 0 {
			return errs.Invalid("nothing_counted", "Count at least one item first.")
		}
		var changes []Change
		label := fmt.Sprintf("#C%d", c.Number)
		for _, l := range lines {
			if d := int(*l.Counted - l.Expected); d != 0 {
				changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: c.LocationID, State: Available, Delta: d,
					Reason: "cycle_count", RefType: "stock_count", RefID: c.ID.String(), Note: label})
			}
		}
		if _, err := s.Apply(ctx, tx, changes); err != nil {
			return err
		}
		if _, err := q.SetStockCountStatus(ctx, inventorydb.SetStockCountStatusParams{ID: id, Status: inventorydb.StockCountStatusApplied}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "stock_count.applied", ResourceType: "stock_count", ResourceID: id.String(),
			Metadata: map[string]any{"number": c.Number, "adjusted": len(changes)}})
	})
	if err != nil {
		return StockCount{}, err
	}
	return s.GetCount(ctx, id)
}

func (s *Service) CancelCount(ctx context.Context, id uuid.UUID) (StockCount, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return StockCount{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		if _, err := s.openCount(ctx, q, id); err != nil {
			return err
		}
		if _, err := q.SetStockCountStatus(ctx, inventorydb.SetStockCountStatusParams{ID: id, Status: inventorydb.StockCountStatusCancelled}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "stock_count.cancelled", ResourceType: "stock_count", ResourceID: id.String()})
	})
	if err != nil {
		return StockCount{}, err
	}
	return s.GetCount(ctx, id)
}

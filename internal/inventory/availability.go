package inventory

import (
	"context"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/inventory/inventorydb"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Availability is what the cart's stock check needs (specs 11 §1).
type Availability struct {
	ItemID uuid.UUID
	// Tracked and not "continue selling": quantities are capped at Available.
	Limited   bool
	Available int // across active locations that fulfil online orders
}

// AvailabilityOf returns availability by variant id inside tx.
func (s *Service) AvailabilityOf(ctx context.Context, tx db.TenantTx, variantIDs []uuid.UUID) (map[uuid.UUID]Availability, error) {
	rows, err := tx.Query(ctx, `
		SELECT v.id, i.id,
		       CASE WHEN b.n IS NOT NULL THEN b.n IS NOT NULL ELSE i.tracked AND v.inventory_policy = 'deny' END,
		       coalesce(b.n, (SELECT sum(l.available) FROM inventory_levels l JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id
		                 WHERE l.store_id = i.store_id AND l.inventory_item_id = i.id AND loc.is_active AND loc.fulfils_online_orders), 0)
		FROM variants v JOIN inventory_items i ON i.store_id = v.store_id AND i.variant_id = v.id
		-- A bundle variant (specs-v2/51) is as available as its scarcest component.
		LEFT JOIN LATERAL (SELECT bundle_available(v.id) AS n WHERE EXISTS (SELECT 1 FROM bundle_components c WHERE c.bundle_variant_id = v.id)) b ON true
		WHERE v.id = ANY($1::uuid[])`, variantIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]Availability{}
	for rows.Next() {
		var v uuid.UUID
		var a Availability
		if err := rows.Scan(&v, &a.ItemID, &a.Limited, &a.Available); err != nil {
			return nil, err
		}
		out[v] = a
	}
	return out, rows.Err()
}

// ReservedLocations says where a checkout's held stock sits (item -> location),
// so the order ships each line from where it was reserved.
func (s *Service) ReservedLocations(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	res, err := inventorydb.New(tx).ReservationsOfCheckout(ctx, checkoutID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]uuid.UUID{}
	for _, r := range res {
		out[r.InventoryItemID] = r.LocationID
	}
	return out, nil
}

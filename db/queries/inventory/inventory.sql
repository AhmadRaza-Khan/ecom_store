-- ---------- locations ----------

-- name: ListLocations :many
SELECT * FROM locations ORDER BY position, created_at;

-- name: GetLocation :one
SELECT * FROM locations WHERE id = $1;

-- name: InsertLocation :one
INSERT INTO locations (store_id, id, name, address, phone, fulfils_online_orders, pickup_enabled, pickup_instructions,
  pickup_ready_time, position)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, (SELECT coalesce(max(position), 0) + 1 FROM locations))
RETURNING *;

-- name: UpdateLocation :one
UPDATE locations SET name = $2, address = $3, phone = $4, fulfils_online_orders = $5, pickup_enabled = $6,
  pickup_instructions = $7, pickup_ready_time = $8, version = version + 1
WHERE id = $1 AND version = $9
RETURNING *;

-- name: SetLocationActive :one
UPDATE locations SET is_active = $2, version = version + 1 WHERE id = $1 RETURNING *;

-- name: CountActiveLocations :one
SELECT count(*) FROM locations WHERE is_active;

-- name: LocationStock :one
-- Units at the location in any state (blocks deletion).
SELECT coalesce(sum(abs(available) + committed + reserved + incoming + damaged + safety_stock + quality_control), 0)::bigint
FROM inventory_levels WHERE location_id = $1;

-- name: DeleteLocation :execrows
DELETE FROM locations WHERE id = $1;

-- name: DeleteLevelsAt :exec
DELETE FROM inventory_levels WHERE location_id = $1;

-- ---------- items & levels ----------

-- name: InsertItem :one
INSERT INTO inventory_items (store_id, id, variant_id, tracked) VALUES ($1, $2, $3, $4)
ON CONFLICT (store_id, variant_id) DO UPDATE SET tracked = inventory_items.tracked
RETURNING *;

-- name: GetItem :one
SELECT * FROM inventory_items WHERE id = $1;

-- name: ItemByVariant :one
SELECT * FROM inventory_items WHERE variant_id = $1;

-- name: SetItemTracking :one
UPDATE inventory_items SET tracked = $2, low_stock_threshold = $3 WHERE id = $1 RETURNING *;

-- name: DeleteItems :exec
DELETE FROM inventory_items WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: EnsureLevelsForItem :exec
INSERT INTO inventory_levels (store_id, inventory_item_id, location_id)
SELECT sqlc.arg(store_id), sqlc.arg(item_id), id FROM locations WHERE is_active
ON CONFLICT DO NOTHING;

-- name: EnsureLevelsForLocation :exec
INSERT INTO inventory_levels (store_id, inventory_item_id, location_id)
SELECT sqlc.arg(store_id), id, sqlc.arg(location_id) FROM inventory_items
ON CONFLICT DO NOTHING;

-- name: LevelsOfItems :many
SELECT l.*, loc.name AS location_name FROM inventory_levels l JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id
WHERE l.inventory_item_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY loc.position, loc.created_at;

-- name: ItemHistory :many
SELECT a.*, loc.name AS location_name FROM inventory_adjustments a
LEFT JOIN locations loc ON loc.store_id = a.store_id AND loc.id = a.location_id
WHERE a.inventory_item_id = sqlc.arg(item_id)
  AND (sqlc.narg(location_id)::uuid IS NULL OR a.location_id = sqlc.narg(location_id))
  AND (sqlc.narg(before)::timestamptz IS NULL OR (a.created_at, a.id) < (sqlc.narg(before), sqlc.narg(before_id)::uuid))
ORDER BY a.created_at DESC, a.id DESC
LIMIT sqlc.arg(lim);

-- ---------- reservations ----------

-- name: InsertReservation :exec
INSERT INTO inventory_reservations (store_id, id, checkout_id, inventory_item_id, location_id, qty, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (store_id, checkout_id, inventory_item_id, location_id) DO UPDATE SET qty = inventory_reservations.qty + excluded.qty,
  expires_at = excluded.expires_at;

-- name: ReservationsOfCheckout :many
SELECT * FROM inventory_reservations WHERE checkout_id = $1 ORDER BY inventory_item_id, location_id FOR UPDATE;

-- name: DeleteReservationsOfCheckout :exec
DELETE FROM inventory_reservations WHERE checkout_id = $1;

-- name: ExtendReservations :execrows
UPDATE inventory_reservations SET expires_at = $2 WHERE checkout_id = $1;

-- name: ExpiredCheckouts :many
-- Platform-wide sweep (sooquna_platform pool).
SELECT DISTINCT store_id, checkout_id FROM inventory_reservations WHERE expires_at <= now() LIMIT 500;

-- ---------- counters & settings ----------

-- name: NextNumber :one
INSERT INTO store_counters (store_id, kind, value) VALUES ($1, $2, 1001)
ON CONFLICT (store_id, kind) DO UPDATE SET value = store_counters.value + 1
RETURNING value;

-- name: GetSettings :one
INSERT INTO inventory_settings (store_id) VALUES ($1)
ON CONFLICT (store_id) DO UPDATE SET store_id = excluded.store_id
RETURNING *;

-- name: UpdateSettings :one
UPDATE inventory_settings SET reserve_at = $2, reservation_minutes = $3, low_stock_threshold = $4, low_stock_digest = $5,
  version = version + 1
WHERE store_id = $1 AND version = $6
RETURNING *;

-- ---------- suppliers ----------

-- name: ListSuppliers :many
SELECT * FROM suppliers ORDER BY name;

-- name: GetSupplier :one
SELECT * FROM suppliers WHERE id = $1;

-- name: InsertSupplier :one
INSERT INTO suppliers (store_id, id, name, contact, address, currency, notes) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: UpdateSupplier :one
UPDATE suppliers SET name = $2, contact = $3, address = $4, currency = $5, notes = $6, version = version + 1
WHERE id = $1 AND version = $7 RETURNING *;

-- name: DeleteSupplier :execrows
DELETE FROM suppliers s WHERE s.id = $1 AND NOT EXISTS (SELECT 1 FROM purchase_orders po WHERE po.supplier_id = s.id);

-- ---------- purchase orders ----------

-- name: InsertPurchaseOrder :one
INSERT INTO purchase_orders (store_id, id, number, supplier_id, destination_location_id, currency, payment_terms, expected_at,
  shipping_cost, reference, notes, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: UpdatePurchaseOrder :one
UPDATE purchase_orders SET supplier_id = $2, destination_location_id = $3, currency = $4, payment_terms = $5, expected_at = $6,
  shipping_cost = $7, reference = $8, notes = $9, version = version + 1
WHERE id = $1 AND version = $10 AND status = 'draft'
RETURNING *;

-- name: GetPurchaseOrder :one
SELECT * FROM purchase_orders WHERE id = $1;

-- name: GetPurchaseOrderForUpdate :one
SELECT * FROM purchase_orders WHERE id = $1 FOR UPDATE;

-- name: SetPurchaseOrderStatus :one
UPDATE purchase_orders SET status = $2, ordered_at = CASE WHEN $2 = 'ordered'::purchase_order_status THEN now() ELSE ordered_at END,
  version = version + 1
WHERE id = $1 RETURNING *;

-- name: ListPurchaseOrders :many
SELECT po.*, s.name AS supplier_name, l.name AS destination_name,
  (SELECT coalesce(sum(qty), 0) FROM purchase_order_lines x WHERE x.purchase_order_id = po.id)::bigint AS total_qty,
  (SELECT coalesce(sum(received_qty), 0) FROM purchase_order_lines x WHERE x.purchase_order_id = po.id)::bigint AS received_qty
FROM purchase_orders po
LEFT JOIN suppliers s ON s.store_id = po.store_id AND s.id = po.supplier_id
JOIN locations l ON l.store_id = po.store_id AND l.id = po.destination_location_id
WHERE (sqlc.narg(status)::purchase_order_status IS NULL OR po.status = sqlc.narg(status))
ORDER BY po.created_at DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: DeletePurchaseOrderLines :exec
DELETE FROM purchase_order_lines WHERE purchase_order_id = $1;

-- name: InsertPurchaseOrderLine :exec
INSERT INTO purchase_order_lines (store_id, id, purchase_order_id, inventory_item_id, qty, cost, position)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: PurchaseOrderLines :many
SELECT * FROM purchase_order_lines WHERE purchase_order_id = $1 ORDER BY position FOR UPDATE;

-- name: ReceivePurchaseOrderLine :exec
UPDATE purchase_order_lines SET received_qty = received_qty + $2, rejected_qty = rejected_qty + $3 WHERE id = $1;

-- name: DeletePurchaseOrder :execrows
DELETE FROM purchase_orders WHERE id = $1 AND status = 'draft';

-- ---------- transfers ----------

-- name: InsertTransfer :one
INSERT INTO inventory_transfers (store_id, id, number, origin_location_id, destination_location_id, expected_at, reference, notes, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: UpdateTransfer :one
UPDATE inventory_transfers SET origin_location_id = $2, destination_location_id = $3, expected_at = $4, reference = $5, notes = $6,
  version = version + 1
WHERE id = $1 AND version = $7 AND status = 'draft'
RETURNING *;

-- name: GetTransfer :one
SELECT * FROM inventory_transfers WHERE id = $1;

-- name: GetTransferForUpdate :one
SELECT * FROM inventory_transfers WHERE id = $1 FOR UPDATE;

-- name: SetTransferStatus :one
UPDATE inventory_transfers SET status = $2, shipped_at = CASE WHEN $2 = 'in_transit'::inventory_transfer_status THEN now() ELSE shipped_at END,
  version = version + 1
WHERE id = $1 RETURNING *;

-- name: ListTransfers :many
SELECT t.*, o.name AS origin_name, d.name AS destination_name,
  (SELECT coalesce(sum(qty), 0) FROM inventory_transfer_lines x WHERE x.transfer_id = t.id)::bigint AS total_qty,
  (SELECT coalesce(sum(received_qty), 0) FROM inventory_transfer_lines x WHERE x.transfer_id = t.id)::bigint AS received_qty
FROM inventory_transfers t
JOIN locations o ON o.store_id = t.store_id AND o.id = t.origin_location_id
JOIN locations d ON d.store_id = t.store_id AND d.id = t.destination_location_id
WHERE (sqlc.narg(status)::inventory_transfer_status IS NULL OR t.status = sqlc.narg(status))
ORDER BY t.created_at DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: DeleteTransferLines :exec
DELETE FROM inventory_transfer_lines WHERE transfer_id = $1;

-- name: InsertTransferLine :exec
INSERT INTO inventory_transfer_lines (store_id, id, transfer_id, inventory_item_id, qty, position) VALUES ($1, $2, $3, $4, $5, $6);

-- name: TransferLines :many
SELECT * FROM inventory_transfer_lines WHERE transfer_id = $1 ORDER BY position FOR UPDATE;

-- name: ReceiveTransferLine :exec
UPDATE inventory_transfer_lines SET received_qty = received_qty + $2, rejected_qty = rejected_qty + $3 WHERE id = $1;

-- name: DeleteTransfer :execrows
DELETE FROM inventory_transfers WHERE id = $1 AND status = 'draft';

-- ---------- stock counts ----------

-- name: InsertStockCount :one
INSERT INTO stock_counts (store_id, id, number, location_id, name, created_by) VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: SnapshotCountLines :execrows
-- Every tracked item at the location, with its current available as expected.
INSERT INTO stock_count_lines (store_id, stock_count_id, inventory_item_id, expected)
SELECT l.store_id, sqlc.arg(count_id), l.inventory_item_id, l.available
FROM inventory_levels l JOIN inventory_items i ON i.store_id = l.store_id AND i.id = l.inventory_item_id
WHERE l.location_id = sqlc.arg(location_id) AND i.tracked
  AND (cardinality(sqlc.arg(item_ids)::uuid[]) = 0 OR l.inventory_item_id = ANY(sqlc.arg(item_ids)::uuid[]));

-- name: GetStockCount :one
SELECT * FROM stock_counts WHERE id = $1;

-- name: GetStockCountForUpdate :one
SELECT * FROM stock_counts WHERE id = $1 FOR UPDATE;

-- name: ListStockCounts :many
SELECT c.*, l.name AS location_name,
  (SELECT count(*) FROM stock_count_lines x WHERE x.stock_count_id = c.id)::bigint AS lines,
  (SELECT count(*) FROM stock_count_lines x WHERE x.stock_count_id = c.id AND x.counted IS NOT NULL)::bigint AS counted_lines
FROM stock_counts c JOIN locations l ON l.store_id = c.store_id AND l.id = c.location_id
ORDER BY c.created_at DESC LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: SetCount :execrows
UPDATE stock_count_lines SET counted = sqlc.narg(counted), counted_at = CASE WHEN sqlc.narg(counted)::int IS NULL THEN NULL ELSE now() END
WHERE stock_count_id = sqlc.arg(count_id) AND inventory_item_id = sqlc.arg(item_id);

-- name: CountLinesForApply :many
SELECT * FROM stock_count_lines WHERE stock_count_id = $1 AND counted IS NOT NULL ORDER BY inventory_item_id;

-- name: SetStockCountStatus :one
UPDATE stock_counts SET status = $2, applied_at = CASE WHEN $2 = 'applied'::stock_count_status THEN now() ELSE applied_at END
WHERE id = $1 RETURNING *;

-- name: LocationStats :many
-- Per location: variants with stock on hand and the units on hand.
SELECT location_id,
  count(*) FILTER (WHERE available + committed + reserved + damaged + safety_stock + quality_control > 0)::int AS stocked_items,
  coalesce(sum(greatest(available, 0) + committed + reserved + damaged + safety_stock + quality_control), 0)::bigint AS on_hand
FROM inventory_levels GROUP BY location_id;

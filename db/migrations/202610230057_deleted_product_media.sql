-- Products deleted before deleting a product also deleted its files kept
-- their media rows and files: the files' pending imports still ran and the
-- rows kept them from being purged. Clean them up the way a delete now does:
-- drop the rows, and delete the product media files nothing else uses.

-- +goose Up
CREATE TEMP TABLE deleted_product_assets AS
SELECT DISTINCT pm.store_id, pm.asset_id
FROM product_media pm
JOIN products p ON p.store_id = pm.store_id AND p.id = pm.product_id
WHERE p.deleted_at IS NOT NULL AND pm.asset_id IS NOT NULL;

DELETE FROM product_media pm USING products p
WHERE p.store_id = pm.store_id AND p.id = pm.product_id AND p.deleted_at IS NOT NULL;

UPDATE assets a SET deleted_at = now(), version = version + 1
FROM deleted_product_assets g
WHERE a.store_id = g.store_id AND a.id = g.asset_id
  AND a.deleted_at IS NULL AND a.purpose = 'product_media'
  AND NOT EXISTS (SELECT 1 FROM asset_references r WHERE r.store_id = a.store_id AND r.asset_id = a.id)
  AND NOT EXISTS (SELECT 1 FROM product_media pm WHERE pm.store_id = a.store_id AND pm.asset_id = a.id);

DROP TABLE deleted_product_assets;

-- +goose Down
-- Data cleanup: nothing to undo.
SELECT 1;

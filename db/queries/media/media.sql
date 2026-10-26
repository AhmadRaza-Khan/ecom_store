-- name: InsertUpload :one
INSERT INTO uploads (store_id, id, purpose, filename, content_type, size_bytes, storage_key, replaces_id, created_by, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetUploadForUpdate :one
SELECT * FROM uploads WHERE id = $1 FOR UPDATE;

-- name: CompleteUpload :exec
UPDATE uploads SET status = 'completed', asset_id = $2 WHERE id = $1;

-- name: InsertAsset :one
INSERT INTO assets (store_id, id, kind, purpose, filename, content_type, size_bytes, public, staging_key, status, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetAsset :one
SELECT * FROM assets WHERE id = $1 AND deleted_at IS NULL;

-- name: GetAssetAny :one
SELECT * FROM assets WHERE id = $1;

-- name: ListAssets :many
-- Newest first, keyset pagination; optional kind filter and filename search.
SELECT * FROM assets
WHERE deleted_at IS NULL
  AND (sqlc.narg('kind')::asset_kind IS NULL OR kind = sqlc.narg('kind'))
  AND (sqlc.narg('q')::text IS NULL OR filename ILIKE '%' || sqlc.narg('q') || '%' OR alt ILIKE '%' || sqlc.narg('q') || '%')
  AND (sqlc.narg('before_time')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_time')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('lim');

-- name: SetAssetProcessed :one
UPDATE assets
SET status = $2, error = $3, storage_key = $4, variants = $5, width = $6, height = $7, duration_ms = $8,
    dominant_color = $9, blurhash = $10, checksum_sha256 = $11, content_type = $12, size_bytes = $13,
    staging_key = NULL, version = version + 1
WHERE id = $1
RETURNING *;

-- name: AddAssetVariants :exec
UPDATE assets SET variants = variants || sqlc.arg('added')::jsonb WHERE id = sqlc.arg('id');

-- name: ReplaceAssetSource :one
-- "Replace file": same asset id (references keep working), new immutable keys.
UPDATE assets
SET filename = $2, content_type = $3, size_bytes = $4, kind = $5, staging_key = $6, status = 'processing',
    error = NULL, variants = '[]', version = version + 1
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: UpdateAssetMeta :one
UPDATE assets SET alt = $2, alt_translations = $3, focal_x = $4, focal_y = $5, version = version + 1
WHERE id = $1 AND version = $6 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteAsset :one
UPDATE assets SET deleted_at = now(), version = version + 1 WHERE id = $1 AND deleted_at IS NULL RETURNING *;

-- name: ListAssetReferences :many
SELECT * FROM asset_references WHERE asset_id = $1 ORDER BY ref_type, ref_id;

-- name: AddAssetReference :exec
INSERT INTO asset_references (store_id, asset_id, ref_type, ref_id, field) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING;

-- name: RemoveAssetReferences :exec
DELETE FROM asset_references WHERE ref_type = $1 AND ref_id = $2;

-- name: GetUsage :one
SELECT coalesce((SELECT bytes_used FROM storage_usage WHERE store_id = $1), 0)::bigint;

-- name: AddUsage :exec
INSERT INTO storage_usage (store_id, bytes_used) VALUES (sqlc.arg('store_id'), greatest(sqlc.arg('delta')::bigint, 0))
ON CONFLICT (store_id) DO UPDATE
SET bytes_used = greatest(storage_usage.bytes_used + sqlc.arg('delta')::bigint, 0), updated_at = now();

-- name: RecomputeUsage :exec
INSERT INTO storage_usage (store_id, bytes_used)
VALUES ($1, (SELECT coalesce(sum(size_bytes + coalesce((SELECT sum((v->>'size')::bigint) FROM jsonb_array_elements(variants) v), 0)), 0)
             FROM assets WHERE store_id = $1 AND deleted_at IS NULL))
ON CONFLICT (store_id) DO UPDATE SET bytes_used = excluded.bytes_used, updated_at = now();

-- Cross-store maintenance (worker, sooquna_platform pool): every query filters by
-- store_id explicitly because that role bypasses RLS.

-- name: ExpiredUploads :many
SELECT store_id, id, storage_key FROM uploads
WHERE status = 'pending' AND expires_at < now() ORDER BY expires_at LIMIT $1;

-- name: MarkUploadExpired :exec
UPDATE uploads SET status = 'expired' WHERE store_id = $1 AND id = $2;

-- name: PurgeableAssets :many
-- Deleted files go for good at once; one a live product still shows (force-
-- deleted from the library) waits until the product stops showing it.
SELECT a.* FROM assets a
WHERE a.deleted_at IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM product_media pm WHERE pm.store_id = a.store_id AND pm.asset_id = a.id)
ORDER BY a.deleted_at LIMIT $1;

-- name: HardDeleteAsset :exec
DELETE FROM assets WHERE store_id = $1 AND id = $2;

-- name: StoresWithAssets :many
SELECT DISTINCT store_id FROM assets;

-- name: GetAssetsByIDs :many
SELECT * FROM assets WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

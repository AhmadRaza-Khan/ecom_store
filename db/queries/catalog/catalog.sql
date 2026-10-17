-- ---------- products ----------

-- name: InsertProduct :one
INSERT INTO products (store_id, id, title, handle, body_html, status, product_type, vendor, category_id, template_suffix,
  seo_title, seo_description, published_at, publish_at, gift_card, options)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
RETURNING *;

-- name: UpdateProduct :one
UPDATE products SET title = $2, handle = $3, body_html = $4, status = $5, product_type = $6, vendor = $7,
  category_id = $8, template_suffix = $9, seo_title = $10, seo_description = $11, published_at = $12, publish_at = $13,
  gift_card = $14, options = $15, version = version + 1
WHERE id = $1 AND version = $16 AND deleted_at IS NULL
RETURNING *;

-- name: TouchProduct :exec
UPDATE products SET version = version + 1 WHERE id = $1;

-- name: GetProduct :one
SELECT * FROM products WHERE id = $1 AND deleted_at IS NULL;

-- name: GetProductForUpdate :one
SELECT * FROM products WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;

-- name: GetProductByHandle :one
SELECT * FROM products WHERE handle = $1 AND deleted_at IS NULL;

-- name: HandleTaken :one
SELECT EXISTS (SELECT 1 FROM products WHERE handle = $1 AND deleted_at IS NULL AND id <> $2);

-- name: SoftDeleteProduct :one
-- The handle is freed (renamed) so a new product can take it.
UPDATE products SET deleted_at = now(), status = 'archived', handle = handle || '-deleted-' || substr(md5(id::text), 1, 8),
  version = version + 1
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: SetProductStatus :execrows
UPDATE products SET status = sqlc.arg(status)::product_status, version = version + 1
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

-- name: SetProductPublished :execrows
UPDATE products SET published_at = sqlc.narg(published_at), version = version + 1
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

-- name: DueScheduledProducts :many
-- Products whose scheduled publication time has passed (platform-wide sweep).
SELECT store_id, id FROM products WHERE publish_at <= now() AND deleted_at IS NULL LIMIT 1000;

-- name: PublishScheduled :exec
UPDATE products SET published_at = publish_at, publish_at = NULL, status = CASE WHEN status = 'draft' THEN 'active'::product_status ELSE status END,
  version = version + 1
WHERE id = $1 AND publish_at <= now();

-- name: CountProducts :one
SELECT count(*) FROM products WHERE deleted_at IS NULL;

-- name: ProductVendors :many
SELECT DISTINCT vendor FROM products WHERE vendor <> '' AND deleted_at IS NULL ORDER BY vendor LIMIT 500;

-- name: ProductTypes :many
SELECT DISTINCT product_type FROM products WHERE product_type <> '' AND deleted_at IS NULL ORDER BY product_type LIMIT 500;

-- name: StoreTags :many
SELECT tag, count(*) AS products FROM product_tags GROUP BY tag ORDER BY count(*) DESC, tag LIMIT 500;

-- ---------- tags ----------

-- name: ProductTags :many
SELECT tag FROM product_tags WHERE product_id = $1 ORDER BY tag;

-- name: TagsOfProducts :many
SELECT product_id, tag FROM product_tags WHERE product_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY product_id, tag;

-- name: ReplaceTags :exec
WITH del AS (DELETE FROM product_tags WHERE product_tags.product_id = sqlc.arg(product_id) AND NOT (tag = ANY(sqlc.arg(tags)::text[])))
INSERT INTO product_tags (store_id, product_id, tag)
SELECT sqlc.arg(store_id), sqlc.arg(product_id), t FROM unnest(sqlc.arg(tags)::text[]) AS t
ON CONFLICT DO NOTHING;

-- name: AddTags :exec
INSERT INTO product_tags (store_id, product_id, tag)
SELECT sqlc.arg(store_id), p, t FROM unnest(sqlc.arg(ids)::uuid[]) AS p, unnest(sqlc.arg(tags)::text[]) AS t
ON CONFLICT DO NOTHING;

-- name: RemoveTags :exec
DELETE FROM product_tags WHERE product_id = ANY(sqlc.arg(ids)::uuid[]) AND tag = ANY(sqlc.arg(tags)::text[]);

-- ---------- options ----------

-- name: ProductOptions :many
SELECT * FROM product_options WHERE product_id = $1 ORDER BY position;

-- name: DeleteOptions :exec
DELETE FROM product_options WHERE product_id = $1;

-- name: InsertOption :exec
INSERT INTO product_options (store_id, id, product_id, position, name) VALUES ($1, $2, $3, $4, $5);

-- name: InsertOptionValue :exec
INSERT INTO product_option_values (store_id, id, option_id, position, value, swatch_color, swatch_asset_id)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ProductOptionValues :many
SELECT v.* FROM product_option_values v JOIN product_options o ON o.store_id = v.store_id AND o.id = v.option_id
WHERE o.product_id = $1 ORDER BY o.position, v.position;

-- ---------- variants ----------

-- name: ProductVariants :many
SELECT * FROM variants WHERE product_id = $1 ORDER BY position;

-- name: VariantsOfProducts :many
SELECT * FROM variants WHERE product_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY product_id, position;

-- name: GetVariant :one
SELECT * FROM variants WHERE id = $1;

-- name: InsertVariant :one
INSERT INTO variants (store_id, id, product_id, title, option1, option2, option3, sku, barcode, price, compare_at_price, cost,
  taxable, tax_code, requires_shipping, weight_grams, weight_unit, inventory_item_id, inventory_policy, image_media_id,
  position, hs_code, country_of_origin)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
RETURNING *;

-- name: UpdateVariant :one
UPDATE variants SET title = $2, option1 = $3, option2 = $4, option3 = $5, sku = $6, barcode = $7, price = $8,
  compare_at_price = $9, cost = $10, taxable = $11, tax_code = $12, requires_shipping = $13, weight_grams = $14,
  weight_unit = $15, inventory_policy = $16, image_media_id = $17, position = $18, hs_code = $19, country_of_origin = $20,
  version = version + 1
WHERE id = $1 AND product_id = $21
RETURNING *;

-- name: ClearVariantOptions :exec
-- Frees the (option1..3) unique index before variants are rewritten in a save.
UPDATE variants SET option1 = '~' || id::text, option2 = NULL, option3 = NULL WHERE product_id = $1;

-- name: SetVariantInventoryItem :exec
UPDATE variants SET inventory_item_id = $2 WHERE id = $1;

-- name: DeleteVariantsExcept :many
DELETE FROM variants WHERE product_id = sqlc.arg(product_id) AND NOT (id = ANY(sqlc.arg(keep)::uuid[]))
RETURNING id, inventory_item_id;

-- name: VariantBySKU :many
SELECT v.*, p.title AS product_title FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
WHERE v.sku = $1 AND p.deleted_at IS NULL LIMIT 10;

-- ---------- media ----------

-- name: ProductMedia :many
SELECT * FROM product_media WHERE product_id = $1 ORDER BY position;

-- name: FirstMediaOfProducts :many
SELECT DISTINCT ON (product_id) product_id, asset_id, alt FROM product_media
WHERE product_id = ANY(sqlc.arg(ids)::uuid[]) AND asset_id IS NOT NULL ORDER BY product_id, position;

-- name: InsertProductMedia :one
INSERT INTO product_media (store_id, id, product_id, asset_id, kind, external_url, alt, position)
VALUES ($1, $2, $3, $4, $5, $6, $7, (SELECT coalesce(max(position), 0) + 1 FROM product_media WHERE product_id = $3))
RETURNING *;

-- name: UpdateProductMedia :one
UPDATE product_media SET alt = $3 WHERE id = $1 AND product_id = $2 RETURNING *;

-- name: SetMediaPosition :exec
UPDATE product_media SET position = $3 WHERE id = $1 AND product_id = $2;

-- name: DeleteProductMedia :one
DELETE FROM product_media WHERE id = $1 AND product_id = $2 RETURNING *;

-- name: UnsetVariantImage :exec
UPDATE variants SET image_media_id = NULL WHERE image_media_id = $1;

-- ---------- collections ----------

-- name: InsertCollection :one
INSERT INTO collections (store_id, id, kind, title, handle, body_html, image_asset_id, sort_order, rules, disjunctive,
  template_suffix, seo_title, seo_description, published_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: UpdateCollection :one
UPDATE collections SET title = $2, handle = $3, body_html = $4, image_asset_id = $5, sort_order = $6, rules = $7,
  disjunctive = $8, template_suffix = $9, seo_title = $10, seo_description = $11, published_at = $12, version = version + 1
WHERE id = $1 AND version = $13
RETURNING *;

-- name: GetCollection :one
SELECT * FROM collections WHERE id = $1;

-- name: GetCollectionForUpdate :one
SELECT * FROM collections WHERE id = $1 FOR UPDATE;

-- name: CollectionHandleTaken :one
SELECT EXISTS (SELECT 1 FROM collections WHERE handle = $1 AND id <> $2);

-- name: ListCollections :many
SELECT * FROM collections
WHERE (sqlc.narg(q)::text IS NULL OR lower(title) LIKE '%' || lower(sqlc.narg(q)) || '%')
  AND (sqlc.narg(kind)::collection_kind IS NULL OR kind = sqlc.narg(kind))
  AND (sqlc.narg(after_updated)::timestamptz IS NULL OR (updated_at, id) < (sqlc.narg(after_updated), sqlc.narg(after_id)::uuid))
ORDER BY updated_at DESC, id DESC
LIMIT sqlc.arg(lim);

-- name: DeleteCollection :one
DELETE FROM collections WHERE id = $1 RETURNING *;

-- name: SmartCollections :many
SELECT * FROM collections WHERE kind = 'smart' ORDER BY id;

-- name: CollectionsOfProduct :many
SELECT c.id, c.title, c.handle, c.kind FROM collection_products cp JOIN collections c ON c.store_id = cp.store_id AND c.id = cp.collection_id
WHERE cp.product_id = $1 ORDER BY c.title;

-- name: AddCollectionProducts :exec
INSERT INTO collection_products (store_id, collection_id, product_id, position)
SELECT sqlc.arg(store_id), sqlc.arg(collection_id), p,
  (SELECT coalesce(max(position), 0) FROM collection_products WHERE collection_id = sqlc.arg(collection_id)) + ord
FROM unnest(sqlc.arg(ids)::uuid[]) WITH ORDINALITY AS t(p, ord)
ON CONFLICT DO NOTHING;

-- name: RemoveCollectionProducts :exec
DELETE FROM collection_products WHERE collection_id = sqlc.arg(collection_id) AND product_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SetCollectionProductPosition :exec
UPDATE collection_products SET position = $3 WHERE collection_id = $1 AND product_id = $2;

-- name: CollectionProductIDs :many
SELECT product_id FROM collection_products WHERE collection_id = $1;

-- name: RefreshCollectionCount :exec
UPDATE collections SET products_count = (SELECT count(*) FROM collection_products cp
  JOIN products p ON p.store_id = cp.store_id AND p.id = cp.product_id
  WHERE cp.collection_id = collections.id AND p.deleted_at IS NULL)
WHERE collections.id = $1;

-- name: CollectionProductsPage :many
SELECT p.id, p.title, p.handle, p.status, cp.position FROM collection_products cp
JOIN products p ON p.store_id = cp.store_id AND p.id = cp.product_id
WHERE cp.collection_id = sqlc.arg(collection_id) AND p.deleted_at IS NULL
ORDER BY cp.position, p.id
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- ---------- publications ----------

-- name: SetPublication :exec
INSERT INTO publications (store_id, resource_type, resource_id, channel) VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING;

-- name: RemovePublication :exec
DELETE FROM publications WHERE resource_type = $1 AND resource_id = $2 AND channel = $3;

-- name: PublicationsOf :many
SELECT channel FROM publications WHERE resource_type = $1 AND resource_id = $2 ORDER BY channel;

-- name: DeletePublicationsOf :exec
DELETE FROM publications WHERE resource_type = $1 AND resource_id = $2;

-- ---------- metafields ----------

-- name: ListMetafieldDefinitions :many
SELECT * FROM metafield_definitions WHERE owner_type = $1 ORDER BY pinned_position NULLS LAST, name;

-- name: GetMetafieldDefinition :one
SELECT * FROM metafield_definitions WHERE id = $1;

-- name: DefinitionFor :one
SELECT * FROM metafield_definitions WHERE owner_type = $1 AND namespace = $2 AND key = $3;

-- name: InsertMetafieldDefinition :one
INSERT INTO metafield_definitions (store_id, id, owner_type, namespace, key, name, description, type, validations,
  pinned_position, storefront_access)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: UpdateMetafieldDefinition :one
UPDATE metafield_definitions SET name = $2, description = $3, validations = $4, pinned_position = $5,
  storefront_access = $6, version = version + 1
WHERE id = $1 AND version = $7
RETURNING *;

-- name: DeleteMetafieldDefinition :one
DELETE FROM metafield_definitions WHERE id = $1 RETURNING *;

-- name: DeleteMetafieldsOfDefinition :exec
DELETE FROM metafields WHERE owner_type = $1 AND namespace = $2 AND key = $3;

-- name: OwnerMetafields :many
SELECT * FROM metafields WHERE owner_type = $1 AND owner_id = $2 ORDER BY namespace, key;

-- name: UpsertMetafield :one
INSERT INTO metafields (store_id, id, owner_type, owner_id, namespace, key, type, value)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (store_id, owner_type, owner_id, namespace, key) DO UPDATE SET type = excluded.type, value = excluded.value
RETURNING *;

-- name: DeleteMetafield :execrows
DELETE FROM metafields WHERE owner_type = $1 AND owner_id = $2 AND namespace = $3 AND key = $4;

-- name: DeleteOwnerMetafields :exec
DELETE FROM metafields WHERE owner_type = $1 AND owner_id = $2;

-- ---------- metaobjects ----------

-- name: ListMetaobjectDefinitions :many
SELECT * FROM metaobject_definitions ORDER BY name;

-- name: GetMetaobjectDefinition :one
SELECT * FROM metaobject_definitions WHERE id = $1;

-- name: GetMetaobjectDefinitionByType :one
SELECT * FROM metaobject_definitions WHERE type = $1;

-- name: InsertMetaobjectDefinition :one
INSERT INTO metaobject_definitions (store_id, id, type, name, description, fields, display_name_field, capabilities, storefront_access)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: UpdateMetaobjectDefinition :one
UPDATE metaobject_definitions SET name = $2, description = $3, fields = $4, display_name_field = $5, capabilities = $6,
  storefront_access = $7, version = version + 1
WHERE id = $1 AND version = $8
RETURNING *;

-- name: DeleteMetaobjectDefinition :execrows
DELETE FROM metaobject_definitions WHERE id = $1;

-- name: CountMetaobjectsOfDefinition :one
SELECT count(*) FROM metaobjects WHERE definition_id = $1;

-- name: ListMetaobjects :many
SELECT * FROM metaobjects WHERE type = $1
  AND (sqlc.narg(after_updated)::timestamptz IS NULL OR (updated_at, id) < (sqlc.narg(after_updated), sqlc.narg(after_id)::uuid))
ORDER BY updated_at DESC, id DESC LIMIT sqlc.arg(lim);

-- name: GetMetaobject :one
SELECT * FROM metaobjects WHERE id = $1;

-- name: InsertMetaobject :one
INSERT INTO metaobjects (store_id, id, definition_id, type, handle, fields, status)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: UpdateMetaobject :one
UPDATE metaobjects SET handle = $2, fields = $3, status = $4, version = version + 1
WHERE id = $1 AND version = $5
RETURNING *;

-- name: DeleteMetaobject :execrows
DELETE FROM metaobjects WHERE id = $1;

-- ---------- taxonomy ----------

-- name: TaxonomySearch :many
-- Ranked: exact name, then name starting with q, then a word in the name
-- starting with q, then anywhere in the path; shallower categories first.
-- Searches English and every translation.
SELECT * FROM taxonomy_categories
WHERE lower(full_name_en) LIKE '%' || lower(sqlc.arg(q)::text) || '%'
  OR (full_names::text ILIKE '%' || sqlc.arg(q)::text || '%'
    AND EXISTS (SELECT 1 FROM jsonb_each_text(full_names) f WHERE f.value ILIKE '%' || sqlc.arg(q)::text || '%'))
ORDER BY
  CASE
    WHEN lower(name_en) = lower(sqlc.arg(q)::text) OR EXISTS (SELECT 1 FROM jsonb_each_text(names) n WHERE lower(n.value) = lower(sqlc.arg(q)::text)) THEN 0
    WHEN lower(name_en) LIKE lower(sqlc.arg(q)::text) || '%'
      OR EXISTS (SELECT 1 FROM jsonb_each_text(names) n WHERE lower(n.value) LIKE lower(sqlc.arg(q)::text) || '%') THEN 1
    WHEN lower(name_en) ~ ('\m' || regexp_replace(lower(sqlc.arg(q)::text), '([^a-z0-9 ])', '\\\1', 'g')) THEN 2
    WHEN lower(name_en) LIKE '%' || lower(sqlc.arg(q)::text) || '%' THEN 3
    ELSE 4
  END,
  level, full_name_en
LIMIT 50;

-- name: TaxonomyChildren :many
SELECT * FROM taxonomy_categories WHERE parent_id IS NOT DISTINCT FROM sqlc.narg(parent_id)::text ORDER BY position, name_en;

-- name: GetTaxonomyCategory :one
SELECT * FROM taxonomy_categories WHERE id = $1;

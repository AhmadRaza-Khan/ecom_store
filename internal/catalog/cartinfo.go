package catalog

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// CartVariant is what the cart and checkout (module 11) show and price for
// a variant: Sooquna's cart line item fields.
type CartVariant struct {
	VariantID        uuid.UUID
	ProductID        uuid.UUID
	ProductTitle     string
	VariantTitle     string // "" for single-variant products
	Handle           string
	Vendor           string
	ProductType      string
	SKU              string
	Price            int64
	CompareAt        int64
	Taxable          bool
	TaxCode          string
	RequiresShipping bool
	GiftCard         bool
	WeightGrams      int64
	InventoryItemID  *uuid.UUID
	CollectionIDs    []uuid.UUID
	Image            string
	ImageAlt         string
	// Sellable: the product is active and published to the online store.
	Sellable bool
}

// CartVariants loads cart line data for variants inside tx (missing ids are left out).
func (s *Service) CartVariants(ctx context.Context, tx db.TenantTx, variantIDs []uuid.UUID) (map[uuid.UUID]CartVariant, error) {
	rows, err := tx.Query(ctx, `
		SELECT v.id, v.product_id, p.title, CASE WHEN v.title = 'Default Title' THEN '' ELSE v.title END, p.handle, p.vendor, p.product_type,
		       v.sku, v.price, coalesce(v.compare_at_price, 0), v.taxable, v.tax_code, v.requires_shipping AND NOT p.gift_card, p.gift_card,
		       v.weight_grams, v.inventory_item_id,
		       coalesce((SELECT array_agg(cp.collection_id) FROM collection_products cp
		                 WHERE cp.store_id = v.store_id AND cp.product_id = v.product_id), '{}'),
		       p.status = 'active' AND EXISTS (SELECT 1 FROM publications pub WHERE pub.store_id = p.store_id
		         AND pub.resource_type = 'product' AND pub.resource_id = p.id AND pub.channel = 'online_store')
		         -- a combined listing's parent is never sold (specs-v2/64)
		         AND p.combined_listing_role IS DISTINCT FROM 'parent',
		       -- the variant's image, else the product's first
		       coalesce((SELECT pm.asset_id FROM product_media pm WHERE pm.store_id = v.store_id AND pm.id = v.image_media_id),
		                (SELECT pm.asset_id FROM product_media pm WHERE pm.store_id = p.store_id AND pm.product_id = p.id AND pm.asset_id IS NOT NULL
		                 ORDER BY pm.position LIMIT 1)),
		       coalesce((SELECT pm.alt FROM product_media pm WHERE pm.store_id = v.store_id AND pm.id = v.image_media_id), '')
		FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1::uuid[]) AND p.deleted_at IS NULL`, variantIDs)
	if err != nil {
		return nil, err
	}
	type row struct {
		CartVariant
		asset *uuid.UUID
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var v row
		return v, r.Scan(&v.VariantID, &v.ProductID, &v.ProductTitle, &v.VariantTitle, &v.Handle, &v.Vendor, &v.ProductType, &v.SKU,
			&v.Price, &v.CompareAt, &v.Taxable, &v.TaxCode, &v.RequiresShipping, &v.GiftCard, &v.WeightGrams, &v.InventoryItemID,
			&v.CollectionIDs, &v.Sellable, &v.asset, &v.ImageAlt)
	})
	if err != nil {
		return nil, err
	}
	var assetIDs []uuid.UUID
	for _, v := range list {
		if v.asset != nil {
			assetIDs = append(assetIDs, *v.asset)
		}
	}
	assets, err := s.media.Views(ctx, tx, assetIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]CartVariant, len(list))
	for _, v := range list {
		if v.asset != nil {
			if a, ok := assets[*v.asset]; ok {
				v.Image = preview(a)
			}
		}
		out[v.VariantID] = v.CartVariant
	}
	return out, nil
}

// Media exposes the media service (checkout branding logo).
func (s *Service) Media() *media.Service { return s.media }

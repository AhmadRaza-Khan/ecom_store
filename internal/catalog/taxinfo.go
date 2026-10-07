package catalog

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/platform/db"
)

// VariantTaxInfo is what tax calculation needs about a variant (module 15).
type VariantTaxInfo struct {
	VariantID     uuid.UUID
	ProductID     uuid.UUID
	Title         string // "Product — Variant"
	Price         int64
	CompareAt     int64 // 0 when none
	Taxable       bool
	TaxCode       string
	CollectionIDs []uuid.UUID
}

// VariantTaxInfo loads tax inputs for variants inside tx (missing ids are left out).
func (s *Service) VariantTaxInfo(ctx context.Context, tx db.TenantTx, variantIDs []uuid.UUID) (map[uuid.UUID]VariantTaxInfo, error) {
	rows, err := tx.Query(ctx, `
		SELECT v.id, v.product_id,
		       p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' — ' || v.title END,
		       v.price, coalesce(v.compare_at_price, 0), v.taxable, v.tax_code,
		       coalesce((SELECT array_agg(cp.collection_id) FROM collection_products cp
		                 WHERE cp.store_id = v.store_id AND cp.product_id = v.product_id), '{}')
		FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1::uuid[]) AND p.deleted_at IS NULL`, variantIDs)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (VariantTaxInfo, error) {
		var v VariantTaxInfo
		return v, r.Scan(&v.VariantID, &v.ProductID, &v.Title, &v.Price, &v.CompareAt, &v.Taxable, &v.TaxCode, &v.CollectionIDs)
	})
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]VariantTaxInfo, len(list))
	for _, v := range list {
		out[v.VariantID] = v
	}
	return out, nil
}

// ResourceTitles names products, variants or collections by id (pickers and
// summaries in other modules). Unknown ids are left out.
func (s *Service) ResourceTitles(ctx context.Context, tx db.TenantTx, kind string, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	var sql string
	switch kind {
	case "product":
		sql = "SELECT id, title FROM products WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL"
	case "collection":
		sql = "SELECT id, title FROM collections WHERE id = ANY($1::uuid[])"
	case "variant":
		sql = `SELECT v.id, p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' — ' || v.title END
			FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id WHERE v.id = ANY($1::uuid[])`
	default:
		return map[uuid.UUID]string{}, nil
	}
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, sql, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		out[id] = title
	}
	return out, rows.Err()
}

// VariantShippingInfo is what shipping rate calculation needs (module 14).
type VariantShippingInfo struct {
	VariantID        uuid.UUID
	ProductID        uuid.UUID
	Title            string
	Price            int64
	WeightGrams      int64
	RequiresShipping bool
}

// VariantShippingInfo loads shipping inputs for variants inside tx (missing ids are left out).
func (s *Service) VariantShippingInfo(ctx context.Context, tx db.TenantTx, variantIDs []uuid.UUID) (map[uuid.UUID]VariantShippingInfo, error) {
	rows, err := tx.Query(ctx, `
		SELECT v.id, v.product_id,
		       p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' — ' || v.title END,
		       v.price, v.weight_grams, v.requires_shipping AND NOT p.gift_card
		FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1::uuid[]) AND p.deleted_at IS NULL`, variantIDs)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (VariantShippingInfo, error) {
		var v VariantShippingInfo
		return v, r.Scan(&v.VariantID, &v.ProductID, &v.Title, &v.Price, &v.WeightGrams, &v.RequiresShipping)
	})
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]VariantShippingInfo, len(list))
	for _, v := range list {
		out[v.VariantID] = v
	}
	return out, nil
}

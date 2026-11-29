package render

import (
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Bundles (specs-v2/51 §3, 18 §5): variant.components (what a bundle
// variant is made of) and product.bundle (kind; a mix-and-match box's
// sizes and the products customers pick from).

// variantComponents: [{variant, product, quantity, title}] (empty for a
// variant that isn't a bundle).
func (l *loader) variantComponents(variantID uuid.UUID) []any {
	out := []any{}
	rows, err := l.tx.Query(l.ctx, `SELECT c.component_variant_id, v.product_id, c.quantity, p.title,
		CASE WHEN v.title = 'Default Title' THEN '' ELSE v.title END, p.handle
		FROM bundle_components c JOIN variants v ON v.store_id = c.store_id AND v.id = c.component_variant_id
		JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE c.bundle_variant_id = $1 AND p.deleted_at IS NULL ORDER BY c.position`, variantID)
	if err != nil {
		l.st.logErr("variant.components", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var vid, pid uuid.UUID
		var qty int
		var title, vtitle, handle string
		if err := rows.Scan(&vid, &pid, &qty, &title, &vtitle, &handle); err != nil {
			l.st.logErr("variant.components", err)
			return out
		}
		out = append(out, map[string]any{"variant_id": vid.String(), "product_id": pid.String(), "quantity": qty, "title": title,
			"variant_title": vtitle, "product_handle": handle})
	}
	return out
}

// bundleObj is product.bundle: nil for a standard product.
func (l *loader) bundleObj(productID uuid.UUID) *Obj {
	var kind string
	if err := l.tx.QueryRow(l.ctx, `SELECT kind FROM products WHERE id = $1`, productID).Scan(&kind); err != nil || kind == "standard" {
		return nil
	}
	o := newObj("bundle", kind, map[string]any{"kind": kind, "sizes": []any{}, "items": []any{}, "allow_duplicates": true,
		"items_property": "_items"})
	if kind != "mix_match" {
		return o
	}
	var collection *uuid.UUID
	var variants []uuid.UUID
	var raw []byte
	var dup bool
	err := l.tx.QueryRow(l.ctx, `SELECT collection_id, variant_ids, sizes, allow_duplicates FROM mix_match_bundles WHERE product_id = $1`, productID).
		Scan(&collection, &variants, &raw, &dup)
	if errors.Is(err, pgx.ErrNoRows) {
		return o
	}
	if err != nil {
		l.st.logErr("product.bundle", err)
		return o
	}
	var sizes []struct {
		Count int   `json:"count"`
		Price int64 `json:"price"`
	}
	_ = json.Unmarshal(raw, &sizes)
	list := []any{}
	for _, z := range sizes {
		list = append(list, map[string]any{"count": z.Count, "price": z.Price})
	}
	o.Set("sizes", list)
	o.Set("allow_duplicates", dup)
	// The products to pick from (their variants are what goes in the box).
	rows, err := l.tx.Query(l.ctx, `SELECT DISTINCT p.handle, p.title FROM products p JOIN variants v ON v.store_id = p.store_id AND v.product_id = p.id
		WHERE p.deleted_at IS NULL AND p.status = 'active' AND p.kind = 'standard' AND NOT p.gift_card
		  AND (v.id = ANY($1) OR ($2::uuid IS NOT NULL AND EXISTS (SELECT 1 FROM collection_products cp WHERE cp.product_id = p.id AND cp.collection_id = $2)))
		ORDER BY p.title LIMIT 100`, variants, collection)
	if err != nil {
		l.st.logErr("product.bundle", err)
		return o
	}
	var handles []string
	for rows.Next() {
		var h, t string
		if rows.Scan(&h, &t) == nil {
			handles = append(handles, h)
		}
	}
	rows.Close()
	items := []any{}
	for _, h := range handles {
		if p, err := l.productByHandle(h); err == nil && p != nil {
			items = append(items, p)
		}
	}
	o.Set("items", items)
	// Only the listed variants of those products, when the box uses a list.
	ids := []any{}
	for _, v := range variants {
		ids = append(ids, v.String())
	}
	o.Set("variant_ids", ids)
	return o
}

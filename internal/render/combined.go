package render

import (
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Combined listings (specs-v2/64, 18 §5): product.combined_listing, the
// family a product belongs to; a family's parent page sends the shopper to
// a child; collections and search can show one card per family.

type familyChild struct {
	id          uuid.UUID
	value       string
	swatchColor *string
	swatchAsset *uuid.UUID
}

// family finds the family of a product: its parent, option name and
// published children (in order). ok is false outside a family.
func (l *loader) family(productID uuid.UUID) (parent uuid.UUID, option string, children []familyChild, ok bool) {
	err := l.tx.QueryRow(l.ctx, `SELECT l.parent_product_id, l.option_name FROM combined_listings l
		WHERE l.parent_product_id = $1 OR l.parent_product_id = (SELECT c.parent_product_id FROM combined_listing_children c WHERE c.child_product_id = $1)`,
		productID).Scan(&parent, &option)
	if errors.Is(err, pgx.ErrNoRows) {
		return parent, "", nil, false
	}
	if err != nil {
		l.st.logErr("product.combined_listing", err)
		return parent, "", nil, false
	}
	// nosemgrep: sql-string-concat -- publishedProduct is a fixed filter
	rows, err := l.tx.Query(l.ctx, `SELECT c.child_product_id, c.option_value, c.swatch_color, c.swatch_asset_id FROM combined_listing_children c
		JOIN products p ON p.store_id = c.store_id AND p.id = c.child_product_id
		WHERE c.parent_product_id = $1 AND `+publishedProduct+` ORDER BY c.position`, parent)
	if err != nil {
		l.st.logErr("product.combined_listing", err)
		return parent, "", nil, false
	}
	children, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (familyChild, error) {
		var c familyChild
		return c, r.Scan(&c.id, &c.value, &c.swatchColor, &c.swatchAsset)
	})
	if err != nil {
		l.st.logErr("product.combined_listing", err)
		return parent, "", nil, false
	}
	return parent, option, children, true
}

// combinedObj is product.combined_listing (nil outside a family).
func (l *loader) combinedObj(productID uuid.UUID) *Obj {
	parent, option, children, ok := l.family(productID)
	if !ok || len(children) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(children))
	for i, c := range children {
		ids[i] = c.id
	}
	objs, err := l.productsByIDs(ids)
	if err != nil {
		l.st.logErr("product.combined_listing", err)
		return nil
	}
	byID := map[string]*Obj{}
	for _, o := range objs {
		byID[o.Str("id")] = o
	}
	role := "child"
	if parent == productID {
		role = "parent"
	}
	selected := ""
	available := false
	list := make([]any, 0, len(children))
	for _, c := range children {
		p := byID[c.id.String()]
		if p == nil {
			continue
		}
		avail, _ := p.Get("available").(bool)
		available = available || avail
		swatch := map[string]any{"color": nil, "image": nil}
		if c.swatchColor != nil {
			swatch["color"] = *c.swatchColor
		}
		if c.swatchAsset != nil {
			if img := l.imageObj(*c.swatchAsset, c.value, 1); img != nil {
				swatch["image"] = img
			}
		}
		isSel := c.id == productID
		if isSel {
			selected = c.value
		}
		list = append(list, map[string]any{"product": p, "title": p.Get("title"), "url": p.Get("url"), "handle": p.Get("handle"),
			"option_value": c.value, "value": c.value, "swatch": swatch, "available": avail, "selected": isSel, "price": p.Get("price"),
			"featured_image": p.Get("featured_image")})
	}
	if len(list) == 0 {
		return nil
	}
	return newObj("combined_listing", option, map[string]any{"role": role, "option_name": option, "name": option, "selected_value": selected,
		"parent_id": parent.String(), "children": list, "available": available})
}

// familyEntry is where a family's parent page sends the shopper: the first
// child that's available, else the first one ("" when it has none).
func (l *loader) familyEntry(productID uuid.UUID) string {
	parent, _, children, ok := l.family(productID)
	if !ok || parent != productID || len(children) == 0 {
		return ""
	}
	ids := make([]uuid.UUID, len(children))
	for i, c := range children {
		ids[i] = c.id
	}
	objs, err := l.productsByIDs(ids)
	if err != nil || len(objs) == 0 {
		return ""
	}
	for _, o := range objs {
		if a, _ := o.Get("available").(bool); a {
			return o.Str("url")
		}
	}
	return objs[0].Str("url")
}

// familyDisplay: does this listing show one card per family? (a collection's
// setting, or the store's search setting)
func (st *state) familyDisplay(collection *uuid.UUID) bool {
	var v string
	var err error
	if collection != nil {
		err = st.tx.QueryRow(st.ctx, `SELECT combined_display FROM collections WHERE id = $1`, *collection).Scan(&v)
	} else {
		err = st.tx.QueryRow(st.ctx, `SELECT search_display FROM combined_listing_settings`).Scan(&v)
	}
	return err == nil && v == "family"
}

// familyFilter keeps one product per family in a collection: the family's
// first product there (by position, then id). Families' parents are never
// listed.
const familyFilter = ` AND NOT EXISTS (SELECT 1 FROM combined_listing_children me
	JOIN combined_listing_children sib ON sib.store_id = me.store_id AND sib.parent_product_id = me.parent_product_id AND sib.child_product_id <> me.child_product_id
	JOIN collection_products cp2 ON cp2.store_id = sib.store_id AND cp2.product_id = sib.child_product_id AND cp2.collection_id = cp.collection_id
	JOIN products p2 ON p2.store_id = sib.store_id AND p2.id = sib.child_product_id
	WHERE me.store_id = p.store_id AND me.child_product_id = p.id AND p2.deleted_at IS NULL AND p2.status = 'active'
	  AND (cp2.position, p2.id) < (cp.position, p.id))`

const notFamilyParent = ` AND p.combined_listing_role IS DISTINCT FROM 'parent'`

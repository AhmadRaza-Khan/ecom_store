package render

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// loader reads store data for one render inside its transaction, batching
// lists (one query per product page, not per product) and memoizing.
type loader struct {
	ctx      context.Context
	tx       db.TenantTx
	r        *Renderer
	st       *state
	products map[uuid.UUID]*Obj
	colls    map[uuid.UUID]*Obj
	assets   map[uuid.UUID]media.Asset
}

const publishedProduct = `p.deleted_at IS NULL AND p.status = 'active' AND EXISTS (SELECT 1 FROM publications pub
	WHERE pub.store_id = p.store_id AND pub.resource_type = 'product' AND pub.resource_id = p.id AND pub.channel = 'online_store')`

const publishedCollection = `(c.published_at IS NULL OR c.published_at <= now()) AND EXISTS (SELECT 1 FROM publications pub
	WHERE pub.store_id = c.store_id AND pub.resource_type = 'collection' AND pub.resource_id = c.id AND pub.channel = 'online_store')`

type productRow struct {
	ID          uuid.UUID
	Title       string
	Handle      string
	Body        string
	Type        string
	Vendor      string
	Suffix      string
	SEOTitle    string
	SEODesc     string
	GiftCard    bool
	PublishedAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Tags        []string
	// Store features (39): published review average and count; the
	// bestseller rank (nil: not in the top sellers).
	Rating      *float64
	RatingCount int
	SalesRank   *int
}

const productCols = `p.id, p.title, p.handle, p.body_html, p.product_type, p.vendor, p.template_suffix, p.seo_title, p.seo_description,
	p.gift_card, p.published_at, p.created_at, p.updated_at,
	coalesce((SELECT array_agg(t.tag ORDER BY t.tag) FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id), '{}'),
	p.rating::float8, p.rating_count, (SELECT r.rank FROM product_sales_ranks r WHERE r.store_id = p.store_id AND r.product_id = p.id)`

func scanProduct(r pgx.Row) (productRow, error) {
	var p productRow
	err := r.Scan(&p.ID, &p.Title, &p.Handle, &p.Body, &p.Type, &p.Vendor, &p.Suffix, &p.SEOTitle, &p.SEODesc, &p.GiftCard,
		&p.PublishedAt, &p.CreatedAt, &p.UpdatedAt, &p.Tags, &p.Rating, &p.RatingCount, &p.SalesRank)
	return p, err
}

// productByHandle loads a published product (nil when there's none).
func (l *loader) productByHandle(handle string) (*Obj, error) {
	where, arg := `p.handle = $1`, any(handle)
	if id, ok := l.resourceByHandle("product", handle); ok {
		where, arg = `p.id = $1::uuid`, id
	}
	rows, err := l.tx.Query(l.ctx, `SELECT `+productCols+` FROM products p WHERE `+where+` AND `+publishedProduct, arg)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (productRow, error) { return scanProduct(r) })
	if err != nil || len(list) == 0 {
		return nil, err
	}
	objs, err := l.buildProducts(list)
	if err != nil {
		return nil, err
	}
	return objs[0], nil
}

// productsByIDs loads published products in the given order.
func (l *loader) productsByIDs(ids []uuid.UUID) ([]*Obj, error) {
	var missing []uuid.UUID
	for _, id := range ids {
		if _, ok := l.products[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		rows, err := l.tx.Query(l.ctx, `SELECT `+productCols+` FROM products p WHERE p.id = ANY($1) AND `+publishedProduct, missing)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (productRow, error) { return scanProduct(r) })
		if err != nil {
			return nil, err
		}
		if _, err := l.buildProducts(list); err != nil {
			return nil, err
		}
	}
	out := make([]*Obj, 0, len(ids))
	for _, id := range ids {
		if p, ok := l.products[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

type variantRow struct {
	ID, ProductID     uuid.UUID
	Title             string
	O1, O2, O3        *string
	SKU, Barcode      string
	Price             int64
	CompareAt         *int64
	Taxable, Shipping bool
	Grams             int64
	Unit              string
	ItemID            *uuid.UUID
	Policy            string
	ImageMedia        *uuid.UUID
	Tracked           bool
	Available         int64
	// Pre-order (specs-v2/52): on, its date, what's left (nil: no maximum).
	PreOrder bool
	ShipDate string
	PreLeft  *int64
}

type mediaRow struct {
	ID, ProductID uuid.UUID
	Asset         *uuid.UUID
	Kind          string
	External      *string
	Alt           string
	Position      int
	Sources       []byte // product_media.sources (a 3D model's USDZ)
}

// buildProducts makes product objects with their variants, options and
// media (three queries for the whole list).
func (l *loader) buildProducts(list []productRow) ([]*Obj, error) {
	if len(list) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, len(list))
	for i, p := range list {
		ids[i] = p.ID
	}
	rows, err := l.tx.Query(l.ctx, `SELECT v.id, v.product_id, v.title, v.option1, v.option2, v.option3, v.sku, v.barcode, v.price, v.compare_at_price,
		v.taxable, v.requires_shipping, v.weight_grams, v.weight_unit, v.inventory_item_id, v.inventory_policy::text, v.image_media_id,
		coalesce(i.tracked, false) OR b.n IS NOT NULL, coalesce(b.n, (SELECT sum(lv.available) FROM inventory_levels lv WHERE lv.store_id = v.store_id
		  AND lv.inventory_item_id = v.inventory_item_id), 0)
		FROM variants v LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id
		-- Bundles (specs-v2/51): sold out when any component is.
		LEFT JOIN LATERAL (SELECT bundle_available(v.id) AS n WHERE EXISTS (SELECT 1 FROM bundle_components c WHERE c.bundle_variant_id = v.id)) b ON true
		WHERE v.product_id = ANY($1) ORDER BY v.position`, ids)
	if err != nil {
		return nil, err
	}
	variants0, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (variantRow, error) {
		var v variantRow
		return v, r.Scan(&v.ID, &v.ProductID, &v.Title, &v.O1, &v.O2, &v.O3, &v.SKU, &v.Barcode, &v.Price, &v.CompareAt, &v.Taxable, &v.Shipping,
			&v.Grams, &v.Unit, &v.ItemID, &v.Policy, &v.ImageMedia, &v.Tracked, &v.Available)
	})
	if err != nil {
		return nil, err
	}
	// Pre-orders (specs-v2/52).
	pre := map[uuid.UUID]variantRow{}
	if prows, err := l.tx.Query(l.ctx, `SELECT s.variant_id, coalesce(to_char(s.expected_ship_date, 'YYYY-MM-DD'), ''), preorder_remaining(s.variant_id)
		FROM preorder_settings s JOIN variants v ON v.store_id = s.store_id AND v.id = s.variant_id
		WHERE v.product_id = ANY($1) AND preorder_active(s.variant_id)`, ids); err == nil {
		for prows.Next() {
			var id uuid.UUID
			var x variantRow
			var left *int64
			if prows.Scan(&id, &x.ShipDate, &left) == nil {
				x.PreOrder, x.PreLeft = true, left
				pre[id] = x
			}
		}
		prows.Close()
	}
	for i := range variants0 {
		if x, ok := pre[variants0[i].ID]; ok {
			variants0[i].PreOrder, variants0[i].ShipDate, variants0[i].PreLeft = true, x.ShipDate, x.PreLeft
		}
	}
	variants := variants0
	rows, err = l.tx.Query(l.ctx, `SELECT id, product_id, asset_id, kind::text, external_url, alt, position, sources FROM product_media
		WHERE product_id = ANY($1) ORDER BY position`, ids)
	if err != nil {
		return nil, err
	}
	medias, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (mediaRow, error) {
		var m mediaRow
		return m, r.Scan(&m.ID, &m.ProductID, &m.Asset, &m.Kind, &m.External, &m.Alt, &m.Position, &m.Sources)
	})
	if err != nil {
		return nil, err
	}
	type optRow struct {
		ProductID uuid.UUID
		Name      string
		Position  int
		Values    []string
		Swatches  []*string
		Images    []*uuid.UUID
	}
	rows, err = l.tx.Query(l.ctx, `SELECT o.product_id, o.name, o.position,
		array_agg(ov.value ORDER BY ov.position), array_agg(ov.swatch_color ORDER BY ov.position), array_agg(ov.swatch_asset_id ORDER BY ov.position)
		FROM product_options o JOIN product_option_values ov ON ov.store_id = o.store_id AND ov.option_id = o.id
		WHERE o.product_id = ANY($1) GROUP BY o.product_id, o.name, o.position ORDER BY o.position`, ids)
	if err != nil {
		return nil, err
	}
	opts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (optRow, error) {
		var o optRow
		return o, r.Scan(&o.ProductID, &o.Name, &o.Position, &o.Values, &o.Swatches, &o.Images)
	})
	if err != nil {
		return nil, err
	}
	var assetIDs []uuid.UUID
	for _, m := range medias {
		if m.Asset != nil {
			assetIDs = append(assetIDs, *m.Asset)
		}
	}
	if err := l.loadAssets(assetIDs); err != nil {
		return nil, err
	}
	byProduct := func(id uuid.UUID) ([]variantRow, []mediaRow, []optRow) {
		var vs []variantRow
		var ms []mediaRow
		var os []optRow
		for _, v := range variants {
			if v.ProductID == id {
				vs = append(vs, v)
			}
		}
		for _, m := range medias {
			if m.ProductID == id {
				ms = append(ms, m)
			}
		}
		for _, o := range opts {
			if o.ProductID == id {
				os = append(os, o)
			}
		}
		return vs, ms, os
	}
	strIDs := make([]string, len(list))
	for i, p := range list {
		strIDs[i] = p.ID.String()
	}
	trs := l.tr("product", strIDs...)
	out := make([]*Obj, 0, len(list))
	for _, p := range list {
		vs, ms, os := byProduct(p.ID)
		var options []productOption
		for _, o := range os {
			options = append(options, productOption{Name: o.Name, Position: o.Position, Values: slices.Clone(o.Values), Swatches: o.Swatches, SwatchImages: o.Images})
		}
		l.translateProduct(&p, options, vs, trs[p.ID.String()])
		obj := l.productObj(p, vs, ms, options)
		l.products[p.ID] = obj
		out = append(out, obj)
	}
	return out, nil
}

type productOption struct {
	Name     string
	Position int
	Values   []string
	Swatches []*string
	// SwatchImages: an image per value (fabric, pattern) for swatches.
	SwatchImages []*uuid.UUID
}

func (l *loader) loadAssets(ids []uuid.UUID) error {
	var need []uuid.UUID
	for _, id := range ids {
		if _, ok := l.assets[id]; !ok {
			need = append(need, id)
		}
	}
	if len(need) == 0 {
		return nil
	}
	got, err := l.r.media.Views(l.ctx, l.tx, need)
	if err != nil {
		return err
	}
	for id, a := range got {
		l.assets[id] = a
	}
	return nil
}

// asset returns a loaded asset (loading single ones on demand).
func (l *loader) asset(id uuid.UUID) (media.Asset, bool) {
	if a, ok := l.assets[id]; ok {
		return a, true
	}
	if err := l.loadAssets([]uuid.UUID{id}); err != nil {
		l.st.logErr("asset", err)
		return media.Asset{}, false
	}
	a, ok := l.assets[id]
	return a, ok
}

// ---------- collections ----------

type collRow struct {
	ID          uuid.UUID
	Title       string
	Handle      string
	Body        string
	Image       *uuid.UUID
	Sort        string
	Suffix      string
	SEOTitle    string
	SEODesc     string
	Count       int
	PublishedAt *time.Time
	UpdatedAt   time.Time
}

const collCols = `c.id, c.title, c.handle, c.body_html, c.image_asset_id, c.sort_order::text, c.template_suffix, c.seo_title, c.seo_description,
	c.products_count, c.published_at, c.updated_at`

func scanColl(r pgx.Row) (collRow, error) {
	var c collRow
	err := r.Scan(&c.ID, &c.Title, &c.Handle, &c.Body, &c.Image, &c.Sort, &c.Suffix, &c.SEOTitle, &c.SEODesc, &c.Count, &c.PublishedAt, &c.UpdatedAt)
	return c, err
}

func (l *loader) collectionByHandle(handle string) (*Obj, error) {
	where, arg := `c.handle = $1`, any(handle)
	if id, ok := l.resourceByHandle("collection", handle); ok {
		where, arg = `c.id = $1::uuid`, id
	}
	rows, err := l.tx.Query(l.ctx, `SELECT `+collCols+` FROM collections c WHERE `+where+` AND `+publishedCollection, arg)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (collRow, error) { return scanColl(r) })
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return l.collectionObj(list[0]), nil
}

func (l *loader) collectionsByIDs(ids []uuid.UUID) ([]*Obj, error) {
	rows, err := l.tx.Query(l.ctx, `SELECT `+collCols+` FROM collections c WHERE c.id = ANY($1) AND `+publishedCollection, ids)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (collRow, error) { return scanColl(r) })
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]collRow{}
	var images []uuid.UUID
	for _, c := range list {
		byID[c.ID] = c
		if c.Image != nil {
			images = append(images, *c.Image)
		}
	}
	if err := l.loadAssets(images); err != nil {
		return nil, err
	}
	out := []*Obj{}
	for _, id := range ids {
		if c, ok := byID[id]; ok {
			out = append(out, l.collectionObj(c))
		}
	}
	return out, nil
}

// allCollections lists published collections (collections page, menus).
func (l *loader) allCollections(limit int) ([]*Obj, error) {
	rows, err := l.tx.Query(l.ctx, `SELECT c.id FROM collections c WHERE `+publishedCollection+` ORDER BY lower(c.title) LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	return l.collectionsByIDs(ids)
}

var sortSQL = map[string]string{
	"manual":          "cp.position, p.created_at DESC",
	"best-selling":    "cp.position, p.created_at DESC",
	"title-ascending": "lower(p.title), p.id", "title-descending": "lower(p.title) DESC, p.id",
	"price-ascending":   "(SELECT min(v.price) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id), p.id",
	"price-descending":  "(SELECT min(v.price) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id) DESC, p.id",
	"created-ascending": "p.created_at, p.id", "created-descending": "p.created_at DESC, p.id",
}

// SortOptions in Sooquna's sort_by values.
var SortOptions = []string{"manual", "best-selling", "title-ascending", "title-descending", "price-ascending", "price-descending",
	"created-ascending", "created-descending"}

// dbSort maps our collection_sort enum to sort_by values.
func dbSort(s string) string {
	switch s {
	case "best_selling":
		return "best-selling"
	case "title_asc":
		return "title-ascending"
	case "title_desc":
		return "title-descending"
	case "price_asc":
		return "price-ascending"
	case "price_desc":
		return "price-descending"
	case "created_desc":
		return "created-descending"
	case "created_asc":
		return "created-ascending"
	}
	return "manual"
}

// collectionPage loads one page of a collection's products (nil collection
// = all products).
func (l *loader) collectionPage(collection *uuid.UUID, sortBy string, offset, limit int) ([]any, int, error) {
	order, ok := sortSQL[sortBy]
	if !ok {
		order = sortSQL["manual"]
	}
	var rows pgx.Rows
	var err error
	var total int
	if collection != nil {
		where := publishedProduct + notFamilyParent
		if l.st.familyDisplay(collection) {
			where += familyFilter
		}
		// nosemgrep: sql-string-concat -- fixed filters and a fixed sort order
		if err := l.tx.QueryRow(l.ctx, `SELECT count(*) FROM collection_products cp JOIN products p ON p.store_id = cp.store_id AND p.id = cp.product_id
			WHERE cp.collection_id = $1 AND `+where, *collection).Scan(&total); err != nil {
			return nil, 0, err
		}
		// nosemgrep: sql-string-concat -- fixed filters and a fixed sort order
		rows, err = l.tx.Query(l.ctx, `SELECT p.id FROM collection_products cp JOIN products p ON p.store_id = cp.store_id AND p.id = cp.product_id
			WHERE cp.collection_id = $1 AND `+where+` ORDER BY `+order+` OFFSET $2 LIMIT $3`, *collection, offset, limit)
	} else {
		order = strings.ReplaceAll(order, "cp.position, ", "")
		// nosemgrep: sql-string-concat -- fixed filters and a fixed sort order
		if err := l.tx.QueryRow(l.ctx, `SELECT count(*) FROM products p WHERE `+publishedProduct+notFamilyParent).Scan(&total); err != nil {
			return nil, 0, err
		}
		// nosemgrep: sql-string-concat -- fixed filters and a fixed sort order
		rows, err = l.tx.Query(l.ctx, `SELECT p.id FROM products p WHERE `+publishedProduct+notFamilyParent+` ORDER BY `+order+` OFFSET $1 LIMIT $2`,
			offset, limit)
	}
	if err != nil {
		return nil, 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, 0, err
	}
	objs, err := l.productsByIDs(ids)
	return list(objs), total, err
}

// search finds products by title, vendor, type, tag or SKU (module 25
// replaces this with Meilisearch).
func (l *loader) search(q string, offset, limit int) ([]any, int, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return []any{}, 0, nil
	}
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
	where := publishedProduct + ` AND (lower(p.title) LIKE $1 OR lower(p.vendor) LIKE $1 OR lower(p.product_type) LIKE $1
		OR EXISTS (SELECT 1 FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id AND lower(t.tag) LIKE $1)
		OR EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND lower(v.sku) LIKE $1))`
	var total int
	if err := l.tx.QueryRow(l.ctx, `SELECT count(*) FROM products p WHERE `+where, like).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := l.tx.Query(l.ctx, `SELECT p.id FROM products p WHERE `+where+`
		ORDER BY (lower(p.title) LIKE $4) DESC, p.created_at DESC OFFSET $2 LIMIT $3`, like, offset, limit, strings.ToLower(q)+"%")
	if err != nil {
		return nil, 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, 0, err
	}
	objs, err := l.productsByIDs(ids)
	return list(objs), total, err
}

// recommendations: products sharing a collection, then newest.
func (l *loader) recommendations(productID uuid.UUID, limit int) ([]any, error) {
	rows, err := l.tx.Query(l.ctx, `SELECT p.id FROM products p WHERE p.id <> $1 AND `+publishedProduct+`
		ORDER BY EXISTS (SELECT 1 FROM collection_products a JOIN collection_products b ON b.store_id = a.store_id AND b.collection_id = a.collection_id
		  WHERE a.store_id = p.store_id AND a.product_id = $1 AND b.product_id = p.id) DESC, p.created_at DESC LIMIT $2`, productID, limit)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	objs, err := l.productsByIDs(ids)
	return list(objs), err
}

// productCollections: the collections a product is in.
func (l *loader) productCollections(productID uuid.UUID) ([]any, error) {
	rows, err := l.tx.Query(l.ctx, `SELECT collection_id FROM collection_products WHERE product_id = $1`, productID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	objs, err := l.collectionsByIDs(ids)
	return list(objs), err
}

// metafields returns owner metafields grouped by namespace (only those
// definitions open to the storefront, or undefined ones).
func (l *loader) metafields(ownerType string, ownerID uuid.UUID) map[string]any {
	out := map[string]any{}
	rows, err := l.tx.Query(l.ctx, `SELECT m.namespace, m.key, m.type, m.value FROM metafields m
		WHERE m.owner_type = $1 AND m.owner_id = $2 AND NOT EXISTS (SELECT 1 FROM metafield_definitions d WHERE d.store_id = m.store_id
		  AND d.owner_type = m.owner_type AND d.namespace = m.namespace AND d.key = m.key AND NOT d.storefront_access AND m.namespace <> 'custom')`,
		ownerType, ownerID)
	if err != nil {
		l.st.logErr("metafields", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var ns, key, typ string
		var raw []byte
		if err := rows.Scan(&ns, &key, &typ, &raw); err != nil {
			return out
		}
		var v any
		_ = json.Unmarshal(raw, &v)
		group, _ := out[ns].(map[string]any)
		if group == nil {
			group = map[string]any{}
			out[ns] = group
		}
		group[key] = newObj("metafield", fmt.Sprint(v), map[string]any{"value": v, "type": typ, "key": key, "namespace": ns})
	}
	return out
}

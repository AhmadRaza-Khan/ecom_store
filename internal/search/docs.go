package search

import (
	"context"
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// Index names (prefixed per environment / test). Shared across stores:
// store_id is always filtered (specs 25 §1).
const (
	IdxProducts    = "sf_products"
	IdxContent     = "sf_content"
	IdxAdmProducts = "adm_products"
	IdxOrders      = "adm_orders"
	IdxCustomers   = "adm_customers"
)

// docID is "{store}_{entity}" (Meilisearch ids allow [A-Za-z0-9_-]).
func docID(store, id uuid.UUID) string { return store.String() + "_" + id.String() }

// productDoc is one product in sf_products / adm_products (specs 25 §4).
// Searchable text is normalized (t, tags_n …); display fields stay as-is.
type productDoc struct {
	ID            string   `json:"id"`
	StoreID       string   `json:"store_id"`
	ProductID     string   `json:"product_id"`
	Locale        string   `json:"locale"`
	Title         string   `json:"title"`
	Handle        string   `json:"handle"`
	Status        string   `json:"status"`
	Published     bool     `json:"published"` // online store
	T             string   `json:"t"`
	Vendor        string   `json:"vendor"`
	VendorN       string   `json:"vendor_n"`
	ProductType   string   `json:"product_type"`
	TypeN         string   `json:"type_n"`
	Tags          []string `json:"tags"`
	TagsN         []string `json:"tags_n"`
	Category      []string `json:"category"` // the category and its ancestors
	CollectionIDs []string `json:"collection_ids"`
	Desc          string   `json:"desc"`
	SKU           []string `json:"sku"`
	Barcode       []string `json:"barcode"`
	Opts          []string `json:"opts"`      // "size:M", "color:Red" (filters)
	MF            []string `json:"mfs"`       // "custom.material:linen" (metafield filters)
	KW            string   `json:"kw"`        // synonyms of words in the product
	FamilyID      string   `json:"family_id"` // combined listing family (its parent), else the product (specs-v2/64)
	PriceMin      int64    `json:"price_min"`
	PriceMax      int64    `json:"price_max"`
	CompareAtMin  int64    `json:"compare_at_min"`
	Available     bool     `json:"available"`
	AvailRank     int      `json:"avail"` // 1 in stock (ranking: in stock first)
	PublishedAt   int64    `json:"published_at"`
	CreatedAt     int64    `json:"created_at"`
	BestSelling   int64    `json:"best_selling"`
	Boost         int      `json:"boost"`
	Image         string   `json:"image,omitempty"`
	UpdatedAt     int64    `json:"updated_at"`
	RV            int64    `json:"rv"` // reindex version
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

func stripHTML(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// optKey is an option or metafield name as used in filter values.
func optKey(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), "_")) }

const productDocSQL = `SELECT p.id, p.title, p.handle, p.body_html, p.status::text, p.product_type, p.vendor, coalesce(p.category_id, ''),
	p.published_at, p.created_at, p.updated_at, p.deleted_at IS NOT NULL,
	EXISTS (SELECT 1 FROM publications pub WHERE pub.store_id = p.store_id AND pub.resource_type = 'product' AND pub.resource_id = p.id
	  AND pub.channel = 'online_store'),
	coalesce((SELECT array_agg(t.tag ORDER BY t.tag) FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id), '{}'),
	coalesce((SELECT array_agg(cp.collection_id::text) FROM collection_products cp WHERE cp.store_id = p.store_id AND cp.product_id = p.id), '{}'),
	coalesce((WITH RECURSIVE up AS (SELECT id, parent_id FROM taxonomy_categories WHERE id = p.category_id
	  UNION ALL SELECT c.id, c.parent_id FROM taxonomy_categories c JOIN up ON c.id = up.parent_id) SELECT array_agg(id) FROM up), '{}'),
	coalesce((SELECT sum(ol.quantity - ol.refunded_quantity) FROM order_lines ol JOIN orders o ON o.store_id = ol.store_id AND o.id = ol.order_id
	  WHERE ol.store_id = p.store_id AND ol.product_id = p.id AND o.created_at > now() - interval '90 days' AND o.cancelled_at IS NULL), 0),
	coalesce((SELECT a.storage_key FROM product_media pm JOIN assets a ON a.store_id = pm.store_id AND a.id = pm.asset_id
	  WHERE pm.store_id = p.store_id AND pm.product_id = p.id ORDER BY pm.position LIMIT 1), ''),
	-- Combined listings (specs-v2/64): the family, and whether this is a
	-- family's parent (never shown itself).
	coalesce((SELECT c.parent_product_id::text FROM combined_listing_children c WHERE c.store_id = p.store_id AND c.child_product_id = p.id), p.id::text),
	coalesce(p.combined_listing_role, '') = 'parent'
	FROM products p WHERE p.id = ANY($1)`

type variantRow struct {
	price, compareAt int64
	sku, barcode     string
	opts             []string
	available        bool
}

// buildProducts reads products (with variants, options, metafields) and
// returns their documents; missing or deleted ids come back in gone.
func (ix *Indexer) buildProducts(ctx context.Context, tx db.TenantTx, ids []uuid.UUID, syn *synonyms, rv int64) (docs []productDoc, gone []uuid.UUID, err error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	store := tx.StoreID()
	var locale string
	_ = tx.QueryRow(ctx, `SELECT primary_locale FROM store_context_by_id($1)`, store).Scan(&locale)
	rows, err := tx.Query(ctx, productDocSQL, ids)
	if err != nil {
		return nil, nil, err
	}
	byID := map[uuid.UUID]*productDoc{}
	found := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		var d productDoc
		var body, category string
		var publishedAt *time.Time
		var created, updated time.Time
		var deleted, online bool
		var sold int64
		var image string
		var familyParent bool
		if err := rows.Scan(&id, &d.Title, &d.Handle, &body, &d.Status, &d.ProductType, &d.Vendor, &category, &publishedAt, &created, &updated,
			&deleted, &online, &d.Tags, &d.CollectionIDs, &d.Category, &sold, &image, &d.FamilyID, &familyParent); err != nil {
			rows.Close()
			return nil, nil, err
		}
		found[id] = true
		if deleted {
			continue
		}
		d.ID, d.StoreID, d.ProductID, d.Locale = docID(store, id), store.String(), id.String(), locale
		d.Published = online && d.Status == "active" && !familyParent
		d.T, d.VendorN, d.TypeN, d.TagsN = Normalize(d.Title), Normalize(d.Vendor), Normalize(d.ProductType), normAll(d.Tags)
		d.Desc = truncate(Normalize(stripHTML(body)), 2000)
		if publishedAt != nil {
			d.PublishedAt = publishedAt.Unix()
		}
		d.CreatedAt, d.UpdatedAt, d.BestSelling, d.Image, d.RV = created.Unix(), updated.Unix(), sold, image, rv
		d.SKU, d.Barcode, d.Opts, d.MF = []string{}, []string{}, []string{}, []string{}
		byID[id] = &d
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		if !found[id] || byID[id] == nil {
			gone = append(gone, id)
		}
	}
	live := make([]uuid.UUID, 0, len(byID))
	for id := range byID {
		live = append(live, id)
	}
	if len(live) == 0 {
		return nil, gone, nil
	}
	// Variants: prices, SKUs, option values, availability.
	vrows, err := tx.Query(ctx, `SELECT v.product_id, v.price, coalesce(v.compare_at_price, 0), coalesce(v.sku, ''), coalesce(v.barcode, ''),
		array_remove(ARRAY[
		  (SELECT o.name || ':' || v.option1 FROM product_options o WHERE o.store_id = v.store_id AND o.product_id = v.product_id AND o.position = 1),
		  (SELECT o.name || ':' || v.option2 FROM product_options o WHERE o.store_id = v.store_id AND o.product_id = v.product_id AND o.position = 2),
		  (SELECT o.name || ':' || v.option3 FROM product_options o WHERE o.store_id = v.store_id AND o.product_id = v.product_id AND o.position = 3)], NULL),
		NOT coalesce(i.tracked, false) OR v.inventory_policy::text = 'continue'
		  OR coalesce((SELECT sum(lv.available) FROM inventory_levels lv WHERE lv.store_id = v.store_id AND lv.inventory_item_id = v.inventory_item_id), 0) > 0
		FROM variants v LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id
		WHERE v.product_id = ANY($1)`, live)
	if err != nil {
		return nil, nil, err
	}
	first := map[uuid.UUID]bool{}
	for vrows.Next() {
		var pid uuid.UUID
		var v variantRow
		if err := vrows.Scan(&pid, &v.price, &v.compareAt, &v.sku, &v.barcode, &v.opts, &v.available); err != nil {
			vrows.Close()
			return nil, nil, err
		}
		d := byID[pid]
		if !first[pid] || v.price < d.PriceMin {
			d.PriceMin = v.price
		}
		if !first[pid] || v.price > d.PriceMax {
			d.PriceMax = v.price
		}
		if v.compareAt > 0 && (d.CompareAtMin == 0 || v.compareAt < d.CompareAtMin) {
			d.CompareAtMin = v.compareAt
		}
		first[pid] = true
		if v.sku != "" {
			d.SKU = append(d.SKU, strings.ToLower(v.sku))
		}
		if v.barcode != "" {
			d.Barcode = append(d.Barcode, v.barcode)
		}
		// Option values count toward filters only when that variant can be bought.
		for _, o := range v.opts {
			name, val, _ := strings.Cut(o, ":")
			key := optKey(name) + ":" + val
			if v.available && !contains(d.Opts, key) {
				d.Opts = append(d.Opts, key)
			}
		}
		if v.available {
			d.Available = true
		}
	}
	vrows.Close()
	if err := vrows.Err(); err != nil {
		return nil, nil, err
	}
	// Metafields usable as filters (simple values only).
	mrows, err := tx.Query(ctx, `SELECT owner_id, namespace || '.' || key, type, value FROM metafields
		WHERE owner_type = 'product' AND owner_id = ANY($1) AND type IN ('boolean', 'single_line_text_field', 'number_integer', 'number_decimal',
		'list.single_line_text_field')`, live)
	if err != nil {
		return nil, nil, err
	}
	for mrows.Next() {
		var pid uuid.UUID
		var key, typ string
		var raw []byte
		if err := mrows.Scan(&pid, &key, &typ, &raw); err != nil {
			mrows.Close()
			return nil, nil, err
		}
		for _, v := range metaValues(typ, raw) {
			byID[pid].MF = append(byID[pid].MF, strings.ToLower(key)+":"+v)
		}
	}
	mrows.Close()
	for _, id := range live {
		d := byID[id]
		if d.Available {
			d.AvailRank = 1
		}
		if syn != nil {
			d.KW = syn.expand(strings.Join(append([]string{d.T, d.TypeN, d.VendorN, d.Desc}, d.TagsN...), " "))
		}
		docs = append(docs, *d)
	}
	return docs, gone, nil
}

func metaValues(typ string, raw []byte) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	switch x := v.(type) {
	case bool:
		if x {
			return []string{"true"}
		}
		return []string{"false"}
	case string:
		if x != "" {
			return []string{x}
		}
	case float64:
		return []string{strings.TrimSuffix(strings.TrimRight(jsonNum(x), "0"), ".")}
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	_ = typ
	return nil
}

func jsonNum(f float64) string {
	b, _ := json.Marshal(f)
	s := string(b)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// ---------- content (collections, pages, articles) ----------

type contentDoc struct {
	ID      string `json:"id"`
	StoreID string `json:"store_id"`
	Kind    string `json:"kind"` // collection | page | article
	RefID   string `json:"ref_id"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	T       string `json:"t"`
	Body    string `json:"body"`
	KW      string `json:"kw"`
	RV      int64  `json:"rv"`
}

// buildContent returns the document for a published collection, page or
// article (nil: not public, remove it).
func (ix *Indexer) buildContent(ctx context.Context, tx db.TenantTx, kind string, id uuid.UUID, syn *synonyms, rv int64) (*contentDoc, error) {
	var title, url, body string
	var err error
	switch kind {
	case "collection":
		err = tx.QueryRow(ctx, `SELECT c.title, '/collections/' || c.handle, c.body_html FROM collections c WHERE c.id = $1
			AND (c.published_at IS NULL OR c.published_at <= now()) AND EXISTS (SELECT 1 FROM publications pub WHERE pub.store_id = c.store_id
			AND pub.resource_type = 'collection' AND pub.resource_id = c.id AND pub.channel = 'online_store')`, id).Scan(&title, &url, &body)
	case "page":
		err = tx.QueryRow(ctx, `SELECT title, '/pages/' || handle, body_html FROM pages WHERE id = $1 AND deleted_at IS NULL
			AND published_at IS NOT NULL AND published_at <= now()`, id).Scan(&title, &url, &body)
	case "article":
		err = tx.QueryRow(ctx, `SELECT a.title, '/blogs/' || b.handle || '/' || a.handle, a.summary_html || ' ' || a.body_html
			FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
			WHERE a.id = $1 AND a.published_at IS NOT NULL AND a.published_at <= now()`, id).Scan(&title, &url, &body)
	}
	if err == pgx.ErrNoRows { //nolint:errorlint // pgx returns it unwrapped
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := &contentDoc{ID: tx.StoreID().String() + "_" + kind + "_" + id.String(), StoreID: tx.StoreID().String(), Kind: kind, RefID: id.String(),
		Title: title, URL: url, T: Normalize(title), Body: truncate(Normalize(stripHTML(body)), 2000), RV: rv}
	if syn != nil {
		d.KW = syn.expand(d.T + " " + d.Body)
	}
	return d, nil
}

// ---------- orders & customers (admin) ----------

type orderDoc struct {
	ID          string   `json:"id"`
	StoreID     string   `json:"store_id"`
	OrderID     string   `json:"order_id"`
	Name        string   `json:"name"` // "#1001"
	Num         string   `json:"num"`  // "1001"
	Customer    string   `json:"customer"`
	Email       string   `json:"email"`
	Phone       string   `json:"phone"`
	Tracking    []string `json:"tracking"`
	SKU         []string `json:"sku"`
	LocationIDs []string `json:"location_ids"`
	Total       int64    `json:"total"`
	Currency    string   `json:"currency"`
	Financial   string   `json:"financial_status"`
	Fulfillment string   `json:"fulfillment_status"`
	CreatedAt   int64    `json:"created_at"`
	RV          int64    `json:"rv"`
}

func (ix *Indexer) buildOrder(ctx context.Context, tx db.TenantTx, id uuid.UUID, rv int64) (*orderDoc, error) {
	var d orderDoc
	var num int64
	var created time.Time
	var first, last string
	err := tx.QueryRow(ctx, `SELECT o.name, o.number, coalesce(o.email, ''), coalesce(o.phone, ''), o.total, o.currency,
		o.financial_status::text, o.fulfillment_status::text, o.created_at,
		coalesce(c.first_name, o.shipping_address->>'first_name', ''), coalesce(c.last_name, o.shipping_address->>'last_name', ''),
		coalesce((SELECT array_agg(DISTINCT f.tracking_number) FROM fulfillments f WHERE f.store_id = o.store_id AND f.order_id = o.id
		  AND coalesce(f.tracking_number, '') <> ''), '{}'),
		coalesce((SELECT array_agg(DISTINCT lower(ol.sku)) FROM order_lines ol WHERE ol.store_id = o.store_id AND ol.order_id = o.id
		  AND coalesce(ol.sku, '') <> ''), '{}'),
		coalesce((SELECT array_agg(DISTINCT ol.location_id::text) FROM order_lines ol WHERE ol.store_id = o.store_id AND ol.order_id = o.id
		  AND ol.location_id IS NOT NULL), '{}')
		FROM orders o LEFT JOIN customers c ON c.store_id = o.store_id AND c.id = o.customer_id WHERE o.id = $1`, id).
		Scan(&d.Name, &num, &d.Email, &d.Phone, &d.Total, &d.Currency, &d.Financial, &d.Fulfillment, &created, &first, &last,
			&d.Tracking, &d.SKU, &d.LocationIDs)
	if err == pgx.ErrNoRows { //nolint:errorlint // pgx returns it unwrapped
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.ID, d.StoreID, d.OrderID, d.RV = docID(tx.StoreID(), id), tx.StoreID().String(), id.String(), rv
	d.Num = strings.TrimPrefix(d.Name, "#")
	if d.Num == d.Name {
		d.Num = jsonNum(float64(num))
	}
	d.Customer = Normalize(strings.TrimSpace(first + " " + last))
	d.Email = strings.ToLower(d.Email)
	d.CreatedAt = created.Unix()
	return &d, nil
}

type customerDoc struct {
	ID         string `json:"id"`
	StoreID    string `json:"store_id"`
	CustomerID string `json:"customer_id"`
	Name       string `json:"name"`
	N          string `json:"n"`
	Email      string `json:"email"`
	Phone      string `json:"phone"`
	Orders     int    `json:"orders_count"`
	CreatedAt  int64  `json:"created_at"`
	RV         int64  `json:"rv"`
}

func (ix *Indexer) buildCustomer(ctx context.Context, tx db.TenantTx, id uuid.UUID, rv int64) (*customerDoc, error) {
	var d customerDoc
	var first, last string
	var created time.Time
	err := tx.QueryRow(ctx, `SELECT coalesce(first_name, ''), coalesce(last_name, ''), coalesce(email::text, ''), coalesce(phone, ''),
		orders_count, created_at FROM customers WHERE id = $1 AND deleted_at IS NULL AND erased_at IS NULL AND merged_into_id IS NULL`, id).
		Scan(&first, &last, &d.Email, &d.Phone, &d.Orders, &created)
	if err == pgx.ErrNoRows { //nolint:errorlint // pgx returns it unwrapped
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.ID, d.StoreID, d.CustomerID, d.RV = docID(tx.StoreID(), id), tx.StoreID().String(), id.String(), rv
	d.Name = strings.TrimSpace(first + " " + last)
	d.N, d.CreatedAt = Normalize(d.Name), created.Unix()
	return &d, nil
}

package catalog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// ProductFilter is the products index query (specs 08 §8). All fields are
// optional and combined with AND.
type ProductFilter struct {
	Status       []string
	Vendor       string
	ProductType  string
	Tag          string
	CollectionID *uuid.UUID
	Query        string // title or SKU
	UpdatedMin   *time.Time
	IDs          []uuid.UUID
	Sort         string // -updated_at (default), updated_at, -created_at, created_at, title, -title
	Limit        int
	After        string
}

type ProductSummary struct {
	ID            uuid.UUID `json:"id"`
	Title         string    `json:"title"`
	Handle        string    `json:"handle"`
	Status        string    `json:"status"`
	Vendor        string    `json:"vendor"`
	ProductType   string    `json:"product_type"`
	Published     bool      `json:"published"`
	Tags          []string  `json:"tags"`
	Image         string    `json:"image,omitempty"`
	ImageAlt      string    `json:"image_alt,omitempty"`
	VariantsCount int       `json:"variants_count"`
	// Inventory column: "12 in stock for 3 variants" counts tracked variants
	// only; TrackedVariants == 0 renders "Inventory not tracked".
	TrackedVariants int          `json:"tracked_variants"`
	TotalInventory  int64        `json:"total_inventory"`
	Category        *CategoryRef `json:"category"`
	PriceMin        string       `json:"price_min"`
	PriceMax        string       `json:"price_max"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

type CategoryRef struct {
	ID    string            `json:"id"`
	Name  string            `json:"name"`  // English
	Names map[string]string `json:"names"` // translations, by language
}

const totalInventoryExpr = `(SELECT coalesce(sum(il.available), 0) FROM variants v
		JOIN inventory_items ii ON ii.store_id = v.store_id AND ii.variant_id = v.id AND ii.tracked
		JOIN inventory_levels il ON il.store_id = ii.store_id AND il.inventory_item_id = ii.id
		WHERE v.store_id = p.store_id AND v.product_id = p.id)`

// Sooquna's product index sorts: title, created, updated, inventory,
// product type, vendor.
var sorts = map[string]struct {
	col  string
	desc bool
}{
	"-updated_at": {"p.updated_at", true}, "updated_at": {"p.updated_at", false},
	"-created_at": {"p.created_at", true}, "created_at": {"p.created_at", false},
	"title": {"lower(p.title)", false}, "-title": {"lower(p.title)", true},
	"inventory": {totalInventoryExpr, false}, "-inventory": {totalInventoryExpr, true},
	"product_type": {"lower(p.product_type)", false}, "-product_type": {"lower(p.product_type)", true},
	"vendor": {"lower(p.vendor)", false}, "-vendor": {"lower(p.vendor)", true},
}

type cursor struct {
	K  string    `json:"k"`
	ID uuid.UUID `json:"i"`
}

func (s *Service) ListProducts(ctx context.Context, f ProductFilter) ([]ProductSummary, PageInfo, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, PageInfo{}, err
	}
	if f.Sort == "" {
		f.Sort = "-updated_at"
	}
	srt, ok := sorts[f.Sort]
	if !ok {
		return nil, PageInfo{}, errs.Invalid("invalid_sort", "Unknown sort.")
	}
	limit := clampLimit(f.Limit)
	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	where := []string{"p.deleted_at IS NULL"}
	if len(f.Status) > 0 {
		for _, st := range f.Status {
			if _, ok := map[string]bool{"active": true, "draft": true, "archived": true, "unlisted": true}[st]; !ok {
				return nil, PageInfo{}, errs.Invalid("invalid_status", "Unknown status: "+st)
			}
		}
		where = append(where, "p.status::text = ANY("+arg(f.Status)+"::text[])")
	}
	if f.Vendor != "" {
		where = append(where, "p.vendor = "+arg(f.Vendor))
	}
	if f.ProductType != "" {
		where = append(where, "p.product_type = "+arg(f.ProductType))
	}
	if f.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id AND lower(t.tag) = lower("+arg(f.Tag)+"))")
	}
	if f.CollectionID != nil {
		where = append(where, "EXISTS (SELECT 1 FROM collection_products cp WHERE cp.store_id = p.store_id AND cp.product_id = p.id AND cp.collection_id = "+arg(*f.CollectionID)+")")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + escapeLike(strings.ToLower(q)) + "%"
		ph := arg(like)
		where = append(where, "(lower(p.title) LIKE "+ph+" OR EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND (lower(v.sku) LIKE "+ph+" OR v.barcode = "+arg(q)+")))")
	}
	if f.UpdatedMin != nil {
		where = append(where, "p.updated_at >= "+arg(*f.UpdatedMin))
	}
	if len(f.IDs) > 0 {
		where = append(where, "p.id = ANY("+arg(f.IDs)+"::uuid[])")
	}
	cmp, dir := "<", "DESC"
	if !srt.desc {
		cmp, dir = ">", "ASC"
	}
	if f.After != "" {
		raw, err := base64.RawURLEncoding.DecodeString(f.After)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return nil, PageInfo{}, errBadCursor
		}
		var key any = c.K
		if srt.col == totalInventoryExpr {
			n, err := strconv.ParseInt(c.K, 10, 64)
			if err != nil {
				return nil, PageInfo{}, errBadCursor
			}
			key = n
		} else if strings.HasSuffix(srt.col, "_at") {
			t, err := time.Parse(time.RFC3339Nano, c.K)
			if err != nil {
				return nil, PageInfo{}, errBadCursor
			}
			key = t
		}
		where = append(where, fmt.Sprintf("(%s, p.id) %s (%s, %s)", srt.col, cmp, arg(key), arg(c.ID)))
	}
	sql := fmt.Sprintf(`SELECT p.id, p.title, p.handle, p.status, p.vendor, p.product_type, p.published_at, p.created_at, p.updated_at,
		%s AS sort_key,
		(SELECT count(*) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id),
		(SELECT coalesce(min(v.price), 0) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id),
		(SELECT coalesce(max(v.price), 0) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id),
		(SELECT count(*) FROM variants v JOIN inventory_items ii ON ii.store_id = v.store_id AND ii.variant_id = v.id AND ii.tracked
			WHERE v.store_id = p.store_id AND v.product_id = p.id),
		%s, p.category_id, tc.name_en, tc.names
		FROM products p LEFT JOIN taxonomy_categories tc ON tc.id = p.category_id
		WHERE %s ORDER BY %s %s, p.id %s LIMIT %d`,
		sortKeyExpr(srt.col), totalInventoryExpr, strings.Join(where, " AND "), srt.col, dir, dir, limit+1)

	var out []ProductSummary
	var info PageInfo
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		currency := current(ctx).Currency
		var keys []string
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProductSummary, error) {
			var p ProductSummary
			var published *time.Time
			var key string
			var minP, maxP int64
			var catID, catEn *string
			var catNames []byte
			err := r.Scan(&p.ID, &p.Title, &p.Handle, &p.Status, &p.Vendor, &p.ProductType, &published, &p.CreatedAt, &p.UpdatedAt,
				&key, &p.VariantsCount, &minP, &maxP, &p.TrackedVariants, &p.TotalInventory, &catID, &catEn, &catNames)
			if catID != nil && catEn != nil {
				p.Category = &CategoryRef{ID: *catID, Name: *catEn, Names: map[string]string{}}
				_ = json.Unmarshal(catNames, &p.Category.Names)
			}
			p.Published, p.PriceMin, p.PriceMax = published != nil, formatPrice(minP, currency), formatPrice(maxP, currency)
			keys = append(keys, key)
			return p, err
		})
		if err != nil {
			return err
		}
		if len(out) > limit {
			out, info.HasNextPage = out[:limit], true
			raw, _ := json.Marshal(cursor{K: keys[limit-1], ID: out[limit-1].ID})
			info.EndCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return s.decorate(ctx, tx, q, out)
	})
	if out == nil {
		out = []ProductSummary{}
	}
	return out, info, err
}

// sortKeyExpr renders the sort column as text for the cursor.
func sortKeyExpr(col string) string {
	if col == totalInventoryExpr {
		return col + "::text"
	}
	if strings.HasSuffix(col, "_at") {
		return "to_char(" + col + " AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
	}
	return col
}

// decorate adds tags and the first image.
func (s *Service) decorate(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, list []ProductSummary) error {
	if len(list) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(list))
	idx := map[uuid.UUID]int{}
	for i, p := range list {
		ids[i], idx[p.ID] = p.ID, i
		list[i].Tags = []string{}
	}
	tags, err := q.TagsOfProducts(ctx, ids)
	if err != nil {
		return err
	}
	for _, t := range tags {
		list[idx[t.ProductID]].Tags = append(list[idx[t.ProductID]].Tags, t.Tag)
	}
	first, err := q.FirstMediaOfProducts(ctx, ids)
	if err != nil {
		return err
	}
	var assetIDs []uuid.UUID
	for _, m := range first {
		if m.AssetID != nil {
			assetIDs = append(assetIDs, *m.AssetID)
		}
	}
	assets, err := s.media.Views(ctx, tx, assetIDs)
	if err != nil {
		return err
	}
	for _, m := range first {
		if m.AssetID == nil {
			continue
		}
		if a, ok := assets[*m.AssetID]; ok {
			list[idx[m.ProductID]].Image, list[idx[m.ProductID]].ImageAlt = preview(a), m.Alt
		}
	}
	return nil
}

// Facets for the index filters.
type Facets struct {
	Vendors []string   `json:"vendors"`
	Types   []string   `json:"product_types"`
	Tags    []TagCount `json:"tags"`
}

type TagCount struct {
	Tag      string `json:"tag"`
	Products int64  `json:"products"`
}

func (s *Service) ProductFacets(ctx context.Context) (Facets, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return Facets{}, err
	}
	out := Facets{Vendors: []string{}, Types: []string{}, Tags: []TagCount{}}
	err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
		var err error
		if out.Vendors, err = q.ProductVendors(ctx); err != nil {
			return err
		}
		if out.Types, err = q.ProductTypes(ctx); err != nil {
			return err
		}
		tags, err := q.StoreTags(ctx)
		for _, t := range tags {
			out.Tags = append(out.Tags, TagCount{Tag: t.Tag, Products: t.Products})
		}
		return err
	})
	return out, err
}

// HasProducts is the setup guide's "add your first product" check (06).
// HasProducts: the setup guide's "Add your first product" (sample products
// don't count, specs 32).
func (s *Service) HasProducts(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var has bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE deleted_at IS NULL AND NOT is_sample)`).Scan(&has)
	})
	return has, err
}

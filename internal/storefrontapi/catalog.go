package storefrontapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/search"
)

const published = `p.deleted_at IS NULL AND p.status = 'active' AND EXISTS (SELECT 1 FROM publications pub
	WHERE pub.store_id = p.store_id AND pub.resource_type = 'product' AND pub.resource_id = p.id AND pub.channel = 'online_store')`

const publishedCollection = `(c.published_at IS NULL OR c.published_at <= now()) AND EXISTS (SELECT 1 FROM publications pub
	WHERE pub.store_id = c.store_id AND pub.resource_type = 'collection' AND pub.resource_id = c.id AND pub.channel = 'online_store')`

type Money struct {
	Amount   int64  `json:"amount"` // minor units
	Currency string `json:"currency"`
}

type Image struct {
	URL      string         `json:"url"`
	Alt      string         `json:"alt"`
	Width    *int32         `json:"width"`
	Height   *int32         `json:"height"`
	Variants []ImageVariant `json:"variants"`
}

type ImageVariant struct {
	Width int    `json:"width"`
	URL   string `json:"url"`
}

type Variant struct {
	ID             uuid.UUID `json:"id"`
	Title          string    `json:"title"`
	SKU            string    `json:"sku"`
	Barcode        string    `json:"barcode"`
	Options        []string  `json:"options"`
	Price          Money     `json:"price"`
	CompareAtPrice *Money    `json:"compare_at_price"`
	Available      bool      `json:"available"`
	Quantity       *int64    `json:"quantity_available"` // tracked stock only
	RequiresShip   bool      `json:"requires_shipping"`
	Image          *Image    `json:"image"`
}

type Option struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

type Product struct {
	ID              uuid.UUID `json:"id"`
	Handle          string    `json:"handle"`
	Title           string    `json:"title"`
	DescriptionHTML string    `json:"description_html"`
	Vendor          string    `json:"vendor"`
	ProductType     string    `json:"product_type"`
	Tags            []string  `json:"tags"`
	Available       bool      `json:"available"`
	GiftCard        bool      `json:"gift_card"`
	PriceMin        Money     `json:"price_min"`
	PriceMax        Money     `json:"price_max"`
	Options         []Option  `json:"options"`
	Variants        []Variant `json:"variants"`
	Images          []Image   `json:"images"`
	Rating          *float64  `json:"rating"`
	RatingCount     int       `json:"rating_count"`
	SEO             SEO       `json:"seo"`
	URL             string    `json:"url"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type SEO struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

// products loads published products by id, in order, in the language.
func (s *Service) products(ctx context.Context, tx db.TenantTx, idList []uuid.UUID, locale string) ([]Product, error) {
	out := []Product{}
	if len(idList) == 0 {
		return out, nil
	}
	sc := current(ctx)
	rows, err := tx.Query(ctx, `SELECT p.id, p.handle, coalesce(tt.value, p.title), coalesce(tb.value, p.body_html), p.vendor, p.product_type, p.gift_card,
		coalesce((SELECT array_agg(t.tag ORDER BY t.tag) FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id), '{}'),
		p.rating::float8, p.rating_count, p.seo_title, p.seo_description, p.updated_at
		FROM products p
		LEFT JOIN translations tt ON $2 <> '' AND tt.store_id = p.store_id AND tt.resource_type = 'product' AND tt.resource_id = p.id::text AND tt.locale = $2 AND tt.key = 'title'
		LEFT JOIN translations tb ON $2 <> '' AND tb.store_id = p.store_id AND tb.resource_type = 'product' AND tb.resource_id = p.id::text AND tb.locale = $2 AND tb.key = 'body_html'
		WHERE p.id = ANY($1) AND `+published, idList, locale)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]*Product{}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Product, error) {
		var p Product
		var rating *float64
		err := r.Scan(&p.ID, &p.Handle, &p.Title, &p.DescriptionHTML, &p.Vendor, &p.ProductType, &p.GiftCard, &p.Tags, &rating, &p.RatingCount,
			&p.SEO.Title, &p.SEO.Description, &p.UpdatedAt)
		if p.RatingCount > 0 {
			p.Rating = rating
		}
		return p, err
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Options, list[i].Variants, list[i].Images = []Option{}, []Variant{}, []Image{}
		list[i].URL = s.links(ctx).Product(list[i].Handle)
		byID[list[i].ID] = &list[i]
	}
	// options
	rows, err = tx.Query(ctx, `SELECT o.product_id, o.name, array_agg(ov.value ORDER BY ov.position) FROM product_options o
		JOIN product_option_values ov ON ov.store_id = o.store_id AND ov.option_id = o.id
		WHERE o.product_id = ANY($1) GROUP BY o.product_id, o.name, o.position ORDER BY o.position`, idList)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var pid uuid.UUID
		var o Option
		if err := rows.Scan(&pid, &o.Name, &o.Values); err != nil {
			rows.Close()
			return nil, err
		}
		if p := byID[pid]; p != nil {
			p.Options = append(p.Options, o)
		}
	}
	rows.Close()
	// media
	type media struct {
		pid, id uuid.UUID
		asset   *uuid.UUID
		alt     string
	}
	rows, err = tx.Query(ctx, `SELECT product_id, id, asset_id, alt FROM product_media WHERE product_id = ANY($1) AND kind = 'image' ORDER BY position`, idList)
	if err != nil {
		return nil, err
	}
	medias, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (media, error) {
		var m media
		return m, r.Scan(&m.pid, &m.id, &m.asset, &m.alt)
	})
	if err != nil {
		return nil, err
	}
	var assetIDs []uuid.UUID
	for _, m := range medias {
		if m.asset != nil {
			assetIDs = append(assetIDs, *m.asset)
		}
	}
	images := map[uuid.UUID]Image{}
	if len(assetIDs) > 0 && s.media != nil {
		got, err := s.media.Views(ctx, tx, assetIDs)
		if err != nil {
			return nil, err
		}
		for id, a := range got {
			img := Image{URL: a.URL, Alt: a.Alt, Width: a.Width, Height: a.Height, Variants: []ImageVariant{}}
			for _, v := range a.Variants {
				img.Variants = append(img.Variants, ImageVariant{Width: v.Width, URL: v.URL})
			}
			images[id] = img
		}
	}
	mediaImage := map[uuid.UUID]Image{}
	for _, m := range medias {
		if m.asset == nil {
			continue
		}
		img, ok := images[*m.asset]
		if !ok || img.URL == "" {
			continue
		}
		if m.alt != "" {
			img.Alt = m.alt
		}
		mediaImage[m.id] = img
		if p := byID[m.pid]; p != nil {
			p.Images = append(p.Images, img)
		}
	}
	// variants with stock
	rows, err = tx.Query(ctx, `SELECT v.product_id, v.id, v.title, coalesce(v.option1, ''), coalesce(v.option2, ''), coalesce(v.option3, ''), v.sku, v.barcode,
		v.price, v.compare_at_price, v.requires_shipping, v.image_media_id, v.inventory_policy::text, coalesce(i.tracked, false),
		coalesce((SELECT sum(l.available) FROM inventory_levels l WHERE l.store_id = v.store_id AND l.inventory_item_id = v.inventory_item_id), 0)
		FROM variants v LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id
		WHERE v.product_id = ANY($1) ORDER BY v.position`, idList)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var pid uuid.UUID
		var v Variant
		var o1, o2, o3, policy string
		var compare *int64
		var imageMedia *uuid.UUID
		var tracked bool
		var available int64
		if err := rows.Scan(&pid, &v.ID, &v.Title, &o1, &o2, &o3, &v.SKU, &v.Barcode, &v.Price.Amount, &compare, &v.RequiresShip, &imageMedia, &policy,
			&tracked, &available); err != nil {
			rows.Close()
			return nil, err
		}
		v.Price.Currency = sc.Currency
		if compare != nil && *compare > v.Price.Amount {
			v.CompareAtPrice = &Money{Amount: *compare, Currency: sc.Currency}
		}
		v.Options = slices.DeleteFunc([]string{o1, o2, o3}, func(x string) bool { return x == "" })
		v.Available = !tracked || available > 0 || policy == "continue"
		if tracked {
			q := max(available, 0)
			v.Quantity = &q
		}
		if imageMedia != nil {
			if img, ok := mediaImage[*imageMedia]; ok {
				v.Image = &img
			}
		}
		if p := byID[pid]; p != nil {
			p.Variants = append(p.Variants, v)
		}
	}
	rows.Close()
	if locale != "" {
		if err := translateOptions(ctx, tx, byID, idList, locale); err != nil {
			return nil, err
		}
	}
	for _, id := range idList {
		p := byID[id]
		if p == nil {
			continue
		}
		for i, v := range p.Variants {
			if i == 0 || v.Price.Amount < p.PriceMin.Amount {
				p.PriceMin = v.Price
			}
			if i == 0 || v.Price.Amount > p.PriceMax.Amount {
				p.PriceMax = v.Price
			}
			p.Available = p.Available || v.Available
		}
		out = append(out, *p)
	}
	return out, nil
}

// translateOptions applies option name and value translations
// ("option1.name", "option1.value:S") to options and variants.
func translateOptions(ctx context.Context, tx db.TenantTx, byID map[uuid.UUID]*Product, idList []uuid.UUID, locale string) error {
	strs := make([]string, len(idList))
	for i, id := range idList {
		strs[i] = id.String()
	}
	rows, err := tx.Query(ctx, `SELECT resource_id, key, value FROM translations WHERE resource_type = 'product' AND resource_id = ANY($1)
		AND locale = $2 AND key LIKE 'option_.%' AND value <> ''`, strs, locale)
	if err != nil {
		return err
	}
	tr := map[string]map[string]string{}
	for rows.Next() {
		var id, key, value string
		if err := rows.Scan(&id, &key, &value); err != nil {
			rows.Close()
			return err
		}
		if tr[id] == nil {
			tr[id] = map[string]string{}
		}
		tr[id][key] = value
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range byID {
		t := tr[p.ID.String()]
		if t == nil {
			continue
		}
		value := func(i int, v string) string {
			if x := t["option"+itoa(i+1)+".value:"+v]; x != "" {
				return x
			}
			return v
		}
		for i := range p.Options {
			if x := t["option"+itoa(i+1)+".name"]; x != "" {
				p.Options[i].Name = x
			}
			for j, v := range p.Options[i].Values {
				p.Options[i].Values[j] = value(i, v)
			}
		}
		for k := range p.Variants {
			v := &p.Variants[k]
			for i, o := range v.Options {
				v.Options[i] = value(i, o)
			}
			if len(v.Options) > 0 && v.Title != "Default Title" {
				v.Title = strings.Join(v.Options, " / ")
			}
		}
	}
	return nil
}

// productIDs runs a published product query with paging.
func (s *Service) productIDs(ctx context.Context, tx db.TenantTx, where, order string, args []any, limit, offset int) ([]uuid.UUID, bool, error) {
	args = append(args, limit+1, offset)
	rows, err := tx.Query(ctx, `SELECT p.id FROM products p WHERE `+published+where+` ORDER BY `+order+` LIMIT $`+itoa(len(args)-1)+` OFFSET $`+itoa(len(args)), args...)
	if err != nil {
		return nil, false, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, false, err
	}
	more := len(list) > limit
	if more {
		list = list[:limit]
	}
	return list, more, nil
}

var sorts = map[string]string{
	"":               "p.created_at DESC, p.id",
	"created-desc":   "p.created_at DESC, p.id",
	"created-asc":    "p.created_at, p.id",
	"title-asc":      "lower(p.title), p.id",
	"title-desc":     "lower(p.title) DESC, p.id",
	"price-asc":      "(SELECT min(v.price) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id), p.id",
	"price-desc":     "(SELECT min(v.price) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id) DESC, p.id",
	"best-selling":   "(SELECT r.rank FROM product_sales_ranks r WHERE r.store_id = p.store_id AND r.product_id = p.id) NULLS LAST, p.created_at DESC, p.id",
	"collection-pos": "cp.position, p.id",
}

type productList struct {
	Data     []Product `json:"data"`
	PageInfo PageInfo  `json:"page_info"`
}

func (s *Service) httpProducts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit, offset := page(r)
	q := r.URL.Query()
	order, ok := sorts[q.Get("sort")]
	if !ok || q.Get("sort") == "collection-pos" {
		order = sorts[""]
	}
	var out productList
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var where string
		var args []any
		if v := strings.TrimSpace(q.Get("vendor")); v != "" {
			args = append(args, v)
			where += " AND p.vendor = $" + itoa(len(args))
		}
		if v := strings.TrimSpace(q.Get("product_type")); v != "" {
			args = append(args, v)
			where += " AND p.product_type = $" + itoa(len(args))
		}
		if v := strings.TrimSpace(q.Get("tag")); v != "" {
			args = append(args, v)
			where += " AND EXISTS (SELECT 1 FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id AND lower(t.tag) = lower($" + itoa(len(args)) + "))"
		}
		idList, more, err := s.productIDs(ctx, tx, where, order, args, limit, offset)
		if err != nil {
			return err
		}
		out.Data, err = s.products(ctx, tx, idList, s.locale(ctx, r))
		out.PageInfo = pageInfo(offset, len(out.Data), limit, more)
		return err
	})
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpProduct(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var out Product
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT p.id FROM products p WHERE (p.handle = $1 OR p.id::text = $1) AND `+published, chi.URLParam(r, "handle")).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		list, err := s.products(ctx, tx, []uuid.UUID{id}, s.locale(ctx, r))
		if err != nil || len(list) == 0 {
			return errors.Join(err, errNotFound)
		}
		out = list[0]
		return nil
	})
	reply(w, r, http.StatusOK, out, err)
}

type Collection struct {
	ID              uuid.UUID `json:"id"`
	Handle          string    `json:"handle"`
	Title           string    `json:"title"`
	DescriptionHTML string    `json:"description_html"`
	Image           *Image    `json:"image"`
	ProductsCount   int       `json:"products_count"`
	SEO             SEO       `json:"seo"`
	URL             string    `json:"url"`
}

func (s *Service) collections(ctx context.Context, tx db.TenantTx, where string, args []any, locale string, limit, offset int) ([]Collection, bool, error) {
	args = append(args, locale, limit+1, offset)
	n := len(args)
	rows, err := tx.Query(ctx, `SELECT c.id, c.handle, coalesce(tt.value, c.title), coalesce(tb.value, c.body_html), c.image_asset_id, c.products_count,
		c.seo_title, c.seo_description
		FROM collections c
		LEFT JOIN translations tt ON $`+itoa(n-2)+` <> '' AND tt.store_id = c.store_id AND tt.resource_type = 'collection' AND tt.resource_id = c.id::text
		  AND tt.locale = $`+itoa(n-2)+` AND tt.key = 'title'
		LEFT JOIN translations tb ON $`+itoa(n-2)+` <> '' AND tb.store_id = c.store_id AND tb.resource_type = 'collection' AND tb.resource_id = c.id::text
		  AND tb.locale = $`+itoa(n-2)+` AND tb.key = 'body_html'
		WHERE `+publishedCollection+where+` ORDER BY lower(c.title), c.id LIMIT $`+itoa(n-1)+` OFFSET $`+itoa(n), args...)
	if err != nil {
		return nil, false, err
	}
	var assets []uuid.UUID
	type row struct {
		c     Collection
		asset *uuid.UUID
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.c.ID, &x.c.Handle, &x.c.Title, &x.c.DescriptionHTML, &x.asset, &x.c.ProductsCount, &x.c.SEO.Title, &x.c.SEO.Description)
		if x.asset != nil {
			assets = append(assets, *x.asset)
		}
		return x, err
	})
	if err != nil {
		return nil, false, err
	}
	more := len(list) > limit
	if more {
		list = list[:limit]
	}
	views := map[uuid.UUID]Image{}
	if len(assets) > 0 && s.media != nil {
		got, err := s.media.Views(ctx, tx, assets)
		if err != nil {
			return nil, false, err
		}
		for id, a := range got {
			views[id] = Image{URL: a.URL, Alt: a.Alt, Width: a.Width, Height: a.Height, Variants: []ImageVariant{}}
		}
	}
	out := make([]Collection, 0, len(list))
	for _, x := range list {
		x.c.URL = s.links(ctx).Collection(x.c.Handle)
		if x.asset != nil {
			if img, ok := views[*x.asset]; ok && img.URL != "" {
				x.c.Image = &img
			}
		}
		out = append(out, x.c)
	}
	return out, more, nil
}

func (s *Service) httpCollections(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit, offset := page(r)
	var out struct {
		Data     []Collection `json:"data"`
		PageInfo PageInfo     `json:"page_info"`
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		list, more, err := s.collections(ctx, tx, "", nil, s.locale(ctx, r), limit, offset)
		out.Data, out.PageInfo = list, pageInfo(offset, len(list), limit, more)
		return err
	})
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) collectionByHandle(ctx context.Context, tx db.TenantTx, r *http.Request) (Collection, error) {
	list, _, err := s.collections(ctx, tx, " AND (c.handle = $1 OR c.id::text = $1)", []any{chi.URLParam(r, "handle")}, s.locale(ctx, r), 1, 0)
	if err != nil {
		return Collection{}, err
	}
	if len(list) == 0 {
		return Collection{}, errNotFound
	}
	return list[0], nil
}

func (s *Service) httpCollection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var out Collection
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.collectionByHandle(ctx, tx, r)
		return err
	})
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCollectionProducts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit, offset := page(r)
	order, ok := sorts[r.URL.Query().Get("sort")]
	if !ok || r.URL.Query().Get("sort") == "" {
		order = sorts["collection-pos"]
	}
	var out productList
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := s.collectionByHandle(ctx, tx, r)
		if err != nil {
			return err
		}
		args := []any{c.ID, limit + 1, offset}
		rows, err := tx.Query(ctx, `SELECT p.id FROM collection_products cp JOIN products p ON p.store_id = cp.store_id AND p.id = cp.product_id
			WHERE cp.collection_id = $1 AND `+published+` ORDER BY `+order+` LIMIT $2 OFFSET $3`, args...)
		if err != nil {
			return err
		}
		idList, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		more := len(idList) > limit
		if more {
			idList = idList[:limit]
		}
		out.Data, err = s.products(ctx, tx, idList, s.locale(ctx, r))
		out.PageInfo = pageInfo(offset, len(out.Data), limit, more)
		return err
	})
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit, offset := page(r)
	text := strings.TrimSpace(r.URL.Query().Get("q"))
	var out struct {
		productList
		Total int `json:"total"`
	}
	out.Data = []Product{}
	if text == "" || len(text) > 200 {
		reply(w, r, http.StatusOK, out, nil)
		return
	}
	var idList []uuid.UUID
	if s.search != nil && s.search.Enabled() {
		res, err := s.search.Products(ctx, current(ctx).ID, search.Query{Text: text, Limit: limit, Offset: offset})
		if err == nil {
			idList, out.Total = res.ProductIDs, res.Total
		}
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if idList == nil {
			pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(text)) + "%"
			var more bool
			var err error
			idList, more, err = s.productIDs(ctx, tx, ` AND (lower(p.title) LIKE $1 OR lower(p.vendor) LIKE $1 OR lower(p.product_type) LIKE $1
				OR EXISTS (SELECT 1 FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id AND lower(t.tag) LIKE $1)
				OR EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND lower(v.sku) LIKE $1))`,
				"lower(p.title), p.id", []any{pattern}, limit, offset)
			if err != nil {
				return err
			}
			out.Total = offset + len(idList)
			if more {
				out.Total++
			}
		}
		var err error
		out.Data, err = s.products(ctx, tx, idList, s.locale(ctx, r))
		out.PageInfo = pageInfo(offset, len(out.Data), limit, offset+len(idList) < out.Total)
		return err
	})
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpMenu(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var out content.Menu
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		menus, err := content.StorefrontMenus(ctx, tx)
		if err != nil {
			return err
		}
		for _, m := range menus {
			if m.Handle == chi.URLParam(r, "handle") {
				out = m
				return nil
			}
		}
		return errNotFound
	})
	reply(w, r, http.StatusOK, out, err)
}

type Page struct {
	ID       uuid.UUID `json:"id"`
	Handle   string    `json:"handle"`
	Title    string    `json:"title"`
	BodyHTML string    `json:"body_html"`
	SEO      SEO       `json:"seo"`
	URL      string    `json:"url"`
	Updated  time.Time `json:"updated_at"`
}

func (s *Service) pages(ctx context.Context, tx db.TenantTx, where string, args []any, locale string, limit, offset int) ([]Page, bool, error) {
	args = append(args, locale, limit+1, offset)
	n := len(args)
	rows, err := tx.Query(ctx, `SELECT g.id, g.handle, coalesce(tt.value, g.title), coalesce(tb.value, g.body_html), g.seo_title, g.seo_description, g.updated_at
		FROM pages g
		LEFT JOIN translations tt ON $`+itoa(n-2)+` <> '' AND tt.store_id = g.store_id AND tt.resource_type = 'page' AND tt.resource_id = g.id::text
		  AND tt.locale = $`+itoa(n-2)+` AND tt.key = 'title'
		LEFT JOIN translations tb ON $`+itoa(n-2)+` <> '' AND tb.store_id = g.store_id AND tb.resource_type = 'page' AND tb.resource_id = g.id::text
		  AND tb.locale = $`+itoa(n-2)+` AND tb.key = 'body_html'
		WHERE g.deleted_at IS NULL AND g.published_at IS NOT NULL AND g.published_at <= now()`+where+`
		ORDER BY lower(g.title), g.id LIMIT $`+itoa(n-1)+` OFFSET $`+itoa(n), args...)
	if err != nil {
		return nil, false, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Page, error) {
		var p Page
		err := r.Scan(&p.ID, &p.Handle, &p.Title, &p.BodyHTML, &p.SEO.Title, &p.SEO.Description, &p.Updated)
		p.URL = s.links(ctx).Page(p.Handle)
		return p, err
	})
	if err != nil {
		return nil, false, err
	}
	more := len(list) > limit
	if more {
		list = list[:limit]
	}
	if list == nil {
		list = []Page{}
	}
	return list, more, nil
}

func (s *Service) httpPages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit, offset := page(r)
	var out struct {
		Data     []Page   `json:"data"`
		PageInfo PageInfo `json:"page_info"`
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		list, more, err := s.pages(ctx, tx, "", nil, s.locale(ctx, r), limit, offset)
		out.Data, out.PageInfo = list, pageInfo(offset, len(list), limit, more)
		return err
	})
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var out Page
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		list, _, err := s.pages(ctx, tx, " AND (g.handle = $1 OR g.id::text = $1)", []any{chi.URLParam(r, "handle")}, s.locale(ctx, r), 1, 0)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return errNotFound
		}
		out = list[0]
		return nil
	})
	reply(w, r, http.StatusOK, out, err)
}

// ---------- shop ----------

type Shop struct {
	Name           string   `json:"name"`
	Domain         string   `json:"domain"`
	URL            string   `json:"url"`
	Currency       string   `json:"currency"`
	Country        string   `json:"country"`
	PrimaryLocale  string   `json:"primary_locale"`
	Locales        []string `json:"locales"`
	ContactEmail   string   `json:"contact_email"`
	Phone          string   `json:"phone"`
	Policies       []Policy `json:"policies"`
	CheckoutURLFmt string   `json:"checkout_url_format"`
}

type Policy struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

func (s *Service) publishedLocales(ctx context.Context, tx db.TenantTx) []string {
	sc := current(ctx)
	out := []string{strings.ToLower(sc.PrimaryLocale)}
	rows, err := tx.Query(ctx, `SELECT locale FROM store_locales WHERE published ORDER BY locale`)
	if err != nil {
		return out
	}
	list, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, l := range list {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func (s *Service) httpShop(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := current(ctx)
	links := s.links(ctx)
	shop := links.Shop()
	out := Shop{Name: sc.Name, URL: shop, Domain: strings.TrimPrefix(strings.TrimPrefix(shop, "https://"), "http://"), Currency: sc.Currency,
		Country: sc.Country, PrimaryLocale: sc.PrimaryLocale, Policies: []Policy{}, CheckoutURLFmt: links.CartCheckout("{cart_token}")}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		_ = tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, ''), coalesce(support_phone, '') FROM store_settings`).Scan(&out.ContactEmail, &out.Phone)
		out.Locales = s.publishedLocales(ctx, tx)
		rows, err := tx.Query(ctx, `SELECT kind, title FROM policies WHERE body_html <> '' ORDER BY kind`)
		if err != nil {
			return err
		}
		out.Policies, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Policy, error) {
			var p Policy
			err := r.Scan(&p.Kind, &p.Title)
			p.URL = shop + "/policies/" + content.PolicyHandle(p.Kind)
			return p, err
		})
		return err
	})
	if out.Policies == nil {
		out.Policies = []Policy{}
	}
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpLocalization(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := current(ctx)
	var out struct {
		Locale   string   `json:"locale"`
		Locales  []string `json:"locales"`
		Country  string   `json:"country"`
		Currency string   `json:"currency"`
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		out.Locales = s.publishedLocales(ctx, tx)
		return nil
	})
	out.Locale, out.Country, out.Currency = strings.ToLower(sc.PrimaryLocale), sc.Country, sc.Currency
	if l := s.locale(ctx, r); l != "" {
		out.Locale = l
	}
	reply(w, r, http.StatusOK, out, err)
}

func itoa(n int) string { return strconv.Itoa(n) }

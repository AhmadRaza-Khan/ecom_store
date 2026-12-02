package render

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// ---------- images ----------

func (l *loader) imageObj(id uuid.UUID, alt string, position int) *Obj {
	a, ok := l.asset(id)
	if !ok {
		return nil
	}
	return l.imageObjFrom(a, alt, position)
}

func (l *loader) imageObjFrom(a media.Asset, alt string, position int) *Obj {
	id := a.ID
	if alt == "" {
		alt = a.Alt
	}
	w, h := 0, 0
	if a.Width != nil {
		w = int(*a.Width)
	}
	if a.Height != nil {
		h = int(*a.Height)
	}
	ratio := 1.0
	if w > 0 && h > 0 {
		ratio = float64(w) / float64(h)
	}
	o := newObj("image", a.URL, map[string]any{"id": id.String(), "src": a.URL, "url": a.URL, "width": w, "height": h, "alt": alt,
		"aspect_ratio": ratio, "media_type": "image", "position": position})
	o.Set("preview_image", o)
	if a.FocalX != nil && a.FocalY != nil {
		o.Set("presentation", map[string]any{"focal_point": fmt.Sprintf("%.0f%% %.0f%%", *a.FocalX*100, *a.FocalY*100)})
	}
	o.fields["__asset"] = a
	return o
}

// ---------- products ----------

func (l *loader) productObj(p productRow, vs []variantRow, ms []mediaRow, options []productOption) *Obj {
	url := l.localURL(storelinks.ProductPath(p.Handle))
	o := newObj("product", p.Title, map[string]any{
		"id": p.ID.String(), "title": p.Title, "handle": p.Handle, "url": url, "description": html(p.Body), "content": html(p.Body),
		"vendor": p.Vendor, "type": p.Type, "tags": p.Tags, "template_suffix": p.Suffix, "gift_card?": p.GiftCard,
		"created_at": p.CreatedAt, "published_at": p.PublishedAt, "updated_at": p.UpdatedAt, "requires_selling_plan": false,
		"selling_plan_groups": []any{}, "seo_title": p.SEOTitle, "seo_description": p.SEODesc,
	})
	// media
	var images, medias []any
	byMedia := map[uuid.UUID]*Obj{}
	for _, m := range ms {
		switch {
		case m.Asset != nil && m.Kind == "image":
			img := l.imageObj(*m.Asset, m.Alt, m.Position)
			if img == nil {
				continue
			}
			img.Set("product_id", p.ID.String())
			images = append(images, img)
			medias = append(medias, img)
			byMedia[m.ID] = img
		case m.External != nil:
			medias = append(medias, newObj("external_video", *m.External, map[string]any{"id": m.ID.String(), "media_type": "external_video",
				"host": videoHost(*m.External), "external_id": externalVideoID(*m.External), "alt": m.Alt, "position": m.Position}))
		case m.Asset != nil && m.Kind == "model3d":
			if mo := l.modelObj(m, nil); mo != nil {
				medias = append(medias, mo)
			}
		case m.Asset != nil && m.Kind == "video":
			if vo := l.videoObj(m, nil); vo != nil {
				medias = append(medias, vo)
			}
		}
	}
	// Models and videos without a poster of their own show the product's
	// first photo until they load.
	if len(images) > 0 {
		for _, md := range medias {
			if mo, ok := md.(*Obj); ok && (mo.kind == "model" || mo.kind == "video") && mo.Get("preview_image") == nil {
				mo.Set("preview_image", images[0])
			}
		}
	}
	o.Set("images", nonNil(images))
	o.Set("media", nonNil(medias))
	if len(images) > 0 {
		o.Set("featured_image", images[0])
	}
	if len(medias) > 0 {
		o.Set("featured_media", medias[0])
	}
	// options
	names := make([]any, 0, len(options))
	for _, op := range options {
		names = append(names, op.Name)
	}
	o.Set("options", names)
	// variants
	variants := make([]any, 0, len(vs))
	var first, firstAvailable *Obj
	minP, maxP, minC, maxC := int64(-1), int64(0), int64(-1), int64(0)
	anyAvailable := false
	for _, v := range vs {
		vo := l.variantObj(o, v, options)
		if img, ok := byMedia[ptrOr(v.ImageMedia)]; ok {
			vo.Set("image", img)
			vo.Set("featured_image", img)
			vo.Set("featured_media", img)
		}
		variants = append(variants, vo)
		if first == nil {
			first = vo
		}
		avail, _ := vo.Get("available").(bool)
		if avail && firstAvailable == nil {
			firstAvailable = vo
		}
		anyAvailable = anyAvailable || avail
		if minP < 0 || v.Price < minP {
			minP = v.Price
		}
		maxP = max(maxP, v.Price)
		ca := int64(0)
		if v.CompareAt != nil && *v.CompareAt > v.Price {
			ca = *v.CompareAt
		}
		if minC < 0 || ca < minC {
			minC = ca
		}
		maxC = max(maxC, ca)
	}
	minP, minC = max(minP, 0), max(minC, 0)
	o.Set("variants", nonNil(variants))
	o.Set("has_only_default_variant", len(vs) == 1 && vs[0].Title == "Default Title")
	o.Set("available", anyAvailable)
	o.Set("price", minP)
	o.Set("price_min", minP)
	o.Set("price_max", maxP)
	o.Set("price_varies", minP != maxP)
	o.Set("compare_at_price", minC)
	o.Set("compare_at_price_min", minC)
	o.Set("compare_at_price_max", maxC)
	o.Set("compare_at_price_varies", minC != maxC)
	if firstAvailable == nil {
		firstAvailable = first
	}
	o.Set("first_available_variant", firstAvailable)
	selected := (*Obj)(nil)
	if l.st != nil && l.st.selectedVariant != "" {
		for _, v := range variants {
			if v.(*Obj).Str("id") == l.st.selectedVariant {
				selected = v.(*Obj)
			}
		}
	}
	o.Set("selected_variant", selected)
	if selected != nil {
		o.Set("selected_or_first_available_variant", selected)
	} else {
		o.Set("selected_or_first_available_variant", firstAvailable)
	}
	// options_with_values
	sel := o.Get("selected_or_first_available_variant")
	owv := make([]any, 0, len(options))
	byName := map[string]any{}
	for i, op := range options {
		selectedValue := ""
		if so, ok := sel.(*Obj); ok {
			selectedValue = so.Str("option" + strconv.Itoa(i+1))
		}
		vals := []any{}
		for j, val := range op.Values {
			vo := newObj("product_option_value", val, map[string]any{"name": val, "id": fmt.Sprintf("%s-%d-%d", p.ID, i, j),
				"selected": val == selectedValue, "available": optionAvailable(variants, i+1, val)})
			swatch := map[string]any{}
			if j < len(op.Swatches) && op.Swatches[j] != nil {
				swatch["color"] = *op.Swatches[j]
			}
			if j < len(op.SwatchImages) && op.SwatchImages[j] != nil {
				if img := l.imageObj(*op.SwatchImages[j], val, 0); img != nil {
					swatch["image"] = img
				}
			}
			if len(swatch) > 0 {
				vo.Set("swatch", swatch)
			}
			vals = append(vals, vo)
		}
		ov := newObj("product_option", op.Name, map[string]any{"name": op.Name, "position": i + 1, "values": vals, "selected_value": selectedValue})
		owv = append(owv, ov)
		byName[strings.ToLower(op.Name)] = ov
	}
	o.Set("options_with_values", nonNil(owv))
	o.Set("options_by_name", byName)
	o.lazy = func(k string) (any, bool) {
		switch k {
		case "collections":
			c, err := l.productCollections(p.ID)
			if err != nil {
				l.st.logErr("product.collections", err)
			}
			return nonNil(c), true
		case "metafields":
			mf := l.metafields("product", p.ID)
			// Built-in reviews answer as review apps do on Sooquna
			// (reviews.rating / reviews.rating_count), so themes work as is.
			if p.RatingCount > 0 && p.Rating != nil && l.st.featureOn(features.Reviews) {
				mf["reviews"] = map[string]any{
					"rating": newObj("metafield", fmt.Sprintf("%.1f", *p.Rating), map[string]any{"type": "rating", "key": "rating", "namespace": "reviews",
						"value": map[string]any{"rating": *p.Rating, "scale_min": 1, "scale_max": 5}}),
					"rating_count": newObj("metafield", strconv.Itoa(p.RatingCount), map[string]any{"type": "number_integer", "key": "rating_count",
						"namespace": "reviews", "value": p.RatingCount}),
				}
			}
			return mf, true
		case "rating":
			if p.Rating == nil || p.RatingCount == 0 || !l.st.featureOn(features.Reviews) {
				return nil, true
			}
			return math.Round(*p.Rating*10) / 10, true
		case "rating_count":
			if !l.st.featureOn(features.Reviews) {
				return 0, true
			}
			return p.RatingCount, true
		case "bestseller":
			return p.SalesRank != nil && l.st.featureOn(features.ProductBadges), true
		case "reviews":
			return l.st.reviewsObj(p.ID, p.RatingCount), true
		case "combined_listing":
			return l.combinedObj(p.ID), true
		case "kind", "bundle":
			b := l.bundleObj(p.ID)
			if k == "kind" {
				if b == nil {
					return "standard", true
				}
				return b.Str("kind"), true
			}
			return b, true
		}
		return nil, false
	}
	return o
}

func optionAvailable(variants []any, pos int, val string) bool {
	for _, v := range variants {
		vo := v.(*Obj)
		if vo.Str("option"+strconv.Itoa(pos)) == val {
			if a, _ := vo.Get("available").(bool); a {
				return true
			}
		}
	}
	return false
}

func (l *loader) variantObj(product *Obj, v variantRow, options []productOption) *Obj {
	title := v.Title
	if title == "Default Title" {
		title = "Default Title"
	}
	available := !v.Tracked || v.Policy == "continue" || v.Available > 0
	// Sold out but on pre-order (specs-v2/52): it can be bought, as a pre-order.
	preorder := v.PreOrder && (!available || !v.Tracked) && (v.PreLeft == nil || *v.PreLeft > 0)
	if preorder {
		available = true
	}
	compare := any(nil)
	if v.CompareAt != nil && *v.CompareAt > v.Price {
		compare = *v.CompareAt
	}
	opts := []any{}
	for _, o := range []*string{v.O1, v.O2, v.O3} {
		if o != nil {
			opts = append(opts, *o)
		}
	}
	vo := newObj("variant", title, map[string]any{
		"id": v.ID.String(), "title": title, "price": v.Price, "compare_at_price": compare, "available": available, "sku": v.SKU,
		"barcode": v.Barcode, "option1": deref(v.O1), "option2": deref(v.O2), "option3": deref(v.O3), "options": opts,
		"requires_shipping": v.Shipping, "taxable": v.Taxable, "weight": v.Grams, "weight_unit": v.Unit,
		"inventory_management": map[bool]any{true: "sooquna", false: nil}[v.Tracked], "inventory_policy": v.Policy,
		"url": product.Str("url") + "?variant=" + v.ID.String(), "product": product, "selling_plan_allocations": preorderAllocations(preorder, v),
		"preorder":      preorderObj(preorder, v),
		"quantity_rule": map[string]any{"min": 1, "max": nil, "increment": 1},
	})
	if v.Tracked {
		vo.Set("inventory_quantity", v.Available)
	}
	owv := make([]any, 0, len(opts))
	for i, o := range opts {
		name := ""
		if i < len(options) {
			name = options[i].Name
		}
		owv = append(owv, map[string]any{"name": name, "value": o, "position": i + 1})
	}
	vo.Set("options_with_values", nonNil(owv))
	vid := v.ID
	vo.lazy = func(k string) (any, bool) {
		if k == "components" {
			return l.variantComponents(vid), true
		}
		return nil, false
	}
	return vo
}

// ---------- collections ----------

func (l *loader) collectionObj(c collRow) *Obj {
	if t := l.one("collection", c.ID.String()); t != nil {
		c.Title, c.Body = or(t, "title", c.Title), or(t, "body_html", c.Body)
		c.SEOTitle, c.SEODesc = or(t, "seo_title", c.SEOTitle), or(t, "seo_description", c.SEODesc)
		c.Handle = l.handleFor(t, c.Handle)
	}
	o := newObj("collection", c.Title, map[string]any{
		"id": c.ID.String(), "title": c.Title, "handle": c.Handle, "url": l.localURL(storelinks.CollectionPath(c.Handle)), "description": html(c.Body),
		"products_count": c.Count, "all_products_count": c.Count, "template_suffix": c.Suffix, "published_at": c.PublishedAt,
		"updated_at": c.UpdatedAt, "default_sort_by": dbSort(c.Sort), "seo_title": c.SEOTitle, "seo_description": c.SEODesc,
	})
	if c.Image != nil {
		if img := l.imageObj(*c.Image, c.Title, 1); img != nil {
			o.Set("image", img)
			o.Set("featured_image", img)
		}
	}
	id := c.ID
	l.wireCollection(o, &id, dbSort(c.Sort))
	return o
}

// allProductsCollection is /collections/all.
func (l *loader) allProductsCollection() *Obj {
	var n int
	_ = l.tx.QueryRow(l.ctx, `SELECT count(*) FROM products p WHERE `+publishedProduct).Scan(&n)
	o := newObj("collection", "Products", map[string]any{"id": "all", "title": l.st.translate("collections.all.title", "Products"),
		"handle": "all", "url": l.localURL("/collections/all"), "description": html(""), "products_count": n, "all_products_count": n,
		"default_sort_by": "created-descending", "template_suffix": ""})
	l.wireCollection(o, nil, "created-descending")
	return o
}

func (l *loader) wireCollection(o *Obj, id *uuid.UUID, defaultSort string) {
	sortBy := defaultSort
	if q := l.st.query("sort_by"); q != "" {
		for _, s := range SortOptions {
			if s == q {
				sortBy = q
			}
		}
	}
	o.Set("sort_by", sortBy)
	opts := make([]any, 0, len(SortOptions))
	for _, s := range SortOptions {
		opts = append(opts, map[string]any{"value": s, "name": l.st.translate("sorting."+strings.ReplaceAll(s, "-", "_"), sortLabel(s))})
	}
	o.Set("sort_options", opts)
	o.page = func(key string, offset, limit int) ([]any, int) {
		if key != "products" {
			return nil, 0
		}
		if items, total, ok := l.filteredCollectionPage(id, sortBy, offset, limit); ok {
			return nonNil(items), total
		}
		items, total, err := l.collectionPage(id, sortBy, offset, limit)
		if err != nil {
			l.st.logErr("collection.products", err)
		}
		return nonNil(items), total
	}
	o.lazy = func(k string) (any, bool) {
		switch k {
		case "products": // unpaginated: Sooquna's default of 50
			items, _ := o.page("products", 0, 50)
			return items, true
		case "filters":
			return l.collectionFilters(id, sortBy), true
		case "metafields":
			if id != nil {
				return l.metafields("collection", *id), true
			}
			return map[string]any{}, true
		}
		return nil, false
	}
}

func sortLabel(s string) string {
	return map[string]string{"manual": "Featured", "best-selling": "Best selling", "title-ascending": "Alphabetically, A-Z",
		"title-descending": "Alphabetically, Z-A", "price-ascending": "Price, low to high", "price-descending": "Price, high to low",
		"created-ascending": "Date, old to new", "created-descending": "Date, new to old"}[s]
}

// ---------- menus (linklists) ----------

// Menus are module 21; until then themes get a main menu (home, catalog,
// collections) and a footer menu built from the store.
func (l *loader) linklists() map[string]any {
	link := func(title, url string, children ...any) *Obj {
		return newObj("link", title, map[string]any{"title": title, "url": url, "links": nonNil(children), "active": l.st.path() == url,
			"child_active": false, "levels": map[bool]int{true: 1, false: 0}[len(children) > 0], "type": "http_link"})
	}
	colls, err := l.allCollections(12)
	if err != nil {
		l.st.logErr("menus", err)
	}
	sub := make([]any, 0, len(colls))
	for _, c := range colls {
		sub = append(sub, link(c.Str("title"), c.Str("url")))
	}
	main := []any{link(l.st.translate("general.menu.home", "Home"), "/"), link(l.st.translate("general.menu.catalog", "Catalog"), "/collections/all")}
	if len(sub) > 0 {
		main = append(main, link(l.st.translate("general.menu.collections", "Collections"), "/collections", sub...))
	}
	footer := []any{link(l.st.translate("general.menu.search", "Search"), "/search")}
	menu := func(handle, title string, links []any) *Obj {
		return newObj("linklist", title, map[string]any{"handle": handle, "title": title, "links": links, "levels": 2})
	}
	return map[string]any{"main-menu": menu("main-menu", "Main menu", main), "footer": menu("footer", "Footer menu", footer)}
}

// ---------- settings ----------

// settingsObj resolves raw setting values by type (images, products,
// collections, menus, rich text) when the theme reads them.
func (l *loader) settingsObj(defs []themepkg.Setting, raw map[string]any) *Obj {
	types := map[string]string{}
	vals := map[string]any{}
	for _, d := range defs {
		if d.ID == "" {
			continue
		}
		types[d.ID] = d.Type
		vals[d.ID] = d.Default
	}
	for k, v := range raw {
		vals[k] = v
	}
	o := newObj("settings", "", map[string]any{})
	o.lazy = func(k string) (any, bool) {
		v, ok := vals[k]
		if !ok {
			return nil, false
		}
		return l.resolveSetting(types[k], v), true
	}
	return o
}

func (l *loader) resolveSetting(typ string, v any) any {
	s, _ := v.(string)
	switch typ {
	case "image_picker":
		if id, err := uuid.Parse(strings.TrimPrefix(s, "asset:")); err == nil {
			if img := l.imageObj(id, "", 1); img != nil {
				return img
			}
		}
		return nil
	case "product":
		if s == "" {
			return nil
		}
		if id, err := uuid.Parse(s); err == nil {
			ps, err := l.productsByIDs([]uuid.UUID{id})
			if err == nil && len(ps) > 0 {
				return ps[0]
			}
			return nil
		}
		p, err := l.productByHandle(s)
		if err != nil || p == nil {
			return nil
		}
		return p
	case "collection":
		if s == "" {
			return nil
		}
		if s == "all" {
			return l.allProductsCollection()
		}
		c, err := l.collectionByHandle(s)
		if err != nil || c == nil {
			return nil
		}
		return c
	case "product_list", "collection_list":
		arr, _ := v.([]any)
		var out []any
		for _, it := range arr {
			if r := l.resolveSetting(strings.TrimSuffix(typ, "_list"), it); r != nil {
				out = append(out, r)
			}
		}
		return nonNil(out)
	case "link_list":
		return l.st.linklists()[s]
	case "richtext", "inline_richtext", "html":
		return html(sanitize(s))
	case "url":
		if m, ok := v.(map[string]any); ok {
			return l.linkRef(m)
		}
		return l.st.resolveURL(s)
	case "checkbox":
		b, _ := v.(bool)
		return b
	case "number", "range":
		switch n := v.(type) { // int: loop limits and ranges need it
		case float64:
			if n == float64(int(n)) {
				return int(n)
			}
			return n
		case int64:
			return int(n)
		}
		return v
	case "custom_page":
		if s == "" {
			return nil
		}
		return newObj("custom_page", s, map[string]any{"name": s, "url": l.localURL("/custom/" + s)})
	}
	return v
}

// linkRef renders a typed link from the link picker (specs 20 §3):
// resources are stored by id, so renamed handles keep working, and paths
// get the current language's prefix.
func (l *loader) linkRef(m map[string]any) string {
	str := func(k string) string { s, _ := m[k].(string); return s }
	typ := str("type")
	fixed := map[string]string{"home": "/", "catalog": "/collections/all", "collections": "/collections", "search": "/search",
		"cart": "/cart", "account": "/account"}
	if p, ok := fixed[typ]; ok {
		return l.localURL(p)
	}
	switch typ {
	case "custom_page":
		if name := str("name"); themepkg.SafeURL("/"+name) && l.st.c.has("custom_pages/"+name+".liquid") {
			return l.localURL("/custom/" + name)
		}
		return "#"
	case "policy":
		if name := str("name"); name != "" && themepkg.SafeURL("/"+name) {
			return l.localURL("/policies/" + name)
		}
		return "#"
	case "anchor":
		return "#" + strings.TrimPrefix(str("value"), "#")
	case "url":
		if v := str("value"); themepkg.SafeURL(v) {
			return l.st.resolveURL(v)
		}
		return "#"
	}
	id, err := uuid.Parse(str("id"))
	if err != nil {
		return "#"
	}
	queries := map[string]string{
		"product":    `SELECT '/products/' || handle FROM products WHERE id = $1 AND deleted_at IS NULL`,
		"collection": `SELECT '/collections/' || handle FROM collections WHERE id = $1`,
		"page":       `SELECT '/pages/' || handle FROM pages WHERE id = $1 AND deleted_at IS NULL`,
		"blog":       `SELECT '/blogs/' || handle FROM blogs WHERE id = $1`,
		"article": `SELECT '/blogs/' || b.handle || '/' || a.handle FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
			WHERE a.id = $1`,
	}
	q, ok := queries[typ]
	if !ok {
		return "#"
	}
	var p string
	if err := l.tx.QueryRow(l.ctx, q, id).Scan(&p); err != nil {
		return "#"
	}
	return l.localURL(p)
}

// ---------- helpers ----------

func nonNil(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func ptrOr(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

func videoHost(u string) string {
	if strings.Contains(u, "vimeo") {
		return "vimeo"
	}
	return "youtube"
}

// assetOf returns the media asset behind an image object.
func assetOf(v any) (media.Asset, bool) {
	o, ok := v.(*Obj)
	if !ok || o == nil {
		return media.Asset{}, false
	}
	a, ok := o.fields["__asset"].(media.Asset)
	return a, ok
}

// localURL puts a storefront path under the current language's prefix
// (/en/products/x on an Arabic-first store), as Sooquna's url attributes do.
func (l *loader) localURL(path string) string {
	if l.st == nil {
		return path
	}
	return l.st.rootURL() + path
}

// preorderObj is variant.preorder: active (sells as a pre-order now),
// expected_ship_date and remaining (nil: no maximum).
func preorderObj(on bool, v variantRow) map[string]any {
	var left any
	if v.PreLeft != nil {
		left = *v.PreLeft
	}
	return map[string]any{"active": on, "expected_ship_date": v.ShipDate, "remaining": left}
}

// preorderAllocations: the pre-order plan as Sooquna themes read selling plans.
func preorderAllocations(on bool, v variantRow) []any {
	if !on {
		return []any{}
	}
	return []any{map[string]any{"price": v.Price, "compare_at_price": v.Price,
		"selling_plan": map[string]any{"name": "Pre-order", "category": "pre_order", "expected_ship_date": v.ShipDate}}}
}

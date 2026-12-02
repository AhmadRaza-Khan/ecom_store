package render

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/search"
)

// Storefront search and filters (specs 25) on Meilisearch. Every path
// falls back to the database query when search isn't configured or fails,
// so a Meilisearch outage degrades results instead of breaking pages.

// SetSearch enables Meilisearch-backed search and filters.
func (r *Renderer) SetSearch(s *search.Service) { r.search = s }

func (r *Renderer) searchOn() bool { return r.search != nil && r.search.Enabled() }

// filterSpecs: the store's storefront filters (once per render).
func (st *state) filterSpecs() []search.FilterSpec {
	if st.filters == nil {
		list, err := st.r.search.Filters(st.ctx, st.tx)
		if err != nil {
			st.logErr("search.filters", err)
		}
		st.filters = nonNilSpecs(list)
	}
	return st.filters
}

func nonNilSpecs(xs []search.FilterSpec) []search.FilterSpec {
	if xs == nil {
		return []search.FilterSpec{}
	}
	return xs
}

func (st *state) productQuery(text string, collection *uuid.UUID, sortBy string) search.Query {
	return search.Query{Text: text, CollectionID: collection, Params: st.req.URL.Query(), Sort: sortBy, Filters: st.filterSpecs(),
		Decimals: decimals(st.sc.Currency), Families: st.familyDisplay(collection)}
}

// meiliProducts runs a product query and loads the page's products.
func (l *loader) meiliProducts(q search.Query) ([]any, int, []search.Facet, error) {
	res, err := l.r.search.Products(l.ctx, l.st.sc.ID, q)
	if err != nil {
		return nil, 0, nil, err
	}
	objs, err := l.productsByIDs(res.ProductIDs)
	return list(objs), res.Total, res.Facets, err
}

// ---------- Liquid filter objects (Sooquna's filter / filter_value) ----------

// pageURL builds the current page's URL with changed parameters (page reset).
func (st *state) urlWith(change func(q url.Values)) string {
	q := st.req.URL.Query()
	q.Del("page")
	change(q)
	u := st.rootURL() + st.req.URL.Path
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	return u
}

func (st *state) filterObjs(facets []search.Facet) []any {
	out := make([]any, 0, len(facets))
	for _, f := range facets {
		param := f.Param
		// The merchant's label; the untouched defaults follow the visitor's language.
		label := f.Spec.Label
		if t := st.l.one("search_filter", f.Spec.ID.String()); t != nil {
			label = or(t, "label", label)
		} else if defaultLabels[f.Spec.Kind] == label {
			label = st.translate("filters."+f.Spec.Kind, label)
		}
		obj := map[string]any{"label": label, "param_name": param, "type": f.Type, "presentation": presentation(f.Spec),
			"url_to_remove": st.urlWith(func(q url.Values) {
				q.Del(param)
				q.Del(param + ".gte")
				q.Del(param + ".lte")
			})}
		if f.Type == "price_range" {
			val := func(v *int64, p string) map[string]any {
				m := map[string]any{"param_name": p, "value": nil}
				if v != nil {
					m["value"] = moneyPlain(*v, decimals(st.sc.Currency))
				}
				return m
			}
			obj["min_value"], obj["max_value"] = val(f.Min, param+".gte"), val(f.Max, param+".lte")
			obj["range_max"] = f.RangeMax
			obj["range_min"] = f.RangeMin
			var active []any
			if f.Min != nil || f.Max != nil {
				active = append(active, map[string]any{"label": priceLabel(st, f), "url_to_remove": obj["url_to_remove"], "param_name": param})
			}
			obj["active_values"], obj["values"], obj["inactive_values"] = nonNil(active), []any{}, []any{}
			out = append(out, obj)
			continue
		}
		var values, active, inactive []any
		for _, v := range f.Values {
			vl := v.Label
			if f.Spec.Kind == "availability" {
				vl = map[string]string{"1": st.translate("products.facets.in_stock", "In stock"),
					"0": st.translate("products.facets.out_of_stock", "Out of stock")}[v.Value]
			}
			value := v.Value
			fv := map[string]any{"label": vl, "value": value, "count": v.Count, "active": v.Active, "param_name": param,
				"url_to_add": st.urlWith(func(q url.Values) { q.Add(param, value) }),
				"url_to_remove": st.urlWith(func(q url.Values) {
					keep := []string{}
					for _, x := range q[param] {
						if x != value {
							keep = append(keep, x)
						}
					}
					q[param] = keep
				})}
			if f.Spec.Kind == "option" {
				if c := swatchColor(vl); c != "" {
					fv["swatch"] = map[string]any{"color": c}
				}
			}
			values = append(values, fv)
			if v.Active {
				active = append(active, fv)
			} else {
				inactive = append(inactive, fv)
			}
		}
		obj["values"], obj["active_values"], obj["inactive_values"] = nonNil(values), nonNil(active), nonNil(inactive)
		out = append(out, obj)
	}
	return out
}

var defaultLabels = map[string]string{"availability": "Availability", "price": "Price", "product_type": "Product type", "vendor": "Brand"}

func presentation(f search.FilterSpec) string {
	if f.Kind == "option" && (strings.EqualFold(f.Key, "color") || strings.EqualFold(f.Key, "colour") || f.Key == "اللون") {
		return "swatch"
	}
	return "text"
}

// swatchColor: a CSS color for common color names (themes may override).
func swatchColor(name string) string {
	known := map[string]string{"black": "#111", "white": "#fff", "red": "#d33", "blue": "#2b59c3", "green": "#2e8b57", "yellow": "#f2c94c",
		"pink": "#f4a6c0", "purple": "#7b4fa0", "orange": "#f08a24", "brown": "#7a5230", "beige": "#e8dcc3", "grey": "#999", "gray": "#999",
		"navy": "#1f2a44", "cream": "#f5efe1", "gold": "#c9a227", "silver": "#c0c0c0"}
	return known[strings.ToLower(strings.TrimSpace(name))]
}

func moneyPlain(minor int64, dec int) string {
	s := strconv.FormatInt(minor, 10)
	if dec == 0 {
		return s
	}
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for len(s) <= dec {
		s = "0" + s
	}
	out := s[:len(s)-dec] + "." + s[len(s)-dec:]
	if neg {
		out = "-" + out
	}
	return out
}

func priceLabel(st *state, f search.Facet) string {
	dec := decimals(st.sc.Currency)
	from, to := "", ""
	if f.Min != nil {
		from = moneyPlain(*f.Min, dec)
	}
	if f.Max != nil {
		to = moneyPlain(*f.Max, dec)
	}
	return st.sc.Currency + " " + from + "–" + to
}

// ---------- collections ----------

// collectionFilters: facet counts for the collection (Meilisearch even
// without active filters, so shoppers see what they can filter by).
func (l *loader) collectionFilters(id *uuid.UUID, sortBy string) []any {
	if !l.r.searchOn() || len(l.st.filterSpecs()) == 0 {
		return []any{}
	}
	q := l.st.productQuery("", id, sortBy)
	q.Limit = 1
	_, _, facets, err := l.meiliProducts(q)
	if err != nil {
		l.st.logErr("collection.filters", err)
		return []any{}
	}
	return nonNil(l.st.filterObjs(facets))
}

// filteredCollectionPage serves a collection page through Meilisearch when
// filters are active (§3); ok=false means use the database.
func (l *loader) filteredCollectionPage(id *uuid.UUID, sortBy string, offset, limit int) ([]any, int, bool) {
	if !l.r.searchOn() || !search.ActiveParams(l.st.req.URL.Query()) {
		return nil, 0, false
	}
	q := l.st.productQuery("", id, sortBy)
	q.Offset, q.Limit = offset, limit
	items, total, _, err := l.meiliProducts(q)
	if err != nil {
		l.st.logErr("collection.products", err)
		return nil, 0, false
	}
	return items, total, true
}

// ---------- search page ----------

var searchSorts = []string{"relevance", "price-ascending", "price-descending", "created-descending", "best-selling"}

func (r *Renderer) prepSearch(st *state, w http.ResponseWriter) (int, error) {
	q := strings.TrimSpace(st.query("q"))
	if len([]rune(q)) > 200 {
		q = string([]rune(q)[:200])
	}
	types := []string{"product", "page", "article"}
	if t := st.query("type"); t != "" {
		types = nil
		for _, x := range strings.Split(t, ",") {
			if x = strings.TrimSpace(x); (x == "product" || x == "page" || x == "article" || x == "collection") && !contains(types, x) {
				types = append(types, x)
			}
		}
		if len(types) == 0 {
			types = []string{"product"}
		}
	}
	sortBy := "relevance"
	if s := st.query("sort_by"); contains(searchSorts, s) {
		sortBy = s
	}
	opts := make([]any, 0, len(searchSorts))
	for _, s := range searchSorts {
		opts = append(opts, map[string]any{"value": s, "name": st.translate("sorting."+strings.ReplaceAll(s, "-", "_"), sortLabel(s))})
	}
	typeList := make([]any, len(types))
	for i, t := range types {
		typeList[i] = t
	}
	sobj := newObj("search", "", map[string]any{"terms": q, "performed": q != "", "types": typeList, "sort_by": sortBy,
		"default_sort_by": "relevance", "sort_options": opts})
	// Meilisearch: content results (pages, articles) first, then products,
	// paginated as one list (Sooquna mixes them the same way).
	var content []any
	var facets []search.Facet
	contentDone, facetsDone := false, false
	useMeili := r.searchOn() && q != ""
	loadContent := func() []any {
		if contentDone {
			return content
		}
		contentDone = true
		var kinds []string
		for _, t := range types {
			if t != "product" {
				kinds = append(kinds, t)
			}
		}
		if !useMeili || len(kinds) == 0 {
			return content
		}
		hits, _, err := r.search.Content(st.ctx, st.sc.ID, q, kinds, 0, 50)
		if err != nil {
			st.logErr("search.content", err)
			return content
		}
		for _, h := range hits {
			content = append(content, newObj(h.Kind, h.Title, map[string]any{"object_type": h.Kind, "title": h.Title,
				"url": st.rootURL() + h.URL, "id": h.RefID.String()}))
		}
		return content
	}
	wantProducts := contains(types, "product")
	sobj.page = func(key string, offset, limit int) ([]any, int) {
		if key != "results" {
			return nil, 0
		}
		if q == "" {
			return []any{}, 0
		}
		if !useMeili {
			items, total, err := st.l.search(q, offset, limit)
			if err != nil {
				st.logErr("search", err)
			}
			sobj.fields["results_count"] = total
			return nonNil(items), total
		}
		c := loadContent()
		var out []any
		if offset < len(c) {
			out = append(out, c[offset:min(len(c), offset+limit)]...)
		}
		total := len(c)
		if wantProducts {
			pq := st.productQuery(q, nil, sortBy)
			pq.Offset, pq.Limit = max(0, offset-len(c)), max(1, limit-len(out))
			items, n, fs, err := st.l.meiliProducts(pq)
			if err != nil {
				st.logErr("search", err)
				items, n, _ = st.l.search(q, pq.Offset, pq.Limit)
			}
			if !facetsDone {
				facets, facetsDone = fs, true
			}
			if len(out) < limit {
				out = append(out, items...)
			}
			total += n
		}
		sobj.fields["results_count"] = total
		if offset == 0 && st.req.Method == http.MethodGet {
			if err := search.RecordSearch(st.ctx, st.tx, q, total); err != nil {
				st.logErr("search.analytics", err)
			}
		}
		return nonNil(out), total
	}
	sobj.lazy = func(k string) (any, bool) {
		switch k {
		case "results":
			items, _ := sobj.page("results", 0, 50)
			return items, true
		case "results_count":
			_, total := sobj.page("results", 0, 1)
			return total, true
		case "filters":
			if !useMeili || !wantProducts {
				return []any{}, true
			}
			if !facetsDone {
				sobj.page("results", 0, 1)
			}
			return nonNil(st.filterObjs(facets)), true
		}
		return nil, false
	}
	if !useMeili && q != "" {
		if err := search.RecordSearch(st.ctx, st.tx, q, -1); err != nil {
			st.logErr("search.analytics", err)
		}
	}
	st.globals["search"] = sobj
	st.globals["page_title"] = st.translate("general.search.title", "Search")
	return 0, nil
}

// ---------- predictive search (§2) ----------

type suggestions struct {
	products, collections, pages, articles []any
	queries                                []any
}

func (st *state) suggest(q string, limit int, types []string) suggestions {
	var s suggestions
	want := func(t string) bool { return len(types) == 0 || contains(types, t) }
	if q == "" {
		return s
	}
	if want("product") {
		var err error
		if st.r.searchOn() {
			pq := st.productQuery(q, nil, "relevance")
			pq.Limit, pq.Filters, pq.Params = limit, nil, nil
			s.products, _, _, err = st.l.meiliProducts(pq)
		}
		if !st.r.searchOn() || err != nil {
			if err != nil {
				st.logErr("suggest", err)
			}
			s.products, _, _ = st.l.search(q, 0, limit)
		}
	}
	if st.r.searchOn() {
		var kinds []string
		for _, k := range []string{"collection", "page", "article"} {
			if want(k) {
				kinds = append(kinds, k)
			}
		}
		if len(kinds) > 0 {
			hits, _, err := st.r.search.Content(st.ctx, st.sc.ID, q, kinds, 0, limit*len(kinds))
			if err != nil {
				st.logErr("suggest.content", err)
			}
			for _, h := range hits {
				o := newObj(h.Kind, h.Title, map[string]any{"object_type": h.Kind, "title": h.Title, "url": st.rootURL() + h.URL, "id": h.RefID.String()})
				switch {
				case h.Kind == "collection" && len(s.collections) < limit:
					s.collections = append(s.collections, o)
				case h.Kind == "page" && len(s.pages) < limit:
					s.pages = append(s.pages, o)
				case h.Kind == "article" && len(s.articles) < limit:
					s.articles = append(s.articles, o)
				}
			}
		}
	}
	if want("query") {
		terms, err := search.PopularQueries(st.ctx, st.tx, q, min(limit, 4))
		if err != nil {
			st.logErr("suggest.queries", err)
		}
		norm := search.Normalize(q)
		for _, t := range terms {
			styled := t
			if strings.HasPrefix(t, norm) {
				styled = esc(t[:len(norm)]) + `<mark>` + esc(t[len(norm):]) + `</mark>`
			}
			s.queries = append(s.queries, map[string]any{"text": t, "styled_text": html(styled),
				"url": st.rootURL() + "/search?q=" + url.QueryEscape(t)})
		}
	}
	return s
}

func suggestTypes(st *state) []string {
	raw := st.query("resources[type]")
	if raw == "" {
		return nil
	}
	var out []string
	for _, t := range strings.Split(raw, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// prepSuggest: predictive search rendered by the theme's predictive-search section.
func (r *Renderer) prepSuggest(st *state, w http.ResponseWriter) (int, error) {
	q := strings.TrimSpace(st.query("q"))
	limit := 4
	if st.query("resources[limit]") != "" {
		limit = max(1, min(atoi(st.query("resources[limit]")), 10))
	}
	s := st.suggest(q, limit, suggestTypes(st))
	st.globals["predictive_search"] = map[string]any{"performed": q != "", "terms": q, "resources": map[string]any{
		"products": nonNil(s.products), "collections": nonNil(s.collections), "pages": nonNil(s.pages), "articles": nonNil(s.articles),
		"queries": nonNil(s.queries)}}
	return 0, nil
}

// httpSuggest is /search/suggest.json (Sooquna's predictive search API).
func (r *Renderer) httpSuggest(w http.ResponseWriter, req *http.Request) {
	r.withState(w, req, func(st *state) (any, int) {
		limit := max(1, min(atoi(firstNonEmpty(st.query("resources[limit]"), "4")), 10))
		s := st.suggest(strings.TrimSpace(st.query("q")), limit, suggestTypes(st))
		products := make([]any, 0, len(s.products))
		for _, it := range s.products {
			p := it.(*Obj)
			m := map[string]any{"id": p.Get("id"), "title": p.Get("title"), "handle": p.Get("handle"), "url": p.Get("url"), "price": p.Get("price"),
				"available": p.Get("available"), "vendor": p.Get("vendor"), "image": nil}
			if img := p.Get("featured_image"); img != nil {
				m["image"] = st.imageURL(img, map[string]any{"width": 200})
			}
			products = append(products, m)
		}
		simple := func(xs []any) []any {
			out := make([]any, 0, len(xs))
			for _, x := range xs {
				o := x.(*Obj)
				out = append(out, map[string]any{"id": o.Get("id"), "title": o.Get("title"), "url": o.Get("url")})
			}
			return out
		}
		queries := make([]any, 0, len(s.queries))
		for _, x := range s.queries {
			m := x.(map[string]any)
			queries = append(queries, map[string]any{"text": m["text"], "styled_text": str(m["styled_text"]), "url": m["url"]})
		}
		return map[string]any{"resources": map[string]any{"results": map[string]any{"products": products, "collections": simple(s.collections),
			"pages": simple(s.pages), "articles": simple(s.articles), "queries": queries}}}, http.StatusOK
	})
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

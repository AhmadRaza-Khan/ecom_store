package search

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/meili"
)

// FilterSpec is one storefront filter the merchant turned on (§3).
type FilterSpec struct {
	ID       uuid.UUID `json:"id"`
	Kind     string    `json:"kind"` // availability | price | product_type | vendor | tag | option | metafield | category
	Key      string    `json:"key"`  // option name / metafield namespace.key
	Label    string    `json:"label"`
	Position int       `json:"position"`
}

// Param is the URL parameter for a filter, as Sooquna names them.
func (f FilterSpec) Param() string {
	switch f.Kind {
	case "availability":
		return "filter.v.availability"
	case "price":
		return "filter.v.price"
	case "product_type":
		return "filter.p.product_type"
	case "vendor":
		return "filter.p.vendor"
	case "tag":
		return "filter.p.tag"
	case "option":
		return "filter.v.option." + optKey(f.Key)
	case "metafield":
		return "filter.p.m." + strings.ToLower(f.Key)
	case "category":
		return "filter.p.t.category"
	}
	return ""
}

func (f FilterSpec) attr() string {
	switch f.Kind {
	case "availability":
		return "available"
	case "price":
		return "price_min"
	case "product_type":
		return "product_type"
	case "vendor":
		return "vendor"
	case "tag":
		return "tags"
	case "option":
		return "opts"
	case "metafield":
		return "mfs"
	case "category":
		return "category"
	}
	return ""
}

// prefix for values stored as "key:value" (options, metafields).
func (f FilterSpec) prefix() string {
	switch f.Kind {
	case "option":
		return optKey(f.Key) + ":"
	case "metafield":
		return strings.ToLower(f.Key) + ":"
	}
	return ""
}

// Query is a storefront product search or a filtered collection.
type Query struct {
	Text         string
	CollectionID *uuid.UUID
	Params       url.Values // the request's filter.* parameters
	Sort         string     // Sooquna sort_by
	Offset       int
	Limit        int
	Filters      []FilterSpec
	Decimals     int // currency minor units
	// Families: one result per combined listing family (specs-v2/64).
	Families bool
}

type FacetValue struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Count  int    `json:"count"`
	Active bool   `json:"active"`
}

type Facet struct {
	Spec   FilterSpec
	Param  string
	Type   string // list | price_range | boolean
	Values []FacetValue
	// price_range: bounds of the matching products and the active range (minor units).
	RangeMin, RangeMax int64
	Min, Max           *int64
}

type Result struct {
	ProductIDs []uuid.UUID
	Total      int
	Facets     []Facet
}

// ActiveParams reports whether a request filters (collections only go to
// Meilisearch when it does, §3).
func ActiveParams(v url.Values) bool {
	for k, vals := range v {
		if strings.HasPrefix(k, "filter.") && len(vals) > 0 && vals[0] != "" {
			return true
		}
	}
	return false
}

func (q Query) values(f FilterSpec) []string {
	var out []string
	for _, v := range q.Params[f.Param()] {
		if v = strings.TrimSpace(v); v != "" && !contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func (q Query) toMinor(s string) (int64, bool) {
	f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)
	if err != nil || f < 0 || math.IsInf(f, 0) {
		return 0, false
	}
	return int64(math.Round(f * math.Pow10(q.Decimals))), true
}

// clause is one filter group's expression ("" when it isn't active).
func (q Query) clause(f FilterSpec) string {
	if f.Kind == "price" {
		var parts []string
		if v, ok := q.toMinor(q.Params.Get("filter.v.price.gte")); ok {
			parts = append(parts, fmt.Sprintf("price_min >= %d", v))
		}
		if v, ok := q.toMinor(q.Params.Get("filter.v.price.lte")); ok {
			parts = append(parts, fmt.Sprintf("price_min <= %d", v))
		}
		return strings.Join(parts, " AND ")
	}
	vals := q.values(f)
	if len(vals) == 0 {
		return ""
	}
	if f.Kind == "availability" {
		// "1" in stock, "0" out of stock; both = no filter.
		if contains(vals, "1") && contains(vals, "0") {
			return ""
		}
		if contains(vals, "1") {
			return "available = true"
		}
		return "available = false"
	}
	ors := make([]string, len(vals))
	for i, v := range vals {
		ors[i] = f.attr() + " = " + meili.Quote(f.prefix()+v)
	}
	return "(" + strings.Join(ors, " OR ") + ")"
}

func (q Query) base(storeID uuid.UUID) []string {
	out := []string{"store_id = " + meili.Quote(storeID.String())}
	if q.CollectionID != nil {
		out = append(out, "collection_ids = "+meili.Quote(q.CollectionID.String()))
	}
	return out
}

func (q Query) filterExcept(storeID uuid.UUID, skip int) string {
	parts := q.base(storeID)
	for i, f := range q.Filters {
		if i == skip {
			continue
		}
		if c := q.clause(f); c != "" {
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, " AND ")
}

// sorts maps Sooquna's sort_by to Meilisearch.
func sorts(s string) []string {
	switch s {
	case "price-ascending":
		return []string{"price_min:asc"}
	case "price-descending":
		return []string{"price_min:desc"}
	case "created-descending":
		return []string{"created_at:desc"}
	case "created-ascending":
		return []string{"created_at:asc"}
	case "best-selling":
		return []string{"best_selling:desc"}
	case "title-ascending":
		return []string{"title:asc"}
	case "title-descending":
		return []string{"title:desc"}
	}
	return nil // relevance (and manual: Meilisearch ranks)
}

// Products searches the store's storefront products with filters and
// returns the page of ids, the total and facet counts.
func (s *Service) Products(ctx context.Context, storeID uuid.UUID, q Query) (Result, error) {
	if q.Limit <= 0 {
		q.Limit = 24
	}
	idx := s.ix.idx(IdxProducts)
	main := meili.SearchRequest{IndexUID: idx, Q: Normalize(q.Text), Filter: q.filterExcept(storeID, -1), Sort: sorts(q.Sort),
		Offset: q.Offset, Limit: q.Limit, AttributesToRetrieve: []string{"product_id"}}
	// Smart search: results by meaning too ("summer dress" finds a linen
	// abaya), when the store chose it and there are words to search.
	if q.Families {
		main.Distinct = "family_id"
	}
	if main.Q != "" && len(q.Sort) == 0 && s.smartOn(ctx, storeID) {
		main.Hybrid = &meili.Hybrid{SemanticRatio: 0.5, Embedder: "default"}
	}
	// Facets of inactive groups come with the main query; each active list
	// group asks again without its own selection (disjunctive counts).
	reqs := []meili.SearchRequest{main}
	own := map[int]int{} // filter index -> request index
	for i, f := range q.Filters {
		attr := f.attr()
		if attr == "" {
			continue
		}
		if q.clause(f) != "" && f.Kind != "price" {
			own[i] = len(reqs)
			reqs = append(reqs, meili.SearchRequest{IndexUID: idx, Q: main.Q, Filter: q.filterExcept(storeID, i), Facets: []string{attr}, Limit: 0})
			continue
		}
		if !contains(reqs[0].Facets, attr) {
			reqs[0].Facets = append(reqs[0].Facets, attr)
		}
	}
	// Price bounds without the price filter, so the slider's range doesn't
	// shrink to the selection.
	priceReq := -1
	for i, f := range q.Filters {
		if f.Kind == "price" {
			priceReq = len(reqs)
			reqs = append(reqs, meili.SearchRequest{IndexUID: idx, Q: main.Q, Filter: q.filterExcept(storeID, i), Facets: []string{"price_min"}, Limit: 0})
		}
	}
	res, err := s.m.MultiSearch(ctx, reqs)
	if err != nil {
		return Result{}, err
	}
	out := Result{Total: res[0].EstimatedTotalHits}
	for _, h := range res[0].Hits {
		var d struct {
			ProductID uuid.UUID `json:"product_id"`
		}
		if json.Unmarshal(h, &d) == nil {
			out.ProductIDs = append(out.ProductIDs, d.ProductID)
		}
	}
	for i, f := range q.Filters {
		dist := res[0].FacetDistribution
		if r, ok := own[i]; ok {
			dist = res[r].FacetDistribution
		}
		fc := Facet{Spec: f, Param: f.Param(), Type: "list"}
		switch f.Kind {
		case "price":
			fc.Type = "price_range"
			if priceReq >= 0 {
				st := res[priceReq].FacetStats["price_min"]
				fc.RangeMin, fc.RangeMax = int64(st.Min), int64(st.Max)
			}
			if v, ok := q.toMinor(q.Params.Get("filter.v.price.gte")); ok {
				fc.Min = &v
			}
			if v, ok := q.toMinor(q.Params.Get("filter.v.price.lte")); ok {
				fc.Max = &v
			}
		case "availability":
			fc.Type = "boolean"
			active := q.values(f)
			for _, v := range []struct{ key, val string }{{"true", "1"}, {"false", "0"}} {
				fc.Values = append(fc.Values, FacetValue{Value: v.val, Count: dist["available"][v.key], Active: contains(active, v.val)})
			}
		default:
			active := q.values(f)
			pre := f.prefix()
			seen := map[string]bool{}
			for raw, n := range dist[f.attr()] {
				if pre != "" {
					v, ok := strings.CutPrefix(raw, pre)
					if !ok {
						continue
					}
					raw = v
				}
				seen[raw] = true
				fc.Values = append(fc.Values, FacetValue{Value: raw, Label: raw, Count: n, Active: contains(active, raw)})
			}
			// Selected values with no matches stay visible (to unselect).
			for _, v := range active {
				if !seen[v] {
					fc.Values = append(fc.Values, FacetValue{Value: v, Label: v, Active: true})
				}
			}
			sort.Slice(fc.Values, func(a, b int) bool { return fc.Values[a].Label < fc.Values[b].Label })
		}
		out.Facets = append(out.Facets, fc)
	}
	return out, nil
}

// ContentHit is a collection, page or article result.
type ContentHit struct {
	Kind  string    `json:"kind"`
	RefID uuid.UUID `json:"ref_id"`
	Title string    `json:"title"`
	URL   string    `json:"url"`
}

// Content searches collections, pages and articles.
func (s *Service) Content(ctx context.Context, storeID uuid.UUID, text string, kinds []string, offset, limit int) ([]ContentHit, int, error) {
	filter := "store_id = " + meili.Quote(storeID.String())
	if len(kinds) > 0 {
		q := make([]string, len(kinds))
		for i, k := range kinds {
			q[i] = meili.Quote(k)
		}
		filter += " AND kind IN [" + strings.Join(q, ", ") + "]"
	}
	res, err := s.m.Search(ctx, s.ix.idx(IdxContent), meili.SearchRequest{Q: Normalize(text), Filter: filter, Offset: offset, Limit: limit,
		AttributesToRetrieve: []string{"kind", "ref_id", "title", "url"}})
	if err != nil {
		return nil, 0, err
	}
	out := make([]ContentHit, 0, len(res.Hits))
	for _, h := range res.Hits {
		var c ContentHit
		if json.Unmarshal(h, &c) == nil {
			out = append(out, c)
		}
	}
	return out, res.EstimatedTotalHits, nil
}

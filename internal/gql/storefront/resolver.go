package storefront

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/gql"
	"github.com/sooquna/sooquna/internal/platform/errs"
	pmoney "github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/storefrontapi"
)

// REST route prefixes (API paths, not shop links).
const (
	collectionsPath = "/collections/"
	pagesPath       = "/pages/"
	productsPath    = "/products/"
)

// Resolver serves the Storefront API's GraphQL (specs-v2/56) over the
// Storefront REST routes, in-process: the same published data, languages,
// prices and carts (checkout stays on the hosted checkout).
type Resolver struct {
	// REST calls a Storefront API route for the request's store.
	REST func(ctx context.Context, method, path string, body any, customerToken string) (int, []byte, error)
}

func (r *Resolver) get(ctx context.Context, path string, token string, v any) (bool, error) {
	status, body, err := r.REST(ctx, http.MethodGet, path, nil, token)
	if err != nil {
		return false, err
	}
	switch {
	case status == http.StatusNotFound:
		return false, nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return false, errs.Unauthenticated("invalid_customer_token", firstErr(body, "Sign in again: the customer access token is invalid or expired."))
	case status >= 300:
		return false, fmt.Errorf("storefront %s: %d", path, status)
	}
	return true, json.Unmarshal(body, v)
}

func firstErr(body []byte, fallback string) string {
	var e struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &e) == nil && e.Detail != "" {
		return e.Detail
	}
	return fallback
}

// change runs a cart or customer change; refused input is userErrors.
func (r *Resolver) change(ctx context.Context, method, path string, body any, token string, v any) ([]*UserError, error) {
	status, resp, err := r.REST(ctx, method, path, body, token)
	if err != nil {
		return nil, err
	}
	if status < 300 {
		if v != nil && len(resp) > 0 {
			return nil, json.Unmarshal(resp, v)
		}
		return nil, nil
	}
	var e struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
		Errors []struct {
			Field, Code, Message string
		} `json:"errors"`
	}
	_ = json.Unmarshal(resp, &e)
	if status == http.StatusTooManyRequests {
		return nil, errs.RateLimited("throttled", firstErr(resp, "Too many requests."), 0)
	}
	if status >= 500 {
		return nil, errs.Internal(nil)
	}
	var out []*UserError
	for _, fe := range e.Errors {
		code := strings.ToUpper(fe.Code)
		out = append(out, &UserError{Field: []string{fe.Field}, Code: &code, Message: fe.Message})
	}
	if len(out) == 0 {
		code := strings.ToUpper(firstOf(e.Code, "invalid"))
		out = append(out, &UserError{Code: &code, Message: firstOf(e.Detail, http.StatusText(status))})
	}
	return out, nil
}

func firstOf(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ---------- shapes ----------

func money(m storefrontapi.Money) *MoneyV2 {
	return &MoneyV2{Amount: moneyDec(m), CurrencyCode: m.Currency}
}

func moneyDec(m storefrontapi.Money) string {
	return moneyDecimal(m.Amount, m.Currency)
}

func optMoney(m *storefrontapi.Money) *MoneyV2 {
	if m == nil {
		return nil
	}
	return money(*m)
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func num(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return 0
}

func i32(v *int32) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

func i64(v *int64) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

func plainText(h string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(h, " "))), " ")
}

func seo(s storefrontapi.SEO) *Seo {
	return &Seo{Title: optStr(s.Title), Description: optStr(s.Description)}
}

func image(i *storefrontapi.Image) *Image {
	if i == nil || i.URL == "" {
		return nil
	}
	return &Image{i: *i}
}

// imageURL is the smallest rendition at least width wide.
func imageURL(i storefrontapi.Image, width *int) string {
	if width == nil || *width <= 0 {
		return i.URL
	}
	best, bw := "", 0
	for _, v := range i.Variants {
		if v.Width >= *width && (bw == 0 || v.Width < bw) {
			best, bw = v.URL, v.Width
		}
	}
	if best == "" {
		return i.URL
	}
	return best
}

func featured(p storefrontapi.Product) *Image {
	if len(p.Images) == 0 {
		return nil
	}
	return &Image{i: p.Images[0]}
}

func options(p storefrontapi.Product) []*ProductOption {
	out := make([]*ProductOption, len(p.Options))
	for i, o := range p.Options {
		out[i] = &ProductOption{Name: o.Name, Values: nonNil(o.Values)}
	}
	return out
}

func optionNames(p storefrontapi.Product) []string {
	names := make([]string, len(p.Options))
	for i, o := range p.Options {
		names[i] = o.Name
	}
	return names
}

func (v *ProductVariant) selected() []*SelectedOption {
	out := make([]*SelectedOption, 0, len(v.v.Options))
	for i, val := range v.v.Options {
		name := "Title"
		if i < len(v.options) {
			name = v.options[i]
		}
		out = append(out, &SelectedOption{Name: name, Value: val})
	}
	return out
}

// ---------- paging over loaded lists ----------

func offsetPage(first *int, after *string) (int, int, error) {
	limit := 20
	if first != nil {
		limit = *first
	}
	if limit < 0 || limit > 100 {
		return 0, 0, errs.Invalid("invalid_page", "Give first up to 100.")
	}
	offset := 0
	if after != nil && *after != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(decodeCursor(*after), "o:"))
		if err != nil {
			return 0, 0, errs.Invalid("invalid_cursor", "Invalid cursor.")
		}
		offset = n
	}
	return limit, offset, nil
}

func decodeCursor(s string) string {
	b, err := base64Decode(s)
	if err != nil {
		return ""
	}
	return string(b)
}

func cursorAt(n int) string { return base64Encode([]byte("o:" + strconv.Itoa(n))) }

func pageOf[T any](items []T, first *int, after *string) ([]T, []string, *PageInfo, error) {
	limit, offset, err := offsetPage(first, after)
	if err != nil {
		return nil, nil, nil, err
	}
	start := min(offset, len(items))
	end := min(start+limit, len(items))
	out := items[start:end]
	cursors := make([]string, len(out))
	for i := range out {
		cursors[i] = cursorAt(start + i + 1)
	}
	info := &PageInfo{HasNextPage: end < len(items), HasPreviousPage: start > 0}
	if len(cursors) > 0 {
		info.StartCursor, info.EndCursor = &cursors[0], &cursors[len(cursors)-1]
	}
	return out, cursors, info, nil
}

func variantConn(p storefrontapi.Product, first *int, after *string) (*ProductVariantConnection, error) {
	items, cursors, info, err := pageOf(p.Variants, first, after)
	if err != nil {
		return nil, err
	}
	names := optionNames(p)
	c := &ProductVariantConnection{PageInfo: info, Nodes: []*ProductVariant{}, Edges: []*ProductVariantEdge{}}
	for i, v := range items {
		n := &ProductVariant{v: v, options: names}
		c.Nodes = append(c.Nodes, n)
		c.Edges = append(c.Edges, &ProductVariantEdge{Cursor: cursors[i], Node: n})
	}
	return c, nil
}

func imageConn(images []storefrontapi.Image, first *int, after *string) (*ImageConnection, error) {
	items, cursors, info, err := pageOf(images, first, after)
	if err != nil {
		return nil, err
	}
	c := &ImageConnection{PageInfo: info, Nodes: []*Image{}, Edges: []*ImageEdge{}}
	for i, im := range items {
		n := &Image{i: im}
		c.Nodes = append(c.Nodes, n)
		c.Edges = append(c.Edges, &ImageEdge{Cursor: cursors[i], Node: n})
	}
	return c, nil
}

// restList is a Storefront REST list page.
type restList[T any] struct {
	Data     []T `json:"data"`
	PageInfo struct {
		HasNextPage bool   `json:"has_next_page"`
		EndCursor   string `json:"end_cursor"`
	} `json:"page_info"`
}

func listQuery(first *int, after *string, extra url.Values) (string, error) {
	limit, _, err := offsetPage(first, after)
	if err != nil {
		return "", err
	}
	q := url.Values{"first": {strconv.Itoa(limit)}}
	if after != nil && *after != "" {
		q.Set("after", *after)
	}
	for k, v := range extra {
		q[k] = v
	}
	return "?" + q.Encode(), nil
}

func productConn(l restList[storefrontapi.Product], after *string) *ProductConnection {
	c := &ProductConnection{Nodes: []*Product{}, Edges: []*ProductEdge{}, PageInfo: &PageInfo{HasNextPage: l.PageInfo.HasNextPage,
		HasPreviousPage: after != nil && *after != ""}}
	start := 0
	if after != nil {
		start, _ = strconv.Atoi(strings.TrimPrefix(decodeCursor(*after), "o:"))
	}
	for i, p := range l.Data {
		n := &Product{p: p}
		cur := cursorAt(start + i + 1)
		c.Nodes = append(c.Nodes, n)
		c.Edges = append(c.Edges, &ProductEdge{Cursor: cur, Node: n})
	}
	if len(c.Edges) > 0 {
		c.PageInfo.StartCursor, c.PageInfo.EndCursor = &c.Edges[0].Cursor, &c.Edges[len(c.Edges)-1].Cursor
	}
	return c
}

// ---------- queries ----------

func (r *Resolver) shop(ctx context.Context) (*Shop, error) {
	var s storefrontapi.Shop
	if _, err := r.get(ctx, "/shop", "", &s); err != nil {
		return nil, err
	}
	out := &Shop{Name: s.Name, PrimaryDomain: &Domain{Host: s.Domain, URL: s.URL}, CurrencyCode: s.Currency, CountryCode: optStr(s.Country),
		PrimaryLocale: s.PrimaryLocale, Locales: nonNil(s.Locales), ContactEmail: optStr(s.ContactEmail), Phone: optStr(s.Phone), Policies: []*ShopPolicy{}}
	for _, p := range s.Policies {
		out.Policies = append(out.Policies, &ShopPolicy{Kind: p.Kind, Title: p.Title, URL: p.URL})
	}
	return out, nil
}

// handleOrID: a handle, or a global id (looked up by id where the REST
// route takes handles: it accepts both).
func handleOrID(kind string, id, handle *string) (string, error) {
	switch {
	case handle != nil && *handle != "":
		return url.PathEscape(*handle), nil
	case id != nil:
		uid, ok := gql.IDOf(*id, kind)
		if !ok {
			return "", errs.Invalid("invalid_id", "Not a "+kind+" id.")
		}
		return uid.String(), nil
	}
	return "", errs.Invalid("id_or_handle", "Give id or handle.")
}

func (r *Resolver) product(ctx context.Context, id, handle *string) (*Product, error) {
	key, err := handleOrID("Product", id, handle)
	if err != nil {
		return nil, err
	}
	var p storefrontapi.Product
	found, err := r.get(ctx, productsPath+key, "", &p)
	if !found || err != nil {
		return nil, err
	}
	return &Product{p: p}, nil
}

func (r *Resolver) products(ctx context.Context, first *int, after *string, query *string, sortKey *ProductSortKeys, reverse *bool) (*ProductConnection, error) {
	extra := url.Values{}
	if query != nil && strings.TrimSpace(*query) != "" {
		return r.search(ctx, *query, first, after)
	}
	if sortKey != nil {
		desc := reverse != nil && *reverse
		dir := map[bool]string{false: "-asc", true: "-desc"}[desc]
		switch *sortKey {
		case ProductSortKeysTitle:
			extra.Set("sort", "title"+dir)
		case ProductSortKeysPrice:
			extra.Set("sort", "price"+dir)
		case ProductSortKeysCreatedAt:
			extra.Set("sort", "created"+dir)
		case ProductSortKeysBestSelling:
			extra.Set("sort", "best-selling")
		case ProductSortKeysRelevance: // the default order (search ranks by relevance)
		}
	}
	q, err := listQuery(first, after, extra)
	if err != nil {
		return nil, err
	}
	var l restList[storefrontapi.Product]
	if _, err := r.get(ctx, "/products"+q, "", &l); err != nil {
		return nil, err
	}
	return productConn(l, after), nil
}

func (r *Resolver) search(ctx context.Context, query string, first *int, after *string) (*ProductConnection, error) {
	q, err := listQuery(first, after, url.Values{"q": {query}})
	if err != nil {
		return nil, err
	}
	var l restList[storefrontapi.Product]
	if _, err := r.get(ctx, "/search"+q, "", &l); err != nil {
		return nil, err
	}
	return productConn(l, after), nil
}

func (r *Resolver) collection(ctx context.Context, id, handle *string) (*Collection, error) {
	key, err := handleOrID("Collection", id, handle)
	if err != nil {
		return nil, err
	}
	var c storefrontapi.Collection
	found, err := r.get(ctx, collectionsPath+key, "", &c)
	if !found || err != nil {
		return nil, err
	}
	return &Collection{c: c}, nil
}

func (r *Resolver) collections(ctx context.Context, first *int, after *string) (*CollectionConnection, error) {
	q, err := listQuery(first, after, nil)
	if err != nil {
		return nil, err
	}
	var l restList[storefrontapi.Collection]
	if _, err := r.get(ctx, "/collections"+q, "", &l); err != nil {
		return nil, err
	}
	start := 0
	if after != nil {
		start, _ = strconv.Atoi(strings.TrimPrefix(decodeCursor(*after), "o:"))
	}
	c := &CollectionConnection{Nodes: []*Collection{}, Edges: []*CollectionEdge{}, PageInfo: &PageInfo{HasNextPage: l.PageInfo.HasNextPage, HasPreviousPage: start > 0}}
	for i, col := range l.Data {
		n := &Collection{c: col}
		c.Nodes = append(c.Nodes, n)
		c.Edges = append(c.Edges, &CollectionEdge{Cursor: cursorAt(start + i + 1), Node: n})
	}
	if len(c.Edges) > 0 {
		c.PageInfo.StartCursor, c.PageInfo.EndCursor = &c.Edges[0].Cursor, &c.Edges[len(c.Edges)-1].Cursor
	}
	return c, nil
}

func (r *Resolver) collectionProducts(ctx context.Context, c *Collection, first *int, after *string) (*ProductConnection, error) {
	q, err := listQuery(first, after, nil)
	if err != nil {
		return nil, err
	}
	var l restList[storefrontapi.Product]
	if _, err := r.get(ctx, collectionsPath+url.PathEscape(c.c.Handle)+"/products"+q, "", &l); err != nil {
		return nil, err
	}
	return productConn(l, after), nil
}

func (r *Resolver) predictive(ctx context.Context, query string, limit *int) (*PredictiveSearchResult, error) {
	n := 10
	if limit != nil {
		n = min(max(*limit, 1), 25)
	}
	out := &PredictiveSearchResult{Products: []*Product{}, Collections: []*Collection{}, Pages: []*Page{}}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return out, nil
	}
	var l restList[storefrontapi.Product]
	if _, err := r.get(ctx, "/search?"+url.Values{"q": {query}, "first": {strconv.Itoa(n)}}.Encode(), "", &l); err != nil {
		return nil, err
	}
	for _, p := range l.Data {
		out.Products = append(out.Products, &Product{p: p})
	}
	var cols restList[storefrontapi.Collection]
	if _, err := r.get(ctx, "/collections?first=100", "", &cols); err != nil {
		return nil, err
	}
	for _, c := range cols.Data {
		if strings.Contains(strings.ToLower(c.Title), q) && len(out.Collections) < n {
			out.Collections = append(out.Collections, &Collection{c: c})
		}
	}
	var pages restList[storefrontapi.Page]
	if _, err := r.get(ctx, "/pages?first=100", "", &pages); err != nil {
		return nil, err
	}
	for _, p := range pages.Data {
		if strings.Contains(strings.ToLower(p.Title), q) && len(out.Pages) < n {
			out.Pages = append(out.Pages, &Page{p: p})
		}
	}
	return out, nil
}

func (r *Resolver) page(ctx context.Context, id, handle *string) (*Page, error) {
	key, err := handleOrID("Page", id, handle)
	if err != nil {
		return nil, err
	}
	var p storefrontapi.Page
	found, err := r.get(ctx, pagesPath+key, "", &p)
	if !found || err != nil {
		return nil, err
	}
	return &Page{p: p}, nil
}

func (r *Resolver) pages(ctx context.Context, first *int, after *string) (*PageConnection, error) {
	q, err := listQuery(first, after, nil)
	if err != nil {
		return nil, err
	}
	var l restList[storefrontapi.Page]
	if _, err := r.get(ctx, "/pages"+q, "", &l); err != nil {
		return nil, err
	}
	start := 0
	if after != nil {
		start, _ = strconv.Atoi(strings.TrimPrefix(decodeCursor(*after), "o:"))
	}
	c := &PageConnection{Nodes: []*Page{}, Edges: []*PageEdge{}, PageInfo: &PageInfo{HasNextPage: l.PageInfo.HasNextPage, HasPreviousPage: start > 0}}
	for i, p := range l.Data {
		n := &Page{p: p}
		c.Nodes = append(c.Nodes, n)
		c.Edges = append(c.Edges, &PageEdge{Cursor: cursorAt(start + i + 1), Node: n})
	}
	if len(c.Edges) > 0 {
		c.PageInfo.StartCursor, c.PageInfo.EndCursor = &c.Edges[0].Cursor, &c.Edges[len(c.Edges)-1].Cursor
	}
	return c, nil
}

type restMenuItem struct {
	Title string         `json:"title"`
	Type  string         `json:"type"`
	URL   string         `json:"url"`
	Href  string         `json:"href"`
	Items []restMenuItem `json:"items"`
}

func menuItems(items []restMenuItem) []*MenuItem {
	out := make([]*MenuItem, 0, len(items))
	for _, it := range items {
		out = append(out, &MenuItem{Title: it.Title, Type: it.Type, URL: optStr(firstOf(it.Href, it.URL)), Items: menuItems(it.Items)})
	}
	return out
}

func (r *Resolver) menu(ctx context.Context, handle string) (*Menu, error) {
	var m struct {
		Handle string         `json:"handle"`
		Title  string         `json:"title"`
		Items  []restMenuItem `json:"items"`
	}
	found, err := r.get(ctx, "/menus/"+url.PathEscape(handle), "", &m)
	if !found || err != nil {
		return nil, err
	}
	return &Menu{Handle: m.Handle, Title: m.Title, Items: menuItems(m.Items)}, nil
}

// ---------- carts ----------

func cartToken(id string) (string, bool) {
	tok, isGID := strings.CutPrefix(id, gql.GIDPrefix+"Cart/")
	if !isGID {
		tok = id
	}
	return tok, tok != "" && !strings.ContainsAny(tok, "/?#")
}

func (r *Resolver) cart(ctx context.Context, id string) (*Cart, error) {
	tok, ok := cartToken(id)
	if !ok {
		return nil, errs.Invalid("invalid_id", "Not a cart id.")
	}
	var c storefrontapi.Cart
	found, err := r.get(ctx, "/carts/"+tok, "", &c)
	if !found || err != nil {
		return nil, err
	}
	return &Cart{c: c}, nil
}

func attributes(m map[string]string) []*Attribute {
	out := make([]*Attribute, 0, len(m))
	for k, v := range m {
		out = append(out, &Attribute{Key: k, Value: optStr(v)})
	}
	return out
}

func attributeMap(in []*AttributeInput) map[string]string {
	out := map[string]string{}
	for _, a := range in {
		out[a.Key] = a.Value
	}
	return out
}

func cartCodes(c storefrontapi.Cart) []*CartDiscountCode {
	out := []*CartDiscountCode{}
	rejected := map[string]bool{}
	for _, code := range c.RejectedCodes {
		rejected[strings.ToUpper(code)] = true
	}
	seen := map[string]bool{}
	for _, code := range append(append([]string{}, c.DiscountCodes...), c.RejectedCodes...) {
		k := strings.ToUpper(code)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, &CartDiscountCode{Code: code, Applicable: !rejected[k]})
	}
	return out
}

func cartCost(c storefrontapi.Cart) *CartCost {
	out := &CartCost{SubtotalAmount: money(c.Subtotal), TotalAmount: money(c.Total), DiscountAmount: money(c.DiscountTotal)}
	if c.EstimatedTax.Amount != 0 {
		out.TotalTaxAmount = money(c.EstimatedTax)
	}
	return out
}

func cartWarnings(c storefrontapi.Cart) []*CartWarning {
	out := make([]*CartWarning, 0, len(c.Problems))
	for _, p := range c.Problems {
		msg := p.Title + ": " + strings.ReplaceAll(p.Code, "_", " ")
		target := gid("CartLine", p.Key)
		out = append(out, &CartWarning{Code: strings.ToUpper(p.Code), Message: msg, Target: &target})
	}
	return out
}

func lineCost(l storefrontapi.CartLine) *CartLineCost {
	return &CartLineCost{AmountPerQuantity: money(l.UnitPrice), CompareAtAmountPerQuantity: optMoney(l.CompareAtPrice),
		SubtotalAmount: money(l.OriginalTotal), TotalAmount: money(l.Total)}
}

func (r *Resolver) cartLines(_ context.Context, c *Cart, first *int, after *string) (*CartLineConnection, error) {
	items, cursors, info, err := pageOf(c.c.Lines, first, after)
	if err != nil {
		return nil, err
	}
	out := &CartLineConnection{PageInfo: info, Nodes: []*CartLine{}, Edges: []*CartLineEdge{}}
	for i, l := range items {
		n := &CartLine{l: l}
		out.Nodes = append(out.Nodes, n)
		out.Edges = append(out.Edges, &CartLineEdge{Cursor: cursors[i], Node: n})
	}
	return out, nil
}

// merchandise is the line's variant, read with its product (by handle).
func (r *Resolver) merchandise(ctx context.Context, l *CartLine) (*ProductVariant, error) {
	var p storefrontapi.Product
	found, err := r.get(ctx, productsPath+url.PathEscape(l.l.Handle), "", &p)
	if !found || err != nil {
		return nil, err
	}
	for _, v := range p.Variants {
		if v.ID == l.l.VariantID {
			return &ProductVariant{v: v, options: optionNames(p)}, nil
		}
	}
	return nil, nil
}

func lineInputs(lines []*CartLineInput) ([]map[string]any, []*UserError) {
	out := []map[string]any{}
	for i, l := range lines {
		vid, ok := gql.IDOf(l.MerchandiseID, "ProductVariant")
		if !ok {
			code := "INVALID"
			return nil, []*UserError{{Field: []string{"lines", strconv.Itoa(i), "merchandiseId"}, Code: &code, Message: "Not a product variant id."}}
		}
		q := 1
		if l.Quantity != nil {
			q = *l.Quantity
		}
		m := map[string]any{"variant_id": vid, "quantity": q}
		if len(l.Attributes) > 0 {
			m["properties"] = attributeMap(l.Attributes)
		}
		out = append(out, m)
	}
	return out, nil
}

func cartPayload(c *storefrontapi.Cart, ue []*UserError, err error) (*CartPayload, error) {
	if err != nil {
		return nil, err
	}
	if ue != nil {
		return &CartPayload{UserErrors: ue}, nil
	}
	return &CartPayload{Cart: &Cart{c: *c}, UserErrors: []*UserError{}}, nil
}

func (r *Resolver) cartCreate(ctx context.Context, in *CartInput, buyer *string) (*CartPayload, error) {
	body := map[string]any{}
	token := ""
	if buyer != nil {
		token = *buyer
	}
	if in != nil {
		lines, ue := lineInputs(in.Lines)
		if ue != nil {
			return &CartPayload{UserErrors: ue}, nil
		}
		body["lines"] = lines
		if in.Note != nil {
			body["note"] = *in.Note
		}
		if in.Attributes != nil {
			body["attributes"] = attributeMap(in.Attributes)
		}
		if in.DiscountCodes != nil {
			body["discount_codes"] = in.DiscountCodes
		}
	}
	var c storefrontapi.Cart
	ue, err := r.change(ctx, http.MethodPost, "/carts", body, token, &c)
	return cartPayload(&c, ue, err)
}

func (r *Resolver) cartLinesAdd(ctx context.Context, cartID string, lines []*CartLineInput) (*CartPayload, error) {
	tok, ok := cartToken(cartID)
	if !ok {
		return nil, errs.Invalid("invalid_id", "Not a cart id.")
	}
	in, ue := lineInputs(lines)
	if ue != nil {
		return &CartPayload{UserErrors: ue}, nil
	}
	var c storefrontapi.Cart
	ue, err := r.change(ctx, http.MethodPost, "/carts/"+tok+"/lines", map[string]any{"lines": in}, "", &c)
	return cartPayload(&c, ue, err)
}

func lineKey(id string) string {
	k, _ := strings.CutPrefix(id, gql.GIDPrefix+"CartLine/")
	return k
}

func (r *Resolver) cartLinesUpdate(ctx context.Context, cartID string, lines []*CartLineUpdateInput) (*CartPayload, error) {
	tok, ok := cartToken(cartID)
	if !ok {
		return nil, errs.Invalid("invalid_id", "Not a cart id.")
	}
	in := []map[string]any{}
	for _, l := range lines {
		in = append(in, map[string]any{"key": lineKey(l.ID), "quantity": l.Quantity})
	}
	var c storefrontapi.Cart
	ue, err := r.change(ctx, http.MethodPut, "/carts/"+tok+"/lines", map[string]any{"lines": in}, "", &c)
	return cartPayload(&c, ue, err)
}

func (r *Resolver) cartLinesRemove(ctx context.Context, cartID string, ids []string) (*CartPayload, error) {
	tok, ok := cartToken(cartID)
	if !ok {
		return nil, errs.Invalid("invalid_id", "Not a cart id.")
	}
	in := []map[string]any{}
	for _, id := range ids {
		in = append(in, map[string]any{"key": lineKey(id), "quantity": 0})
	}
	var c storefrontapi.Cart
	ue, err := r.change(ctx, http.MethodPut, "/carts/"+tok+"/lines", map[string]any{"lines": in}, "", &c)
	return cartPayload(&c, ue, err)
}

func (r *Resolver) cartUpdate(ctx context.Context, cartID string, body map[string]any) (*CartPayload, error) {
	tok, ok := cartToken(cartID)
	if !ok {
		return nil, errs.Invalid("invalid_id", "Not a cart id.")
	}
	var c storefrontapi.Cart
	ue, err := r.change(ctx, http.MethodPut, "/carts/"+tok, body, "", &c)
	return cartPayload(&c, ue, err)
}

// ---------- customers ----------

type tokenResp struct {
	AccessToken         string `json:"access_token"`
	ExpiresAt           string `json:"expires_at"`
	ActivationEmailSent bool   `json:"activation_email_sent"`
}

func (t tokenResp) token() *CustomerAccessToken {
	if t.AccessToken == "" {
		return nil
	}
	exp, _ := parseTime(t.ExpiresAt)
	return &CustomerAccessToken{AccessToken: t.AccessToken, ExpiresAt: exp}
}

func (r *Resolver) tokenCreate(ctx context.Context, in CustomerAccessTokenCreateInput) (*CustomerAccessTokenCreatePayload, error) {
	var t tokenResp
	ue, err := r.change(ctx, http.MethodPost, "/customer/token", map[string]any{"email": in.Email, "password": in.Password}, "", &t)
	if err != nil || ue != nil {
		return &CustomerAccessTokenCreatePayload{UserErrors: ue}, err
	}
	return &CustomerAccessTokenCreatePayload{CustomerAccessToken: t.token(), UserErrors: []*UserError{}}, nil
}

func (r *Resolver) tokenDelete(ctx context.Context, token string) (*CustomerAccessTokenDeletePayload, error) {
	ue, err := r.change(ctx, http.MethodDelete, "/customer/token", nil, token, nil)
	if err != nil || ue != nil {
		return &CustomerAccessTokenDeletePayload{UserErrors: ue}, err
	}
	return &CustomerAccessTokenDeletePayload{DeletedAccessToken: &token, UserErrors: []*UserError{}}, nil
}

func (r *Resolver) customerCreate(ctx context.Context, in CustomerCreateInput) (*CustomerCreatePayload, error) {
	body := map[string]any{"email": in.Email, "password": in.Password}
	if in.FirstName != nil {
		body["first_name"] = *in.FirstName
	}
	if in.LastName != nil {
		body["last_name"] = *in.LastName
	}
	if in.AcceptsMarketing != nil {
		body["accepts_marketing"] = *in.AcceptsMarketing
	}
	var t tokenResp
	ue, err := r.change(ctx, http.MethodPost, "/customer", body, "", &t)
	if err != nil || ue != nil {
		return &CustomerCreatePayload{UserErrors: ue}, err
	}
	return &CustomerCreatePayload{CustomerAccessToken: t.token(), ActivationEmailSent: t.ActivationEmailSent, UserErrors: []*UserError{}}, nil
}

func (r *Resolver) customer(ctx context.Context, token string) (*Customer, error) {
	var p map[string]any
	found, err := r.get(ctx, "/customer", token, &p)
	if !found || err != nil {
		return nil, err
	}
	return &Customer{token: token, p: p}, nil
}

func (c *Customer) displayName() string {
	if n := strings.TrimSpace(str(c.p["first_name"]) + " " + str(c.p["last_name"])); n != "" {
		return n
	}
	return firstOf(str(c.p["email"]), str(c.p["phone"]), "Customer")
}

func (c *Customer) addresses() []*MailingAddress {
	list, _ := c.p["addresses"].([]any)
	out := make([]*MailingAddress, 0, len(list))
	for _, a := range list {
		m, _ := a.(map[string]any)
		out = append(out, &MailingAddress{FirstName: optStr(str(m["first_name"])), LastName: optStr(str(m["last_name"])), Company: optStr(str(m["company"])),
			Address1: optStr(str(m["address1"])), Address2: optStr(str(m["address2"])), City: optStr(str(m["city"])),
			ProvinceCode: optStr(str(m["province_code"])), Zip: optStr(str(m["zip"])), CountryCode: optStr(str(m["country_code"])), Phone: optStr(str(m["phone"]))})
	}
	return out
}

func (r *Resolver) customerOrders(ctx context.Context, c *Customer, first *int, after *string) (*OrderConnection, error) {
	var l struct {
		Data []struct {
			ID                uuid.UUID `json:"id"`
			Name              string    `json:"name"`
			ProcessedAt       string    `json:"processed_at"`
			Currency          string    `json:"currency"`
			Total             string    `json:"total"`
			FinancialStatus   string    `json:"financial_status"`
			FulfillmentStatus string    `json:"fulfillment_status"`
			Cancelled         bool      `json:"cancelled"`
			StatusURL         string    `json:"status_url"`
		} `json:"data"`
	}
	if _, err := r.get(ctx, "/customer/orders", c.token, &l); err != nil {
		return nil, err
	}
	items, cursors, info, err := pageOf(l.Data, first, after)
	if err != nil {
		return nil, err
	}
	out := &OrderConnection{PageInfo: info, Nodes: []*Order{}, Edges: []*OrderEdge{}}
	for i, o := range items {
		at, _ := parseTime(o.ProcessedAt)
		n := &Order{ID: gid("Order", o.ID.String()), Name: o.Name, ProcessedAt: at, TotalPrice: &MoneyV2{Amount: o.Total, CurrencyCode: o.Currency},
			FinancialStatus: o.FinancialStatus, FulfillmentStatus: o.FulfillmentStatus, Canceled: o.Cancelled, StatusURL: o.StatusURL}
		out.Nodes = append(out.Nodes, n)
		out.Edges = append(out.Edges, &OrderEdge{Cursor: cursors[i], Node: n})
	}
	return out, nil
}

// moneyDecimal formats minor units in the currency's decimals.
func moneyDecimal(minor int64, cur string) string {
	return pmoney.Money{Amount: minor, Currency: pmoney.Currency(cur)}.Decimal()
}

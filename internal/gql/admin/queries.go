package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/vikstrous/dataloadgen"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/gql"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

type dbTx = db.TenantTx

func badID(kind string) error {
	return errs.Invalid("invalid_id", "Not a "+kind+" id: use gid://sooquna/"+kind+"/{id}.")
}

// ---------- shop ----------

func (r *Resolver) shop(ctx context.Context) (*Shop, error) {
	status, body, err := r.REST(ctx, http.MethodGet, "/shop", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errs.Forbidden("access_denied", "Can't read the shop.")
	}
	var s struct {
		ID       uuid.UUID `json:"id"`
		Name     string    `json:"name"`
		Email    string    `json:"email"`
		Handle   string    `json:"handle"`
		Domain   string    `json:"domain"`
		Country  string    `json:"country"`
		Currency string    `json:"currency"`
		Timezone string    `json:"timezone"`
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return nil, err
	}
	return &Shop{ID: gid("Shop", s.ID), Name: s.Name, Email: strPtr(s.Email), CurrencyCode: s.Currency, CountryCode: strPtr(s.Country),
		IanaTimezone: strPtr(s.Timezone), Handle: s.Handle, PrimaryDomain: &Domain{Host: s.Domain, URL: "https://" + s.Domain}}, nil
}

// ---------- nodes ----------

func (r *Resolver) node(ctx context.Context, id string) (Node, error) {
	kind, uid, ok := parseGID(id)
	if !ok || kind == "" {
		return nil, errs.Invalid("invalid_id", "Not a global id (gid://sooquna/{Type}/{id}).")
	}
	l := ld(ctx)
	switch kind {
	case "Product":
		return asNode(one(ctx, l.product, uid))
	case "ProductVariant":
		return asNode(one(ctx, l.variant, uid))
	case "Collection":
		return asNode(one(ctx, l.collection, uid))
	case "Customer":
		return asNode(one(ctx, l.customer, uid))
	case "Order":
		return asNode(one(ctx, l.order, uid))
	case "Location":
		return asNode(one(ctx, l.location, uid))
	case "InventoryItem":
		return asNode(one(ctx, l.item, uid))
	case "Media":
		return asNode(one(ctx, l.media, uid))
	case "WebhookSubscription":
		return asNode(r.webhookByID(ctx, uid))
	case "BulkOperation":
		return asNode(r.bulkOperation(ctx, id))
	}
	return nil, nil
}

// asNode keeps a nil object a nil interface.
func asNode[T Node](v T, err error) (Node, error) {
	if err != nil {
		return nil, err
	}
	if any(v) == nil || isNilPtr(v) {
		return nil, nil
	}
	return v, nil
}

func isNilPtr(v any) bool {
	switch t := v.(type) {
	case *Product:
		return t == nil
	case *ProductVariant:
		return t == nil
	case *Collection:
		return t == nil
	case *Customer:
		return t == nil
	case *Order:
		return t == nil
	case *Location:
		return t == nil
	case *InventoryItem:
		return t == nil
	case *Media:
		return t == nil
	case *WebhookSubscription:
		return t == nil
	case *BulkOperation:
		return t == nil
	}
	return false
}

func (r *Resolver) nodes(ctx context.Context, ids []string) ([]Node, error) {
	if len(ids) > gql.MaxPage {
		return nil, errs.Invalid("too_many_ids", "Ask for up to 250 ids.")
	}
	out := make([]Node, len(ids))
	for i, id := range ids {
		n, err := r.node(ctx, id)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

// ---------- products ----------

func (r *Resolver) productByID(ctx context.Context, id string) (*Product, error) {
	uid, ok := gql.IDOf(id, "Product")
	if !ok {
		return nil, badID("Product")
	}
	return one(ctx, ld(ctx).product, uid)
}

func (r *Resolver) productByHandle(ctx context.Context, handle string) (*Product, error) {
	var id uuid.UUID
	err := r.read(ctx, authz.ProductsView, func(tx dbTx) error {
		return tx.QueryRow(ctx, `SELECT id FROM products WHERE handle = $1 AND deleted_at IS NULL`, handle).Scan(&id)
	})
	if noRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return one(ctx, ld(ctx).product, id)
}

func noRows(err error) bool {
	return err != nil && strings.Contains(err.Error(), pgx.ErrNoRows.Error())
}

func (r *Resolver) products(ctx context.Context, first *int, after *string, last *int, before *string, query *string, sortKey *ProductSortKeys,
	reverse *bool) (*ProductConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	q := &listQuery[*Product]{perm: authz.ProductsView, sql: `SELECT ` + productCols + ` FROM products p WHERE p.deleted_at IS NULL`,
		idExpr: "p.id", reverse: reverse != nil && *reverse, scan: scanProduct, id: func(p *Product) uuid.UUID { return p.UUID }}
	switch deref((*string)(sortKey)) {
	case string(ProductSortKeysTitle):
		q.sort, q.key = "p.title", func(p *Product) string { return p.Title }
	case string(ProductSortKeysCreatedAt):
		q.sortType = "timestamptz"
		q.sort, q.key = "p.created_at", func(p *Product) string { return timeKey(p.CreatedAt) }
	case string(ProductSortKeysUpdatedAt):
		q.sortType = "timestamptz"
		q.sort, q.key = "p.updated_at", func(p *Product) string { return timeKey(p.UpdatedAt) }
	default:
		q.sort = "p.id"
	}
	if query != nil {
		keyed, free := terms(*query)
		for k, vals := range keyed {
			for _, v := range vals {
				switch k {
				case "title":
					q.conds = append(q.conds, "p.title ILIKE "+q.arg(likeEscape(v)))
				case "handle":
					q.conds = append(q.conds, "p.handle = "+q.arg(v))
				case "vendor":
					q.conds = append(q.conds, "lower(p.vendor) = lower("+q.arg(v)+")")
				case "product_type":
					q.conds = append(q.conds, "lower(p.product_type) = lower("+q.arg(v)+")")
				case "status":
					q.conds = append(q.conds, "p.status::text = "+q.arg(strings.ToLower(v)))
				case "tag":
					q.conds = append(q.conds, "EXISTS (SELECT 1 FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id AND lower(t.tag) = lower("+q.arg(v)+"))")
				case "id":
					if id, ok := gql.IDOf(v, "Product"); ok {
						q.conds = append(q.conds, "p.id = "+q.arg(id))
					}
				case "updated_at":
					if c := timeCond("p.updated_at", v, q.arg); c != "" {
						q.conds = append(q.conds, c)
					}
				}
			}
		}
		for _, w := range free {
			q.conds = append(q.conds, "p.title ILIKE "+q.arg(likeEscape(w)))
		}
	}
	items, cursors, info, err := runList(ctx, r, q, pg)
	if err != nil {
		return nil, err
	}
	prime(ld(ctx).product, items, func(p *Product) uuid.UUID { return p.UUID })
	return productConn(items, cursors, info), nil
}

// timeCond reads ">2026-01-01", "<=…" or a date.
func timeCond(col, v string, arg func(any) string) string {
	op := "="
	for _, o := range []string{">=", "<=", ">", "<"} {
		if strings.HasPrefix(v, o) {
			op, v = o, strings.TrimPrefix(v, o)
			break
		}
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		if t, err = time.Parse("2006-01-02", v); err != nil {
			return ""
		}
	}
	if op == "=" {
		op = ">="
	}
	return col + " " + op + " " + arg(t)
}

// prime puts listed objects in their loader (relations then load once).
func prime[V any](l *dataloadgen.Loader[uuid.UUID, *V], items []*V, id func(*V) uuid.UUID) {
	for _, it := range items {
		l.Prime(id(it), it)
	}
}

func (r *Resolver) variantByID(ctx context.Context, id string) (*ProductVariant, error) {
	uid, ok := gql.IDOf(id, "ProductVariant")
	if !ok {
		return nil, badID("ProductVariant")
	}
	return one(ctx, ld(ctx).variant, uid)
}

func (r *Resolver) variants(ctx context.Context, first *int, after *string, last *int, before *string, query *string) (*ProductVariantConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	q := &listQuery[*ProductVariant]{perm: authz.ProductsView, sql: `SELECT ` + variantCols + ` FROM variants v JOIN products p ON p.store_id = v.store_id
		AND p.id = v.product_id WHERE p.deleted_at IS NULL`, sort: "v.id", idExpr: "v.id", scan: scanVariant(current(ctx).Currency),
		id: func(v *ProductVariant) uuid.UUID { return v.UUID }}
	if query != nil {
		keyed, free := terms(*query)
		for k, vals := range keyed {
			for _, v := range vals {
				switch k {
				case "sku":
					q.conds = append(q.conds, "v.sku = "+q.arg(v))
				case "barcode":
					q.conds = append(q.conds, "v.barcode = "+q.arg(v))
				case "product_id":
					if id, ok := gql.IDOf(v, "Product"); ok {
						q.conds = append(q.conds, "v.product_id = "+q.arg(id))
					}
				}
			}
		}
		for _, w := range free {
			a := q.arg(likeEscape(w))
			q.conds = append(q.conds, "(p.title ILIKE "+a+" OR v.title ILIKE "+a+" OR v.sku ILIKE "+a+")")
		}
	}
	items, cursors, info, err := runList(ctx, r, q, pg)
	if err != nil {
		return nil, err
	}
	prime(ld(ctx).variant, items, func(v *ProductVariant) uuid.UUID { return v.UUID })
	return variantConn(items, cursors, info), nil
}

// ---------- collections ----------

func (r *Resolver) collectionByID(ctx context.Context, id string) (*Collection, error) {
	uid, ok := gql.IDOf(id, "Collection")
	if !ok {
		return nil, badID("Collection")
	}
	return one(ctx, ld(ctx).collection, uid)
}

func (r *Resolver) collectionByHandle(ctx context.Context, handle string) (*Collection, error) {
	var id uuid.UUID
	err := r.read(ctx, authz.ProductsView, func(tx dbTx) error {
		return tx.QueryRow(ctx, `SELECT id FROM collections WHERE handle = $1`, handle).Scan(&id)
	})
	if noRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return one(ctx, ld(ctx).collection, id)
}

func (r *Resolver) collections(ctx context.Context, first *int, after *string, last *int, before *string, query *string, sortKey *CollectionSortKeys,
	reverse *bool) (*CollectionConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	q := &listQuery[*Collection]{perm: authz.ProductsView, sql: `SELECT ` + collectionCols + ` FROM collections c WHERE true`, idExpr: "c.id",
		reverse: reverse != nil && *reverse, scan: scanCollection, id: func(c *Collection) uuid.UUID { return c.UUID }}
	switch deref((*string)(sortKey)) {
	case string(CollectionSortKeysTitle):
		q.sort, q.key = "c.title", func(c *Collection) string { return c.Title }
	case string(CollectionSortKeysUpdatedAt):
		q.sortType = "timestamptz"
		q.sort, q.key = "c.updated_at", func(c *Collection) string { return timeKey(c.UpdatedAt) }
	default:
		q.sort = "c.id"
	}
	if query != nil {
		keyed, free := terms(*query)
		for k, vals := range keyed {
			for _, v := range vals {
				switch k {
				case "title":
					q.conds = append(q.conds, "c.title ILIKE "+q.arg(likeEscape(v)))
				case "handle":
					q.conds = append(q.conds, "c.handle = "+q.arg(v))
				case "kind", "collection_type":
					q.conds = append(q.conds, "c.kind::text = "+q.arg(strings.ToLower(v)))
				}
			}
		}
		for _, w := range free {
			q.conds = append(q.conds, "c.title ILIKE "+q.arg(likeEscape(w)))
		}
	}
	items, cursors, info, err := runList(ctx, r, q, pg)
	if err != nil {
		return nil, err
	}
	prime(ld(ctx).collection, items, func(c *Collection) uuid.UUID { return c.UUID })
	return collectionConn(items, cursors, info), nil
}

// childPage is one parent's page of a paged relation (a collection's
// products, a customer's orders), loaded for many parents in one query.
type childPage struct {
	parent  uuid.UUID
	limit   int
	cursor  string // the page's cursor (encoded)
	back    bool
	sort    string
	reverse bool
}

type pageResult[T any] struct {
	items   []T
	cursors []string
	info    gql.PageInfo
}

func keyOf(parent uuid.UUID, p gql.Page, sort string, reverse bool) childPage {
	k := childPage{parent: parent, limit: p.Limit, back: p.Backward, sort: sort, reverse: reverse}
	if p.Cursor != nil {
		k.cursor = p.Cursor.Encode()
	}
	return k
}

func (k childPage) page() gql.Page {
	p := gql.Page{Limit: k.limit, Backward: k.back}
	if k.cursor != "" {
		p.Cursor, _ = gql.DecodeCursor(k.cursor)
	}
	return p
}

// childSpec describes a paged relation's query.
type childSpec[T any] struct {
	perm      authz.Permission
	cols      string // the objects' columns
	from      string // FROM … WHERE … (a condition may follow with AND)
	parentCol string
	sortExpr  string
	sortType  string
	idExpr    string
	scan      func(pgx.CollectableRow) (T, error)
	id        func(T) uuid.UUID
	key       func(T) string
}

// groupedPages loads many parents' pages: one query per distinct page
// request, each parent's rows numbered by the sort and cut at the page.
func groupedPages[T any](ctx context.Context, r *Resolver, keys []childPage, spec func(k childPage, arg func(any) string) childSpec[T]) (map[childPage]pageResult[T], error) {
	out := map[childPage]pageResult[T]{}
	groups := map[childPage][]uuid.UUID{}
	for _, k := range keys {
		g := k
		g.parent = uuid.Nil
		groups[g] = append(groups[g], k.parent)
	}
	for g, parents := range groups {
		p := g.page()
		var args []any
		arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
		sp := spec(g, arg)
		desc := g.reverse != p.Backward
		dir, op := "ASC", ">"
		if desc {
			dir, op = "DESC", "<"
		}
		where := " AND " + sp.parentCol + " = ANY(" + arg(parents) + ")"
		if p.Cursor != nil {
			if sp.sortExpr == sp.idExpr {
				where += " AND " + sp.idExpr + " " + op + " " + arg(p.Cursor.ID)
			} else {
				where += " AND (" + sp.sortExpr + ", " + sp.idExpr + ") " + op + " (" + arg(p.Cursor.Key) + "::" + sp.sortType + ", " + arg(p.Cursor.ID) + ")"
			}
		}
		sql := `SELECT * FROM (SELECT ` + sp.cols + `, ` + sp.parentCol + ` AS gp_parent,
			row_number() OVER (PARTITION BY ` + sp.parentCol + ` ORDER BY ` + sp.sortExpr + ` ` + dir + `, ` + sp.idExpr + ` ` + dir + `) AS gp_rn
			` + sp.from + where + `) w WHERE w.gp_rn <= ` + strconv.Itoa(p.Limit+1) + ` ORDER BY w.gp_parent, w.gp_rn`
		byParent := map[uuid.UUID][]T{}
		err := r.read(ctx, sp.perm, func(tx dbTx) error {
			rows, err := tx.Query(ctx, sql, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var parent uuid.UUID
				var rn int64
				v, err := sp.scan(extraRow{rows, []any{&parent, &rn}})
				if err != nil {
					return err
				}
				byParent[parent] = append(byParent[parent], v)
			}
			return rows.Err()
		})
		if err != nil {
			return nil, err
		}
		for _, parent := range parents {
			items, cursors, info := gql.Finish(byParent[parent], p, sp.id, sp.key)
			k := g
			k.parent = parent
			out[k] = pageResult[T]{items: nonNilSlice(items), cursors: cursors, info: info}
		}
	}
	return out, nil
}

// extraRow scans a row's object columns, then extra columns.
type extraRow struct {
	pgx.CollectableRow
	extra []any
}

func (e extraRow) Scan(dest ...any) error { return e.CollectableRow.Scan(append(dest, e.extra...)...) }

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (r *Resolver) collectionProducts(ctx context.Context, c *Collection, first *int, after *string, last *int, before *string) (*ProductConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	res, err := ld(ctx).collectionPage(r).Load(ctx, keyOf(c.UUID, pg, "position", false))
	if err != nil {
		return nil, err
	}
	return productConn(res.items, res.cursors, res.info), nil
}

type positioned struct {
	*Product
	pos int
}

func (l *loaders) collectionPage(r *Resolver) *dataloadgen.Loader[childPage, pageResult[*Product]] {
	l.lazyMu.Lock()
	defer l.lazyMu.Unlock()
	if l.collPages == nil {
		l.collPages = dataloadgen.NewMappedLoader(func(ctx context.Context, keys []childPage) (map[childPage]pageResult[*Product], error) {
			res, err := groupedPages(ctx, r, keys, func(k childPage, arg func(any) string) childSpec[positioned] {
				return childSpec[positioned]{perm: authz.ProductsView, cols: productCols + `, cp.position`,
					from:      `FROM collection_products cp JOIN products p ON p.store_id = cp.store_id AND p.id = cp.product_id WHERE p.deleted_at IS NULL`,
					parentCol: "cp.collection_id", sortExpr: "cp.position", sortType: "int", idExpr: "p.id",
					scan: func(row pgx.CollectableRow) (positioned, error) {
						var p Product
						var pos int
						err := row.Scan(&p.UUID, &p.Title, &p.Handle, &p.DescriptionHTML, &p.Vendor, &p.ProductType, &p.status, &p.PublishedAt, &p.CreatedAt,
							&p.UpdatedAt, &p.seoTitle, &p.seoDescription, &p.Tags, &pos)
						return positioned{&p, pos}, err
					},
					id: func(p positioned) uuid.UUID { return p.UUID }, key: func(p positioned) string { return strconv.Itoa(p.pos) }}
			})
			out := map[childPage]pageResult[*Product]{}
			for k, v := range res {
				items := make([]*Product, len(v.items))
				for i, it := range v.items {
					items[i] = it.Product
				}
				out[k] = pageResult[*Product]{items: items, cursors: v.cursors, info: v.info}
			}
			return out, err
		}, dataloadgen.WithWait(wait))
	}
	return l.collPages
}

func (l *loaders) customerOrderPage(r *Resolver) *dataloadgen.Loader[childPage, pageResult[*Order]] {
	l.lazyMu.Lock()
	defer l.lazyMu.Unlock()
	if l.custOrders == nil {
		l.custOrders = dataloadgen.NewMappedLoader(func(ctx context.Context, keys []childPage) (map[childPage]pageResult[*Order], error) {
			scan := r.scanOrder(ctx, authz.CanSeePII(ctx))
			return groupedPages(ctx, r, keys, func(k childPage, arg func(any) string) childSpec[*Order] {
				sp := childSpec[*Order]{perm: authz.OrdersView, cols: orderCols, from: `FROM orders o WHERE ` + orderScope(ctx, arg),
					parentCol: "o.customer_id", sortExpr: k.sort, sortType: "timestamptz", idExpr: "o.id", scan: scan,
					id: func(o *Order) uuid.UUID { return o.UUID }}
				switch k.sort {
				case "o.created_at":
					sp.key = func(o *Order) string { return timeKey(o.CreatedAt) }
				case "o.updated_at":
					sp.key = func(o *Order) string { return timeKey(o.UpdatedAt) }
				case "o.id":
					sp.sortExpr = "o.id"
				default:
					sp.key = func(o *Order) string { return timeKey(o.ProcessedAt) }
				}
				return sp
			})
		}, dataloadgen.WithWait(wait))
	}
	return l.custOrders
}

func (r *Resolver) customerOrders(ctx context.Context, c *Customer, first *int, after *string, last *int, before *string, sortKey *OrderSortKeys,
	reverse *bool) (*OrderConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	sort := orderSort(sortKey)
	res, err := ld(ctx).customerOrderPage(r).Load(ctx, keyOf(c.UUID, pg, sort, reverse != nil && *reverse))
	if err != nil {
		return nil, err
	}
	return orderConn(res.items, res.cursors, res.info), nil
}

func orderSort(k *OrderSortKeys) string {
	switch deref((*string)(k)) {
	case string(OrderSortKeysCreatedAt):
		return "o.created_at"
	case string(OrderSortKeysUpdatedAt):
		return "o.updated_at"
	case string(OrderSortKeysID):
		return "o.id"
	}
	return "o.processed_at"
}

// ---------- customers ----------

func (r *Resolver) customerByID(ctx context.Context, id string) (*Customer, error) {
	uid, ok := gql.IDOf(id, "Customer")
	if !ok {
		return nil, badID("Customer")
	}
	return one(ctx, ld(ctx).customer, uid)
}

func (r *Resolver) customers(ctx context.Context, first *int, after *string, last *int, before *string, query *string, sortKey *CustomerSortKeys,
	reverse *bool) (*CustomerConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	q := &listQuery[*Customer]{perm: authz.CustomersView, sql: `SELECT ` + customerCols + ` FROM customers c WHERE c.deleted_at IS NULL AND c.merged_into_id IS NULL`,
		idExpr: "c.id", reverse: reverse != nil && *reverse, scan: scanCustomer(authz.CanSeePII(ctx), current(ctx).Currency),
		id: func(c *Customer) uuid.UUID { return c.UUID }}
	switch deref((*string)(sortKey)) {
	case string(CustomerSortKeysName):
		q.sort = "lower(c.first_name || ' ' || c.last_name)"
		q.key = func(c *Customer) string { return strings.ToLower(deref(c.FirstName) + " " + deref(c.LastName)) }
	case string(CustomerSortKeysCreatedAt):
		q.sortType = "timestamptz"
		q.sort, q.key = "c.created_at", func(c *Customer) string { return timeKey(c.CreatedAt) }
	case string(CustomerSortKeysUpdatedAt):
		q.sortType = "timestamptz"
		q.sort, q.key = "c.updated_at", func(c *Customer) string { return timeKey(c.UpdatedAt) }
	default:
		q.sort = "c.id"
	}
	if query != nil {
		keyed, free := terms(*query)
		for k, vals := range keyed {
			for _, v := range vals {
				switch k {
				case "email":
					q.conds = append(q.conds, "lower(c.email) = lower("+q.arg(v)+")")
				case "phone":
					q.conds = append(q.conds, "c.phone = "+q.arg(v))
				case "state":
					q.conds = append(q.conds, "c.state::text = "+q.arg(strings.ToLower(v)))
				case "tag":
					q.conds = append(q.conds, "EXISTS (SELECT 1 FROM customer_tags t WHERE t.store_id = c.store_id AND t.customer_id = c.id AND lower(t.tag) = lower("+q.arg(v)+"))")
				case "updated_at":
					if cond := timeCond("c.updated_at", v, q.arg); cond != "" {
						q.conds = append(q.conds, cond)
					}
				}
			}
		}
		for _, w := range free {
			a := q.arg(likeEscape(w))
			q.conds = append(q.conds, "(c.first_name || ' ' || c.last_name ILIKE "+a+" OR c.email ILIKE "+a+")")
		}
	}
	items, cursors, info, err := runList(ctx, r, q, pg)
	if err != nil {
		return nil, err
	}
	prime(ld(ctx).customer, items, func(c *Customer) uuid.UUID { return c.UUID })
	return customerConn(items, cursors, info), nil
}

// ---------- orders ----------

func (r *Resolver) orderByID(ctx context.Context, id string) (*Order, error) {
	uid, ok := gql.IDOf(id, "Order")
	if !ok {
		return nil, badID("Order")
	}
	return one(ctx, ld(ctx).order, uid)
}

func (r *Resolver) orders(ctx context.Context, first *int, after *string, last *int, before *string, query *string, sortKey *OrderSortKeys,
	reverse *bool) (*OrderConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	q := &listQuery[*Order]{perm: authz.OrdersView, idExpr: "o.id", reverse: reverse != nil && *reverse, scan: r.scanOrder(ctx, authz.CanSeePII(ctx)),
		id: func(o *Order) uuid.UUID { return o.UUID }}
	q.sql = `SELECT ` + orderCols + ` FROM orders o WHERE ` + orderScope(ctx, q.arg)
	q.sort = orderSort(sortKey)
	if q.sort != "o.id" {
		q.sortType = "timestamptz"
	}
	switch q.sort {
	case "o.created_at":
		q.key = func(o *Order) string { return timeKey(o.CreatedAt) }
	case "o.updated_at":
		q.key = func(o *Order) string { return timeKey(o.UpdatedAt) }
	case "o.processed_at":
		q.key = func(o *Order) string { return timeKey(o.ProcessedAt) }
	}
	if query != nil {
		keyed, free := terms(*query)
		for k, vals := range keyed {
			for _, v := range vals {
				switch k {
				case "name":
					q.conds = append(q.conds, "o.name = "+q.arg(v))
				case "email":
					q.conds = append(q.conds, "lower(o.email) = lower("+q.arg(v)+")")
				case "financial_status":
					q.conds = append(q.conds, "o.financial_status::text = "+q.arg(strings.ToLower(v)))
				case "fulfillment_status":
					q.conds = append(q.conds, "o.fulfillment_status::text = "+q.arg(strings.ToLower(v)))
				case "state", "status":
					q.conds = append(q.conds, "o.state::text = "+q.arg(strings.ToLower(v)))
				case "tag":
					q.conds = append(q.conds, "EXISTS (SELECT 1 FROM order_tags t WHERE t.store_id = o.store_id AND t.order_id = o.id AND lower(t.tag) = lower("+q.arg(v)+"))")
				case "customer_id":
					if id, ok := gql.IDOf(v, "Customer"); ok {
						q.conds = append(q.conds, "o.customer_id = "+q.arg(id))
					}
				case "created_at", "processed_at", "updated_at":
					if c := timeCond("o."+k, v, q.arg); c != "" {
						q.conds = append(q.conds, c)
					}
				}
			}
		}
		for _, w := range free {
			if n, err := strconv.ParseInt(strings.TrimPrefix(w, "#"), 10, 64); err == nil {
				q.conds = append(q.conds, "o.number = "+q.arg(n))
			} else {
				q.conds = append(q.conds, "o.email ILIKE "+q.arg(likeEscape(w)))
			}
		}
	}
	items, cursors, info, err := runList(ctx, r, q, pg)
	if err != nil {
		return nil, err
	}
	prime(ld(ctx).order, items, func(o *Order) uuid.UUID { return o.UUID })
	return orderConn(items, cursors, info), nil
}

// ---------- locations ----------

func (r *Resolver) locationByID(ctx context.Context, id string) (*Location, error) {
	uid, ok := gql.IDOf(id, "Location")
	if !ok {
		return nil, badID("Location")
	}
	return one(ctx, ld(ctx).location, uid)
}

func (r *Resolver) locations(ctx context.Context, first *int, after *string, last *int, before *string) (*LocationConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	q := &listQuery[*Location]{perm: authz.InventoryView, sql: `SELECT id, name, is_active, fulfils_online_orders, address, phone FROM locations l WHERE true`,
		sort: "l.id", idExpr: "l.id", scan: scanLocation, id: func(l *Location) uuid.UUID { return idOfGID(l.ID) }}
	items, cursors, info, err := runList(ctx, r, q, pg)
	if err != nil {
		return nil, err
	}
	return locationConn(items, cursors, info), nil
}

// ---------- webhooks and bulk operations (apps) ----------

func (r *Resolver) webhookSubscriptions(ctx context.Context, first *int, after *string, last *int, before *string, topics []string) (*WebhookSubscriptionConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	subs, err := r.Apps.Subscriptions(ctx, nil)
	if err != nil {
		return nil, err
	}
	var list []*WebhookSubscription
	for _, s := range subs {
		if len(topics) > 0 && !slices.Contains(topics, s.Topic) {
			continue
		}
		list = append(list, &WebhookSubscription{ID: gid("WebhookSubscription", s.ID), Topic: s.Topic, Endpoint: s.Endpoint,
			DestinationType: s.DestinationType, APIVersion: s.APIVersion, IncludeFields: s.Fields, MetafieldNamespaces: s.MetafieldNamespaces,
			CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt})
	}
	items, cursors, info := gql.Slice(list, func(w *WebhookSubscription) uuid.UUID { return idOfGID(w.ID) }, pg)
	return webhookConn(items, cursors, info), nil
}

func (r *Resolver) webhookByID(ctx context.Context, id uuid.UUID) (*WebhookSubscription, error) {
	s, err := r.Apps.Subscription(ctx, id)
	if errs.As(err).Kind == errs.KindNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &WebhookSubscription{ID: gid("WebhookSubscription", s.ID), Topic: s.Topic, Endpoint: s.Endpoint, DestinationType: s.DestinationType,
		APIVersion: s.APIVersion, IncludeFields: s.Fields, MetafieldNamespaces: s.MetafieldNamespaces, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt}, nil
}

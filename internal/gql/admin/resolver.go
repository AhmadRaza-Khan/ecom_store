package admin

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/gql"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Resolver serves the Admin API's GraphQL (specs-v2/56). Reads go through
// the batched loaders (loaders.go) with the same permissions, scopes and
// redaction as REST; writes go through the REST routes in-process (rest.go),
// so validation, audit, events and webhooks are the same.
type Resolver struct {
	TDB   *db.TenantDB
	Media *media.Service
	Apps  *apps.Service
	// REST calls a public Admin API route as the caller in ctx.
	REST func(ctx context.Context, method, path string, body any) (status int, resp []byte, err error)
	// OrderStatusURL is an order's status page (its token).
	OrderStatusURL func(ctx context.Context, token string) string
	// StorefrontURL is a store's storefront ({handle}.sooquna.store).
	StorefrontURL func(handle string) string
	Log           *slog.Logger
}

func gid(kind string, id uuid.UUID) string { return gql.GID(kind, id) }

func parseGID(s string) (string, uuid.UUID, bool) { return gql.ParseGID(s) }

func itoa(n int) string { return strconv.Itoa(n) }

// ---------- query strings ----------

// terms splits a search query: key:value pairs and free words ("quoted
// phrases" kept whole).
func terms(q string) (map[string][]string, []string) {
	keyed := map[string][]string{}
	var free []string
	var cur strings.Builder
	quoted := false
	flush := func() {
		t := strings.TrimSpace(cur.String())
		cur.Reset()
		if t == "" {
			return
		}
		if k, v, ok := strings.Cut(t, ":"); ok && k != "" && !strings.ContainsFunc(k, unicode.IsSpace) {
			keyed[strings.ToLower(k)] = append(keyed[strings.ToLower(k)], strings.Trim(v, `"`))
			return
		}
		free = append(free, strings.Trim(t, `"`))
	}
	for _, r := range q {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case unicode.IsSpace(r) && !quoted:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return keyed, free
}

func likeEscape(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s) + "%"
}

// ---------- keyset lists ----------

type listQuery[T any] struct {
	perm     authz.Permission
	sql      string // SELECT … FROM … (with a WHERE)
	args     []any
	conds    []string
	sort     string // sort expression
	sortType string // its SQL type (text by default)
	idExpr   string
	reverse  bool
	scan     func(pgx.CollectableRow) (T, error)
	id       func(T) uuid.UUID
	key      func(T) string // the sort value as text (the cursor)
}

func (q *listQuery[T]) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

func runList[T any](ctx context.Context, r *Resolver, q *listQuery[T], p gql.Page) ([]T, []string, gql.PageInfo, error) {
	var out []T
	err := r.read(ctx, q.perm, func(tx db.TenantTx) error {
		typ := q.sortType
		if typ == "" {
			typ = "text"
		}
		where, order, limit := gql.Keyset(p, q.sort, typ, q.idExpr, q.reverse, q.arg)
		conds := q.conds
		if where != "" {
			conds = append(conds, where)
		}
		sql := q.sql
		if len(conds) > 0 {
			sql += " AND " + strings.Join(conds, " AND ")
		}
		sql += " ORDER BY " + order + " LIMIT " + strconv.Itoa(limit)
		rows, err := tx.Query(ctx, sql, q.args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, q.scan)
		return err
	})
	if err != nil {
		return nil, nil, gql.PageInfo{}, err
	}
	items, cursors, info := gql.Finish(out, p, q.id, q.key)
	return items, cursors, info, nil
}

func timeKey(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z07:00") }

func pageInfo(i gql.PageInfo) *PageInfo {
	return &PageInfo{HasNextPage: i.HasNextPage, HasPreviousPage: i.HasPreviousPage, StartCursor: i.StartCursor, EndCursor: i.EndCursor}
}

// ---------- connections ----------

func productConn(items []*Product, cursors []string, info gql.PageInfo) *ProductConnection {
	c := &ProductConnection{Nodes: items, Edges: make([]*ProductEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &ProductEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func variantConn(items []*ProductVariant, cursors []string, info gql.PageInfo) *ProductVariantConnection {
	c := &ProductVariantConnection{Nodes: items, Edges: make([]*ProductVariantEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &ProductVariantEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func mediaConn(items []*Media, cursors []string, info gql.PageInfo) *MediaConnection {
	c := &MediaConnection{Nodes: items, Edges: make([]*MediaEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &MediaEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func collectionConn(items []*Collection, cursors []string, info gql.PageInfo) *CollectionConnection {
	c := &CollectionConnection{Nodes: items, Edges: make([]*CollectionEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &CollectionEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func customerConn(items []*Customer, cursors []string, info gql.PageInfo) *CustomerConnection {
	c := &CustomerConnection{Nodes: items, Edges: make([]*CustomerEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &CustomerEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func orderConn(items []*Order, cursors []string, info gql.PageInfo) *OrderConnection {
	c := &OrderConnection{Nodes: items, Edges: make([]*OrderEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &OrderEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func lineConn(items []*LineItem, cursors []string, info gql.PageInfo) *LineItemConnection {
	c := &LineItemConnection{Nodes: items, Edges: make([]*LineItemEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &LineItemEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func locationConn(items []*Location, cursors []string, info gql.PageInfo) *LocationConnection {
	c := &LocationConnection{Nodes: items, Edges: make([]*LocationEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &LocationEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func levelConn(items []*InventoryLevel, cursors []string, info gql.PageInfo) *InventoryLevelConnection {
	c := &InventoryLevelConnection{Nodes: items, Edges: make([]*InventoryLevelEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &InventoryLevelEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func metafieldConn(items []*Metafield, cursors []string, info gql.PageInfo) *MetafieldConnection {
	c := &MetafieldConnection{Nodes: items, Edges: make([]*MetafieldEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &MetafieldEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

func webhookConn(items []*WebhookSubscription, cursors []string, info gql.PageInfo) *WebhookSubscriptionConnection {
	c := &WebhookSubscriptionConnection{Nodes: items, Edges: make([]*WebhookSubscriptionEdge, len(items)), PageInfo: pageInfo(info)}
	for i, n := range items {
		c.Edges[i] = &WebhookSubscriptionEdge{Cursor: cursors[i], Node: n}
	}
	return c
}

// idOfGID is the uuid in a generated type's global id.
func idOfGID(s string) uuid.UUID {
	_, id, _ := gql.ParseGID(s)
	return id
}

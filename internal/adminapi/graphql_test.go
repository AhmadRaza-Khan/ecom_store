package adminapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/testutil/s3test"
)

// The Admin API's GraphQL (specs-v2/56).

// queryCounter counts the data queries of requests that carry a counter.
var queryCounter = &countingTracer{}

type countKey struct{}

type countingTracer struct{}

// Transaction plumbing and the API's own token and logging queries aren't
// data queries.
var notData = regexp.MustCompile(`(?i)^\s*(begin|commit|rollback|savepoint|release|select set_config|select .* from api_token_by_hash|update api_tokens|insert into api_request_logs)`)

func (countingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if n, ok := ctx.Value(countKey{}).(*atomic.Int64); ok && !notData.MatchString(d.SQL) {
		n.Add(1)
	}
	return ctx
}

func (countingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type gqlResult struct {
	Data       map[string]any   `json:"data"`
	Errors     []map[string]any `json:"errors"`
	Extensions map[string]any   `json:"extensions"`
}

func (e *env) gqlCounted(token, query string, vars map[string]any, count *atomic.Int64) gqlResult {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, v1+"/graphql.json", bytes.NewReader(body))
	if count != nil {
		req = req.WithContext(context.WithValue(req.Context(), countKey{}, count))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sooquna-Access-Token", token)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(e.t, http.StatusOK, rec.Code, rec.Body.String())
	var out gqlResult
	require.NoError(e.t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	return out
}

func (e *env) gql(token, query string, vars map[string]any) gqlResult {
	e.t.Helper()
	return e.gqlCounted(token, query, vars, nil)
}

// dig walks a decoded response: dig(m, "products", "edges", 0, "node").
func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func (e *env) app(name string, scopes ...string) string {
	e.t.Helper()
	status, app := e.do(stepped(e.ownerID), http.MethodPost, e.store("/apps"), map[string]any{"name": name, "developer_email": "dev@agency.example",
		"scopes": scopes})
	require.Equal(e.t, http.StatusCreated, status, "%v", app)
	return app["tokens"].([]any)[0].(map[string]any)["value"].(string)
}

func TestAdminGraphQL(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	ctx := context.Background()
	token := e.app("ERP", "write_products", "write_metaobjects", "write_orders", "write_customers", "read_customer_pii", "write_inventory", "read_locations", "read_all_orders")

	// Mutations: inputs refused with userErrors; a product made, changed, tagged.
	out := e.gql(token, `mutation { productCreate(input: {title: ""}) { product { id } userErrors { field code message } } }`, nil)
	require.Empty(t, out.Errors)
	ue := dig(out.Data, "productCreate", "userErrors").([]any)
	require.NotEmpty(t, ue)
	assert.Equal(t, []any{"input", "title"}, dig(ue, 0, "field"))

	out = e.gql(token, `mutation($in: ProductInput!) { productCreate(input: $in) { product { id title status options { name values }
		variants(first: 5) { nodes { id title price sku selectedOptions { name value } } } } userErrors { message } } }`,
		map[string]any{"in": map[string]any{"title": "Linen abaya", "vendor": "Layla", "tags": []string{"linen"},
			"options":  []map[string]any{{"name": "Size", "values": []string{"S", "M"}}},
			"variants": []map[string]any{{"options": []string{"S"}, "price": "450.00", "sku": "ABY-S"}, {"options": []string{"M"}, "price": "450.00", "sku": "ABY-M"}}}})
	require.Empty(t, out.Errors, "%v", out.Errors)
	require.Empty(t, dig(out.Data, "productCreate", "userErrors"))
	p := dig(out.Data, "productCreate", "product").(map[string]any)
	pid := p["id"].(string)
	assert.True(t, strings.HasPrefix(pid, "gid://sooquna/Product/"))
	assert.Equal(t, "ACTIVE", p["status"])
	assert.Equal(t, "Size", dig(p, "options", 0, "name"))
	assert.Equal(t, "S", dig(p, "variants", "nodes", 0, "selectedOptions", 0, "value"))
	vid := dig(p, "variants", "nodes", 0, "id").(string)

	out = e.gql(token, `mutation($id: ID!, $v: ID!) {
		productUpdate(input: {id: $id, title: "Embroidered linen abaya"}) { product { title tags } userErrors { message } }
		productVariantsBulkUpdate(productId: $id, variants: [{id: $v, price: "399.00"}]) { productVariants { price } userErrors { message } }
		tagsAdd(id: $id, tags: ["eid"]) { node { ... on Product { tags } } userErrors { message } }
		metafieldsSet(metafields: [{ownerId: $id, namespace: "custom", key: "fabric", type: "single_line_text", value: "100% linen"}]) {
			metafields { namespace key value } userErrors { message } }
	}`, map[string]any{"id": pid, "v": vid})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, "Embroidered linen abaya", dig(out.Data, "productUpdate", "product", "title"))
	assert.Equal(t, "399.00", dig(out.Data, "productVariantsBulkUpdate", "productVariants", 0, "price"))
	assert.Equal(t, []any{"eid", "linen"}, dig(out.Data, "tagsAdd", "node", "tags"))
	assert.Equal(t, "100% linen", dig(out.Data, "metafieldsSet", "metafields", 0, "value"), "%v", out.Data)

	// The same product through REST: one model.
	status, rest, _ := e.api(token, http.MethodGet, v1+"/products/"+strings.TrimPrefix(pid, "gid://sooquna/Product/"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "Embroidered linen abaya", rest["title"])
	assert.Equal(t, "399.00", dig(rest, "variants", 0, "price"))

	out = e.gql(token, `query($id: ID!) { node(id: $id) { id ... on Product { handle priceRange { minVariantPrice { amount currencyCode } }
		metafield(namespace: "custom", key: "fabric") { value } } } }`, map[string]any{"id": pid})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, "399.00", dig(out.Data, "node", "priceRange", "minVariantPrice", "amount"))
	assert.Equal(t, "100% linen", dig(out.Data, "node", "metafield", "value"))

	// Pagination: forward, then back.
	for i := range 4 {
		e.createProduct(tshirt(fmt.Sprintf("Tee %d", i)))
	}
	out = e.gql(token, `{ products(first: 2, sortKey: TITLE) { edges { cursor node { title } } pageInfo { hasNextPage endCursor } } }`, nil)
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, true, dig(out.Data, "products", "pageInfo", "hasNextPage"))
	end := dig(out.Data, "products", "pageInfo", "endCursor").(string)
	second := dig(out.Data, "products", "edges", 1, "node", "title")
	out = e.gql(token, `query($c: String) { products(first: 2, after: $c, sortKey: TITLE) { nodes { title } pageInfo { hasPreviousPage startCursor } } }`,
		map[string]any{"c": end})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, true, dig(out.Data, "products", "pageInfo", "hasPreviousPage"))
	assert.NotEqual(t, second, dig(out.Data, "products", "nodes", 0, "title"))
	start := dig(out.Data, "products", "pageInfo", "startCursor").(string)
	out = e.gql(token, `query($c: String) { products(last: 1, before: $c, sortKey: TITLE) { nodes { title } } }`, map[string]any{"c": start})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.Equal(t, second, dig(out.Data, "products", "nodes", 0, "title"))
	out = e.gql(token, `{ products(first: 5, query: "tag:eid") { nodes { title } } }`, nil)
	assert.Len(t, dig(out.Data, "products", "nodes"), 1)

	// 50 orders with their lines and customers: a handful of queries.
	variant := e.storeWithStock()
	_, err := e.owner.Exec(ctx, `UPDATE inventory_levels SET available = 1000 WHERE inventory_item_id = (SELECT inventory_item_id FROM variants WHERE id = $1)`, variant)
	require.NoError(t, err)
	out = e.gql(token, `mutation { customerCreate(input: {firstName: "Noora", lastName: "Al-Kuwari", email: "noora@example.com", tags: ["vip"]}) {
		customer { id displayName } userErrors { message } } }`, nil)
	require.Empty(t, out.Errors, "%v", out.Errors)
	cid := dig(out.Data, "customerCreate", "customer", "id").(string)
	custID := strings.TrimPrefix(cid, "gid://sooquna/Customer/")
	for range 50 {
		status, d := e.do(plain(e.ownerID), http.MethodPost, e.store("/draft-orders"), map[string]any{"customer_id": custID,
			"lines": []any{map[string]any{"variant_id": variant, "quantity": 1}}})
		require.Equal(t, http.StatusCreated, status, "%v", d)
		status, o := e.do(plain(e.ownerID), http.MethodPost, e.store("/draft-orders/"+d["id"].(string)+"/complete"), map[string]any{"payment_pending": true})
		require.Equal(t, http.StatusOK, status, "%v", o)
	}
	var n atomic.Int64
	out = e.gqlCounted(token, `{ orders(first: 50) { edges { node { id name totalPrice { amount }
		lineItems(first: 5) { nodes { title quantity originalUnitPrice { amount } } }
		customer { id displayName email numberOfOrders } } } } }`, nil, &n)
	require.Empty(t, out.Errors, "%v", out.Errors)
	edges := dig(out.Data, "orders", "edges").([]any)
	require.Len(t, edges, 50)
	assert.Equal(t, "Noora Al-Kuwari", dig(edges[0], "node", "customer", "displayName"))
	assert.Equal(t, "noora@example.com", dig(edges[0], "node", "customer", "email"))
	assert.Equal(t, float64(1), dig(edges[0], "node", "lineItems", "nodes", 0, "quantity"))
	assert.LessOrEqual(t, n.Load(), int64(5), "orders, lines and customers are batched")

	// The cost: reported, and a query too costly or too deep is refused before running.
	cost := out.Extensions["cost"].(map[string]any)
	assert.Positive(t, cost["requestedQueryCost"])
	assert.NotNil(t, dig(cost, "throttleStatus", "currentlyAvailable"))
	assert.LessOrEqual(t, cost["actualQueryCost"], cost["requestedQueryCost"])
	out = e.gql(token, `{ products(first: 250) { nodes { variants(first: 250) { nodes { id } } } } }`, nil)
	require.NotEmpty(t, out.Errors)
	assert.Equal(t, "MAX_COST_EXCEEDED", dig(out.Errors[0], "extensions", "code"))
	assert.Nil(t, out.Data)
	out = e.gql(token, `{ orders(first: 1) { nodes { customer { orders(first: 1) { nodes { customer { orders(first: 1) { nodes { lineItems(first: 1) { nodes { product { collections(first: 1) { nodes { products(first: 1) { nodes { title } } } } } } } } } } } } } } } }`, nil)
	require.NotEmpty(t, out.Errors)
	assert.Equal(t, "MAX_DEPTH_EXCEEDED", dig(out.Errors[0], "extensions", "code"))

	// Scopes: what an app can't read is ACCESS_DENIED; contact details need read_customer_pii.
	limited := e.app("Catalog sync", "read_products", "read_customers")
	out = e.gql(limited, `{ orders(first: 1) { nodes { id } } }`, nil)
	require.NotEmpty(t, out.Errors)
	assert.Equal(t, "ACCESS_DENIED", dig(out.Errors[0], "extensions", "code"))
	out = e.gql(limited, `query($id: ID!) { customer(id: $id) { email displayName } }`, map[string]any{"id": cid})
	require.Empty(t, out.Errors, "%v", out.Errors)
	assert.NotEqual(t, "noora@example.com", dig(out.Data, "customer", "email"), "masked without read_customer_pii")
	out = e.gql(limited, `mutation { productCreate(input: {title: "No"}) { product { id } userErrors { message } } }`, nil)
	require.NotEmpty(t, out.Errors, "a read-only app can't write")
	assert.Equal(t, "ACCESS_DENIED", dig(out.Errors[0], "extensions", "code"))

	// Bulk: a whole connection to JSONL, nested nodes with __parentId.
	e.svc.Apps.SetStorage(storage.New(s3test.New(t)))
	out = e.gql(token, `mutation { bulkOperationRunQuery(query: "{ products { edges { node { title variants { edges { node { sku price } } } } } } }") {
		bulkOperation { id status } userErrors { field message } } }`, nil)
	require.Empty(t, out.Errors, "%v", out.Errors)
	require.Empty(t, dig(out.Data, "bulkOperationRunQuery", "userErrors"))
	assert.Equal(t, "CREATED", dig(out.Data, "bulkOperationRunQuery", "bulkOperation", "status"))
	out = e.gql(token, `mutation { bulkOperationRunQuery(query: "{ products { nodes { id } } }") { userErrors { code message } } }`, nil)
	assert.NotEmpty(t, dig(out.Data, "bulkOperationRunQuery", "userErrors"), "one at a time")
	var raw []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT args FROM river_job WHERE kind = 'apps.bulk' ORDER BY id DESC LIMIT 1`).Scan(&raw))
	var ba apps.BulkArgs
	require.NoError(t, json.Unmarshal(raw, &ba))
	require.NoError(t, (&apps.BulkWorker{Apps: e.svc.Apps}).Work(ctx, &river.Job[apps.BulkArgs]{Args: ba}))
	out = e.gql(token, `{ currentBulkOperation { status objectCount url errorCode } }`, nil)
	require.Empty(t, out.Errors, "%v", out.Errors)
	var bulkErr string
	_ = e.owner.QueryRow(ctx, `SELECT error FROM bulk_operations ORDER BY created_at DESC LIMIT 1`).Scan(&bulkErr)
	require.Equal(t, "COMPLETED", dig(out.Data, "currentBulkOperation", "status"), "%v %s", out.Data, bulkErr)
	var res *http.Response
	res, err = http.Get(dig(out.Data, "currentBulkOperation", "url").(string)) //nolint:noctx // test
	require.NoError(t, err)
	defer res.Body.Close()
	products, variants := 0, 0
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		var line map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &line), sc.Text())
		require.NotEmpty(t, line["id"])
		if line["__parentId"] != nil {
			variants++
			assert.True(t, strings.HasPrefix(line["__parentId"].(string), "gid://sooquna/Product/"))
		} else {
			products++
		}
	}
	assert.Equal(t, 6, products, "every product, past one page of the query")
	assert.Equal(t, float64(products+variants), dig(out.Data, "currentBulkOperation", "objectCount"))
	assert.Positive(t, variants)
}

// The admin's explorer runs as the staff member, with their permissions.
func TestGraphQLExplorer(t *testing.T) {
	e := newEnv(t)
	e.createProduct(tshirt("Explorer Tee"))
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/graphql"), map[string]any{"query": `{ products(first: 1) { nodes { title } } }`})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "Explorer Tee", dig(out, "data", "products", "nodes", 0, "title"))
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/graphql"), map[string]any{
		"query": `mutation { productCreate(input: {title: "Made in the explorer"}) { product { title } userErrors { message } } }`})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "Made in the explorer", dig(out, "data", "productCreate", "product", "title"), "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/graphql"), map[string]any{
		"query": `mutation { bulkOperationRunQuery(query: "{ products { nodes { id } } }") { userErrors { message } } }`})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["errors"], "bulk operations are for apps")
}

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/executor"
	"github.com/google/uuid"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/formatter"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/gql"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Bulk operations (specs-v2/56): bulkOperationRunQuery takes a query with
// one top-level connection; the worker pages through all of it (250 at a
// time, no cost limit) and writes JSONL: one line per node, nested
// connections' nodes as their own lines with __parentId.

const bulkPage = 250

// prepareBulk checks a bulk query and rewrites its connection to page with
// $bulkAfter (first: 250) and to select ids and pageInfo.
func prepareBulk(query string) (string, error) {
	doc, gerrs := gqlparser.LoadQueryWithRules(parsedSchema, query, nil)
	if len(gerrs) > 0 {
		return "", errs.Invalid("invalid_query", gerrs.Error())
	}
	if len(doc.Operations) != 1 || doc.Operations[0].Operation != ast.Query {
		return "", errs.Invalid("invalid_query", "Give one query (no mutations).")
	}
	op := doc.Operations[0]
	var top *ast.Field
	for _, sel := range op.SelectionSet {
		f, ok := sel.(*ast.Field)
		if !ok || strings.HasPrefix(f.Name, "__") {
			continue
		}
		if top != nil {
			return "", errs.Invalid("invalid_query", "A bulk query has one top-level field: a connection (products, orders, customers…).")
		}
		top = f
	}
	if top == nil || !strings.HasSuffix(top.Definition.Type.Name(), "Connection") {
		return "", errs.Invalid("invalid_query", "A bulk query's top-level field must be a connection (products, orders, customers…).")
	}
	var args ast.ArgumentList
	for _, a := range top.Arguments {
		if a.Name != "first" && a.Name != "last" && a.Name != "after" && a.Name != "before" {
			args = append(args, a)
		}
	}
	args = append(args, &ast.Argument{Name: "first", Value: &ast.Value{Kind: ast.IntValue, Raw: fmt.Sprint(bulkPage)}},
		&ast.Argument{Name: "after", Value: &ast.Value{Kind: ast.Variable, Raw: "bulkAfter"}})
	top.Arguments = args
	op.VariableDefinitions = append(op.VariableDefinitions, &ast.VariableDefinition{Variable: "bulkAfter", Type: ast.NamedType("String", nil)})
	ensureIDs(top.SelectionSet)
	top.SelectionSet = append(top.SelectionSet, &ast.Field{Alias: "__bulkPage", Name: "pageInfo",
		SelectionSet: ast.SelectionSet{&ast.Field{Alias: "hasNextPage", Name: "hasNextPage"}, &ast.Field{Alias: "endCursor", Name: "endCursor"}}})
	var buf bytes.Buffer
	formatter.NewFormatter(&buf).FormatQueryDocument(doc)
	return buf.String(), nil
}

// ensureIDs adds id to the nodes of every connection (nested lines need
// their parent's id).
func ensureIDs(set ast.SelectionSet) {
	for _, sel := range set {
		f, ok := sel.(*ast.Field)
		if !ok {
			continue
		}
		switch f.Name {
		case "nodes":
			addID(f)
		case "edges":
			for _, es := range f.SelectionSet {
				if nf, ok := es.(*ast.Field); ok && nf.Name == "node" {
					addID(nf)
				}
			}
		}
	}
}

func addID(f *ast.Field) {
	has := false
	for _, s := range f.SelectionSet {
		if sf, ok := s.(*ast.Field); ok {
			if sf.Name == "id" && (sf.Alias == "" || sf.Alias == "id") {
				has = true
			}
			if sf.SelectionSet != nil {
				ensureIDs(sf.SelectionSet)
			}
		}
	}
	if !has {
		f.SelectionSet = append(ast.SelectionSet{&ast.Field{Alias: "id", Name: "id"}}, f.SelectionSet...)
	}
}

// BulkRunner runs bulk queries in the worker (apps.Service.SetGraphQLBulk).
func (r *Resolver) BulkRunner(es graphql.ExecutableSchema) (validate func(string) error, run func(context.Context, string, func([]byte) error) (int, error)) {
	exec := executor.New(es)
	validate = func(q string) error {
		_, err := prepareBulk(q)
		return err
	}
	run = func(ctx context.Context, query string, emit func([]byte) error) (int, error) {
		q, err := prepareBulk(query)
		if err != nil {
			return 0, err
		}
		count := 0
		var cursor any
		for page := 0; page < 1_000_000; page++ {
			pctx := graphql.StartOperationTrace(r.WithLoaders(ctx))
			rc, gerrs := exec.CreateOperationContext(pctx, &graphql.RawParams{Query: q, Variables: map[string]any{"bulkAfter": cursor},
				ReadTime: graphql.TraceTiming{Start: graphql.Now(), End: graphql.Now()}})
			if gerrs != nil {
				return count, errors.New(gerrs.Error())
			}
			pctx = graphql.WithOperationContext(pctx, rc)
			handler, pctx := exec.DispatchOperation(pctx, rc)
			resp := handler(pctx)
			if resp == nil {
				return count, errors.New("no response")
			}
			if len(resp.Errors) > 0 && len(resp.Data) == 0 {
				return count, errors.New(resp.Errors.Error())
			}
			var data map[string]json.RawMessage
			if err := json.Unmarshal(resp.Data, &data); err != nil {
				return count, err
			}
			var conn map[string]json.RawMessage
			for _, v := range data {
				_ = json.Unmarshal(v, &conn)
			}
			var info struct {
				HasNextPage bool    `json:"hasNextPage"`
				EndCursor   *string `json:"endCursor"`
			}
			_ = json.Unmarshal(conn["__bulkPage"], &info)
			n, err := emitNodes(conn, "", emit)
			count += n
			if err != nil {
				return count, err
			}
			if !info.HasNextPage || info.EndCursor == nil {
				break
			}
			cursor = *info.EndCursor
		}
		return count, nil
	}
	return validate, run
}

// emitNodes writes a connection's nodes (and, after each, its nested
// connections' nodes with __parentId).
func emitNodes(conn map[string]json.RawMessage, parent string, emit func([]byte) error) (int, error) {
	var nodes []map[string]any
	if raw, ok := conn["nodes"]; ok {
		_ = json.Unmarshal(raw, &nodes)
	} else if raw, ok := conn["edges"]; ok {
		var edges []struct {
			Node map[string]any `json:"node"`
		}
		_ = json.Unmarshal(raw, &edges)
		for _, e := range edges {
			nodes = append(nodes, e.Node)
		}
	}
	count := 0
	for _, n := range nodes {
		if n == nil {
			continue
		}
		nested := map[string]map[string]json.RawMessage{}
		for k, v := range n {
			if m, ok := v.(map[string]any); ok {
				if _, isConn := m["edges"]; isConn {
					nested[k] = toRaw(m)
					delete(n, k)
				} else if _, isConn := m["nodes"]; isConn {
					nested[k] = toRaw(m)
					delete(n, k)
				}
			}
		}
		if parent != "" {
			n["__parentId"] = parent
		}
		line, err := json.Marshal(n)
		if err != nil {
			return count, err
		}
		if err := emit(line); err != nil {
			return count, err
		}
		count++
		id, _ := n["id"].(string)
		for _, c := range nested {
			k, err := emitNodes(c, id, emit)
			count += k
			if err != nil {
				return count, err
			}
		}
	}
	return count, nil
}

func toRaw(m map[string]any) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range m {
		b, _ := json.Marshal(v)
		out[k] = b
	}
	return out
}

// ---------- mutations and queries ----------

func bulkView(op apps.BulkOperation) *BulkOperation {
	out := &BulkOperation{ID: gid("BulkOperation", op.ID), Status: BulkOperationStatus(strings.ToUpper(op.Status)), ObjectCount: op.ObjectCount,
		CreatedAt: op.CreatedAt, CompletedAt: op.CompletedAt}
	if q := op.Query["graphql"]; q != "" {
		out.Query = &q
	}
	if op.FileSize != nil {
		n := int(*op.FileSize)
		out.FileSize = &n
	}
	if op.URL != "" {
		out.URL = &op.URL
	}
	if op.Error != "" {
		code := "INTERNAL_SERVER_ERROR"
		if strings.Contains(op.Error, "ACCESS_DENIED") || strings.Contains(op.Error, "access") {
			code = "ACCESS_DENIED"
		}
		out.ErrorCode = &code
	}
	return out
}

func (r *Resolver) bulkRun(ctx context.Context, query string) (*BulkOperationRunQueryPayload, error) {
	op, err := r.Apps.StartGraphQLBulk(ctx, query)
	if err != nil {
		e := errs.As(err)
		if e.Kind == errs.KindInvalid || e.Kind == errs.KindConflict {
			return &BulkOperationRunQueryPayload{UserErrors: userErr([]string{"query"}, strings.ToUpper(e.Code), e.Message)}, nil
		}
		return nil, err
	}
	return &BulkOperationRunQueryPayload{BulkOperation: bulkView(op), UserErrors: []*UserError{}}, nil
}

func (r *Resolver) bulkCancel(ctx context.Context, id string) (*BulkOperationCancelPayload, error) {
	uid, ok := gql.IDOf(id, "BulkOperation")
	if !ok {
		return &BulkOperationCancelPayload{UserErrors: userErr([]string{"id"}, "INVALID", "Not a bulk operation id.")}, nil
	}
	op, err := r.Apps.CancelBulk(ctx, uid)
	if err != nil {
		if errs.As(err).Kind == errs.KindNotFound {
			return &BulkOperationCancelPayload{UserErrors: userErr([]string{"id"}, "NOT_FOUND", "Bulk operation not found.")}, nil
		}
		return nil, err
	}
	return &BulkOperationCancelPayload{BulkOperation: bulkView(op), UserErrors: []*UserError{}}, nil
}

func (r *Resolver) currentBulkOperation(ctx context.Context) (*BulkOperation, error) {
	ops, err := r.Apps.BulkOperations(ctx)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		if op.Resource == "graphql" {
			return bulkView(op), nil
		}
	}
	return nil, nil
}

func (r *Resolver) bulkOperation(ctx context.Context, id string) (*BulkOperation, error) {
	uid, ok := gql.IDOf(id, "BulkOperation")
	if !ok {
		return nil, badID("BulkOperation")
	}
	op, err := r.Apps.BulkOperation(ctx, uid)
	if errs.As(err).Kind == errs.KindNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return bulkView(op), nil
}

var _ = uuid.Nil

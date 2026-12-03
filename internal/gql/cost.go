package gql

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// Query cost (specs-v2/56, 30 §3): every query is costed before it runs, and
// what it costs comes out of a bucket per app per store, which refills
// every second. An object costs 1, a scalar 0, a connection 2 plus its
// page size times what each node costs, a mutation 10. Queries deeper than
// MaxDepth or costing more than MaxCost are refused before running.
const (
	MaxDepth       = 10
	MaxCost        = 1000
	objectCost     = 1
	connectionCost = 2
	mutationCost   = 10
)

// Cost walks an operation and returns its requested cost and depth.
func Cost(schema *ast.Schema, op *ast.OperationDefinition, vars map[string]any) (cost, depth int) {
	base := 0
	if op.Operation == ast.Mutation {
		base = mutationCost
	}
	cost, depth = selectionCost(schema, op.SelectionSet, vars, 1, map[string]bool{})
	if op.Operation == ast.Mutation {
		cost += base * countFields(op.SelectionSet)
	}
	return cost, depth
}

func countFields(set ast.SelectionSet) int {
	n := 0
	for _, s := range set {
		if _, ok := s.(*ast.Field); ok {
			n++
		}
	}
	return n
}

func selectionCost(schema *ast.Schema, set ast.SelectionSet, vars map[string]any, level int, seen map[string]bool) (int, int) {
	total, deepest := 0, level-1
	for _, sel := range set {
		var c, d int
		switch s := sel.(type) {
		case *ast.Field:
			c, d = fieldCost(schema, s, vars, level, seen)
		case *ast.InlineFragment:
			c, d = selectionCost(schema, s.SelectionSet, vars, level, seen)
		case *ast.FragmentSpread:
			if s.Definition == nil || seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			c, d = selectionCost(schema, s.Definition.SelectionSet, vars, level, seen)
			delete(seen, s.Name)
		}
		total += c
		deepest = max(deepest, d)
	}
	return total, deepest
}

func fieldCost(schema *ast.Schema, f *ast.Field, vars map[string]any, level int, seen map[string]bool) (int, int) {
	if f.Definition == nil || strings.HasPrefix(f.Name, "__") {
		return 0, level
	}
	def := schema.Types[f.Definition.Type.Name()]
	if def == nil || def.Kind == ast.Scalar || def.Kind == ast.Enum {
		return 0, level
	}
	child, depth := selectionCost(schema, f.SelectionSet, vars, level+1, seen)
	if strings.HasSuffix(def.Name, "Connection") {
		n := pageSize(f, vars)
		// edges { node { … } } and nodes { … } cost per node; pageInfo is free.
		per := 0
		for _, sel := range f.SelectionSet {
			sf, ok := sel.(*ast.Field)
			if !ok {
				continue
			}
			switch sf.Name {
			case "nodes":
				c, _ := selectionCost(schema, sf.SelectionSet, vars, level+2, seen)
				per += c + objectCost
			case "edges":
				for _, es := range sf.SelectionSet {
					if nf, ok := es.(*ast.Field); ok && nf.Name == "node" {
						c, _ := selectionCost(schema, nf.SelectionSet, vars, level+3, seen)
						per += c + objectCost
					}
				}
			}
		}
		return connectionCost + n*per, depth
	}
	return objectCost + child, depth
}

func pageSize(f *ast.Field, vars map[string]any) int {
	for _, name := range []string{"first", "last"} {
		a := f.Arguments.ForName(name)
		if a == nil {
			continue
		}
		v, err := a.Value.Value(vars)
		if err != nil {
			continue
		}
		switch n := v.(type) {
		case int64:
			return int(n)
		case int:
			return n
		case float64:
			return int(n)
		}
	}
	return DefaultPage
}

// Throttle takes cost from a bucket and gives back what wasn't used.
type Throttle interface {
	// Take takes cost; ok is false when the bucket has less (nothing taken).
	Take(ctx context.Context, cost int) (ok bool, available int, err error)
	Refund(ctx context.Context, cost int) (available int)
	Limits(ctx context.Context) (maximum int, restorePerSecond float64)
}

type costKey struct{}

// costState is one operation's cost.
type costState struct {
	requested int
	actual    atomic.Int64
	throttle  Throttle
	available int
	maximum   int
	restore   float64
}

// CostExtension costs operations, refuses too deep or too costly ones,
// takes the cost from the caller's bucket, counts what was really resolved
// and reports both in extensions.cost.
type CostExtension struct {
	// Throttle is the caller's bucket (nil: no bucket, still costed).
	Throttle func(ctx context.Context) Throttle
	schema   *ast.Schema
}

var (
	_ graphql.HandlerExtension        = (*CostExtension)(nil)
	_ graphql.OperationContextMutator = (*CostExtension)(nil)
	_ graphql.OperationInterceptor    = (*CostExtension)(nil)
	_ graphql.FieldInterceptor        = (*CostExtension)(nil)
	_ graphql.ResponseInterceptor     = (*CostExtension)(nil)
)

func (*CostExtension) ExtensionName() string { return "QueryCost" }
func (e *CostExtension) Validate(es graphql.ExecutableSchema) error {
	e.schema = es.Schema()
	return nil
}

func (e *CostExtension) MutateOperationContext(ctx context.Context, oc *graphql.OperationContext) *gqlerror.Error {
	if oc.Operation == nil {
		return nil
	}
	cost, depth := Cost(e.schema, oc.Operation, oc.Variables)
	if depth > MaxDepth {
		return &gqlerror.Error{Message: fmt.Sprintf("Query depth %d is more than %d: ask for fewer nested fields.", depth, MaxDepth),
			Extensions: map[string]any{"code": "MAX_DEPTH_EXCEEDED"}}
	}
	if cost > MaxCost {
		return &gqlerror.Error{Message: fmt.Sprintf("Query cost %d is more than %d: ask for smaller pages (first/last) or fewer fields.", cost, MaxCost),
			Extensions: map[string]any{"code": "MAX_COST_EXCEEDED", "cost": map[string]any{"requestedQueryCost": cost, "maxQueryCost": MaxCost}}}
	}
	return nil
}

func (e *CostExtension) InterceptOperation(ctx context.Context, next graphql.OperationHandler) graphql.ResponseHandler {
	st := &costState{}
	// The operation was checked (MutateOperationContext): cost it again here,
	// where its state lives.
	if oc := graphql.GetOperationContext(ctx); oc != nil && oc.Operation != nil && e.schema != nil {
		st.requested, _ = Cost(e.schema, oc.Operation, oc.Variables)
	}
	ctx = context.WithValue(ctx, costKey{}, st)
	return next(ctx)
}

// InterceptResponse takes the cost before the first response and reports it.
func (e *CostExtension) InterceptResponse(ctx context.Context, next graphql.ResponseHandler) *graphql.Response {
	st, ok := ctx.Value(costKey{}).(*costState)
	if !ok {
		return next(ctx)
	}
	if st.throttle == nil && e.Throttle != nil {
		st.throttle = e.Throttle(ctx)
		if st.throttle != nil {
			st.maximum, st.restore = st.throttle.Limits(ctx)
			allowed, avail, err := st.throttle.Take(ctx, st.requested)
			st.available = avail
			if err == nil && !allowed {
				return &graphql.Response{Errors: gqlerror.List{{Message: "Throttled: the query costs more than the bucket has; retry when it has refilled.",
					Extensions: map[string]any{"code": "THROTTLED"}}}, Extensions: map[string]any{"cost": st.report(false)}}
			}
		}
	}
	resp := next(ctx)
	if resp == nil {
		return nil
	}
	if st.throttle != nil {
		if unused := st.requested - int(st.actual.Load()); unused > 0 {
			st.available = st.throttle.Refund(ctx, unused)
		}
	}
	if resp.Extensions == nil {
		resp.Extensions = map[string]any{}
	}
	resp.Extensions["cost"] = st.report(true)
	return resp
}

// InterceptField counts objects and connections really resolved.
func (*CostExtension) InterceptField(ctx context.Context, next graphql.Resolver) (any, error) {
	if st, ok := ctx.Value(costKey{}).(*costState); ok {
		if fc := graphql.GetFieldContext(ctx); fc != nil && fc.Field.Definition != nil && len(fc.Field.Selections) > 0 {
			name := fc.Field.Definition.Type.Name()
			switch {
			case strings.HasSuffix(name, "Connection"):
				st.actual.Add(connectionCost)
			case strings.HasSuffix(name, "Edge") || name == "PageInfo":
			default:
				st.actual.Add(objectCost)
			}
		}
	}
	return next(ctx)
}

func (st *costState) report(executed bool) map[string]any {
	actual := any(nil)
	if executed {
		actual = min(int(st.actual.Load()), st.requested)
	}
	out := map[string]any{"requestedQueryCost": st.requested, "actualQueryCost": actual}
	if st.throttle != nil {
		out["throttleStatus"] = map[string]any{"maximumAvailable": st.maximum, "currentlyAvailable": st.available, "restoreRate": st.restore}
	}
	return out
}

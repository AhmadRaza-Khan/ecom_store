package adminapi

import (
	"context"
	"net/http"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/gql"
	gqladmin "github.com/sooquna/sooquna/internal/gql/admin"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// The Admin API's GraphQL (specs-v2/56): /admin/api/{version}/graphql.json
// for apps (their token and scopes), and the admin's explorer for staff
// (their permissions).

// AdminGraphQL builds the resolver and schema over the public REST routes.
func AdminGraphQL(d Deps) (*gqladmin.Resolver, graphql.ExecutableSchema) {
	r := &gqladmin.Resolver{TDB: d.Tenant, Media: d.Media, Apps: d.Apps, REST: PublicCall(d), Log: d.Log}
	if d.Store != nil {
		r.StorefrontURL = d.Store.StorefrontURL
		r.OrderStatusURL = func(ctx context.Context, token string) string {
			sc, _ := tenancy.FromContext(ctx)
			return storelinks.For(sc, d.Store.StorefrontURL(sc.Handle)).OrderStatus(token)
		}
	}
	return r, gqladmin.NewExecutableSchema(gqladmin.Config{Resolvers: r})
}

// SetupGraphQLBulk lets the worker run bulk queries.
func SetupGraphQLBulk(d Deps) {
	r, es := AdminGraphQL(d)
	d.Apps.SetGraphQLBulk(r.BulkRunner(es))
}

// The cost bucket: 1,000 points, refilled at 50 a second (times the plan's
// API rate over the Basic plan's).
const (
	costBucket  = 1000
	costRestore = 50.0
)

type costThrottle struct {
	l     *ratelimit.Limiter
	key   string
	limit ratelimit.Limit
}

func (t costThrottle) Take(ctx context.Context, cost int) (bool, int, error) {
	res, err := t.l.Take(ctx, t.key, t.limit, float64(cost))
	if err != nil {
		return true, costBucket, nil //nolint:nilerr // fail open, as the REST limiter does
	}
	return res.Allowed, res.Remaining, nil
}

func (t costThrottle) Refund(ctx context.Context, cost int) int {
	res, err := t.l.Take(ctx, t.key, t.limit, -float64(cost))
	if err != nil {
		return 0
	}
	return res.Remaining
}

func (t costThrottle) Limits(context.Context) (int, float64) { return t.limit.Burst, t.limit.Rate }

func (d Deps) throttle(ctx context.Context) gql.Throttle {
	if d.Cache == nil {
		return nil
	}
	sc, _ := tenancy.FromContext(ctx)
	who := ""
	if c, ok := apps.CallerFrom(ctx); ok && c.AppID.String() != "00000000-0000-0000-0000-000000000000" {
		who = "app:" + c.AppID.String()
	} else if e, ok := authz.FromContext(ctx); ok {
		who = "user:" + e.UserID.String()
	}
	rate := costRestore
	if d.Billing != nil {
		if n, err := d.Billing.Limit(ctx, sc.ID, "api_rate_per_sec"); err == nil && n > 2 {
			rate = costRestore * float64(n) / 2
		}
	}
	return costThrottle{l: ratelimit.New(d.Cache), key: cache.GlobalKey("rl", "gql_admin", sc.ID.String(), who),
		limit: ratelimit.Limit{Rate: rate, Burst: costBucket}}
}

// readOnly gives queries only the read permissions of the app's scopes (a
// POST would otherwise carry the write ones).
func readOnly(ctx context.Context, op ast.Operation) context.Context {
	if op != ast.Query {
		return ctx
	}
	c, ok := apps.CallerFrom(ctx)
	eff, has := authz.FromContext(ctx)
	if !ok || !has || eff.Kind != "app" {
		return ctx
	}
	eff.Permissions = authz.ScopePermissionsFor(c.Scopes, false)
	return authz.WithEffective(ctx, eff)
}

func (d Deps) graphqlHandler() http.Handler {
	r, es := AdminGraphQL(d)
	o := gql.Options{Throttle: d.throttle, Operation: readOnly, GET: true, Log: d.Log}
	srv := gql.NewHandler(es, o)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		srv.ServeHTTP(w, req.WithContext(r.WithLoaders(req.Context())))
	})
}

func graphqlRoutes(rt *authz.Router, d Deps) {
	h := d.graphqlHandler()
	decl := authz.Decl{AnyMember: true, NoAudit: true, Why: "GraphQL: reads, and writes through the REST routes, which audit them"}
	rt.Post("/graphql.json", decl, h.ServeHTTP)
	rt.Get("/graphql.json", decl, h.ServeHTTP)
}

// explorerRoutes: the admin's GraphQL explorer runs as the staff member,
// with their permissions (every scope, so only permissions decide).
func explorerRoutes(rt *authz.Router, d Deps) {
	h := d.graphqlHandler()
	scopes := authz.ScopeKeys()
	rt.Post("/graphql", authz.Decl{AnyMember: true, NoAudit: true, Why: "GraphQL explorer: reads, and writes through the REST routes, which audit them"},
		func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			sc, _ := tenancy.FromContext(ctx)
			ctx = apps.WithCaller(ctx, apps.Caller{StoreID: sc.ID, Kind: "admin", Scopes: scopes, APIVersion: apps.CurrentVersion, AppName: "GraphQL explorer"})
			h.ServeHTTP(w, r.WithContext(ctx))
		})
}

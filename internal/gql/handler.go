package gql

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Options shape a GraphQL endpoint.
type Options struct {
	// Throttle is the caller's cost bucket (nil: unlimited).
	Throttle func(ctx context.Context) Throttle
	// Operation adjusts the context once the operation is known (queries
	// run with read permissions only).
	Operation func(ctx context.Context, op ast.Operation) context.Context
	// GET serves queries over GET too (cacheable, persisted queries).
	GET bool
	// Persisted keeps automatic persisted queries (sha256 hashes).
	Persisted graphql.Cache[string]
	Log       *slog.Logger
}

// NewHandler serves a GraphQL schema: POST (and GET), introspection (the
// schema is documented), cost and depth limits, errors as GraphQL errors.
func NewHandler(es graphql.ExecutableSchema, o Options) *handler.Server {
	srv := handler.New(es)
	srv.AddTransport(transport.Options{})
	if o.GET {
		srv.AddTransport(transport.GET{})
	}
	srv.AddTransport(transport.POST{})
	srv.SetQueryCache(lru.New[*ast.QueryDocument](1000))
	srv.Use(extension.Introspection{})
	if o.Persisted != nil {
		srv.Use(extension.AutomaticPersistedQuery{Cache: o.Persisted})
	}
	srv.Use(&CostExtension{Throttle: o.Throttle})
	if o.Operation != nil {
		srv.AroundOperations(func(ctx context.Context, next graphql.OperationHandler) graphql.ResponseHandler {
			if oc := graphql.GetOperationContext(ctx); oc != nil && oc.Operation != nil {
				ctx = o.Operation(ctx, oc.Operation.Operation)
			}
			return next(ctx)
		})
	}
	srv.SetErrorPresenter(presentError)
	log := o.Log
	srv.SetRecoverFunc(func(ctx context.Context, v any) error {
		if log != nil {
			log.ErrorContext(ctx, "graphql: panic", slog.Any("panic", v))
		}
		return errors.New("internal error")
	})
	return srv
}

// presentError gives platform errors their GraphQL codes.
func presentError(ctx context.Context, err error) *gqlerror.Error {
	ge := graphql.DefaultErrorPresenter(ctx, err)
	var pe *errs.Error
	if !errors.As(err, &pe) {
		if errors.Is(err, ErrPage) {
			ge.Extensions = map[string]any{"code": "BAD_USER_INPUT"}
		}
		return ge
	}
	code := map[errs.Kind]string{errs.KindForbidden: "ACCESS_DENIED", errs.KindUnauthenticated: "UNAUTHENTICATED", errs.KindNotFound: "NOT_FOUND",
		errs.KindInvalid: "BAD_USER_INPUT", errs.KindConflict: "CONFLICT", errs.KindRateLimited: "THROTTLED"}[pe.Kind]
	if code == "" {
		code = "INTERNAL_SERVER_ERROR"
		ge.Message = "internal error"
	} else {
		ge.Message = pe.Message
	}
	ge.Extensions = map[string]any{"code": code, "reason": pe.Code}
	return ge
}

// Valkey-backed persisted queries.
type kv interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
}

// PersistedCache keeps persisted queries for a day.
type PersistedCache struct{ KV kv }

// PersistedKey is where a persisted query is kept.
func PersistedKey(hash string) string { return cache.GlobalKey("gql", "apq", hash) }

func (c PersistedCache) Get(ctx context.Context, key string) (string, bool) {
	v, err := c.KV.Get(ctx, PersistedKey(key))
	return v, err == nil && v != ""
}

func (c PersistedCache) Add(ctx context.Context, key, value string) {
	_ = c.KV.Set(ctx, PersistedKey(key), value, 24*time.Hour)
}

var _ http.Handler = (*handler.Server)(nil)

package storefront

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/gql"
	"github.com/sooquna/sooquna/internal/storefrontapi"
)

// Handler serves the Storefront GraphQL endpoint (mounted behind the
// Storefront API's token): POST and GET, persisted queries (sha256), cost
// and depth limits. GET queries that read neither a cart nor a customer can
// be cached for a minute (CDN-friendly with persisted queries).
func Handler(sf *storefrontapi.Service, rc redis.Cmdable) http.Handler {
	r := &Resolver{REST: sf.Call}
	o := gql.Options{GET: true}
	if rc != nil {
		o.Persisted = gql.PersistedCache{KV: valkey{rc}}
	}
	srv := gql.NewHandler(NewExecutableSchema(Config{Resolvers: r}), o)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := storefrontapi.WithLocale(req.Context(), firstNonEmpty(req.URL.Query().Get("locale"), req.Header.Get("Accept-Language")))
		if req.Method == http.MethodGet && cacheable(req, rc) {
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.Header().Set("Vary", "Accept-Language")
		}
		srv.ServeHTTP(w, req.WithContext(ctx))
	})
}

// cacheable: a GET query (sent, or persisted and known) that reads neither
// a cart nor a customer.
func cacheable(r *http.Request, rc redis.Cmdable) bool {
	if r.Header.Get("X-Sooquna-Customer-Access-Token") != "" {
		return false
	}
	q := r.URL.Query().Get("query")
	if q == "" && rc != nil {
		var ext struct {
			Persisted struct {
				Hash string `json:"sha256Hash"`
			} `json:"persistedQuery"`
		}
		if json.Unmarshal([]byte(r.URL.Query().Get("extensions")), &ext) == nil && ext.Persisted.Hash != "" {
			q, _ = rc.Get(r.Context(), gql.PersistedKey(ext.Persisted.Hash)).Result()
		}
	}
	lower := strings.ToLower(q)
	return q != "" && !strings.Contains(lower, "cart") && !strings.Contains(lower, "customer")
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

type valkey struct{ rc redis.Cmdable }

func (v valkey) Get(ctx context.Context, key string) (string, error) {
	return v.rc.Get(ctx, key).Result()
}
func (v valkey) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	return v.rc.Set(ctx, key, value, ttl).Err()
}

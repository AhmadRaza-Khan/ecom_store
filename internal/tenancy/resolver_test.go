package tenancy_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/otel"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

type resolverEnv struct {
	owner *pgx.Conn
	res   *tenancy.Resolver
	logs  *bytes.Buffer
	log   *slog.Logger
}

func newResolverEnv(t *testing.T) *resolverEnv {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	pool, err := db.Connect(ctx, tdb.AppURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	var logs bytes.Buffer
	log := otel.NewLogger(&logs, otel.LogOptions{Service: "test", Level: slog.LevelDebug})
	return &resolverEnv{owner: owner, res: tenancy.NewResolver(pool, valkeytest.New(t), log), logs: &logs, log: log}
}

func (e *resolverEnv) addStore(t *testing.T, handle, status string, hosts ...string) uuid.UUID {
	t.Helper()
	id := createStore(t, e.owner, handle)
	ctx := context.Background()
	_, err := e.owner.Exec(ctx, `UPDATE stores SET status = $2 WHERE id = $1`, id, status)
	require.NoError(t, err)
	for i, h := range hosts {
		_, err := e.owner.Exec(ctx, `INSERT INTO domains_index (hostname, store_id, is_primary) VALUES ($1, $2, $3)`, h, id, i == 0)
		require.NoError(t, err)
	}
	return id
}

func TestResolverByHostAndCache(t *testing.T) {
	ctx := context.Background()
	e := newResolverEnv(t)
	id := e.addStore(t, "demo", "active", "demo.sooquna.store", "shop.example.qa")

	for _, host := range []string{"demo.sooquna.store", "DEMO.sooquna.store:443", "shop.example.qa."} {
		sc, err := e.res.ByHost(ctx, host)
		require.NoError(t, err, host)
		assert.Equal(t, id, sc.ID)
		assert.Equal(t, "demo", sc.Handle)
		assert.Equal(t, tenancy.StatusActive, sc.Status)
		assert.Equal(t, "QAR", sc.Currency)
	}

	// Served from cache: a DB change is invisible until invalidated.
	_, err := e.owner.Exec(ctx, `UPDATE stores SET status = 'paused' WHERE id = $1`, id)
	require.NoError(t, err)
	sc, err := e.res.ByHost(ctx, "demo.sooquna.store")
	require.NoError(t, err)
	assert.Equal(t, tenancy.StatusActive, sc.Status)

	require.NoError(t, e.res.InvalidateStore(ctx, id))
	sc, err = e.res.ByHost(ctx, "demo.sooquna.store")
	require.NoError(t, err)
	assert.Equal(t, tenancy.StatusPaused, sc.Status)

	// Unknown hosts are negatively cached.
	_, err = e.res.ByHost(ctx, "nobody.sooquna.store")
	assert.ErrorIs(t, err, tenancy.ErrStoreNotFound)
	_, err = e.owner.Exec(ctx, `INSERT INTO domains_index (hostname, store_id) VALUES ('nobody.sooquna.store', $1)`, id)
	require.NoError(t, err)
	_, err = e.res.ByHost(ctx, "nobody.sooquna.store")
	assert.ErrorIs(t, err, tenancy.ErrStoreNotFound, "negative cache entry should still apply")
	require.NoError(t, e.res.InvalidateHost(ctx, "nobody.sooquna.store"))
	sc, err = e.res.ByHost(ctx, "nobody.sooquna.store")
	require.NoError(t, err)
	assert.Equal(t, id, sc.ID)

	// Invalid hosts never reach the DB.
	_, err = e.res.ByHost(ctx, "127.0.0.1")
	assert.ErrorIs(t, err, tenancy.ErrStoreNotFound)
}

func TestResolverByID(t *testing.T) {
	ctx := context.Background()
	e := newResolverEnv(t)
	id := e.addStore(t, "byid", "trial")
	sc, err := e.res.ByID(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "byid", sc.Handle)
	_, err = e.res.ByID(ctx, uuid.New())
	assert.ErrorIs(t, err, tenancy.ErrStoreNotFound)
	_, err = e.res.ByID(ctx, uuid.Nil)
	assert.ErrorIs(t, err, tenancy.ErrStoreNotFound)
}

func TestStorefrontMiddleware(t *testing.T) {
	e := newResolverEnv(t)
	e.addStore(t, "open", "active", "open.sooquna.store")
	e.addStore(t, "frozen", "frozen", "frozen.sooquna.store")
	e.addStore(t, "closed", "closed", "closed.sooquna.store")
	e.addStore(t, "new", "provisioning", "new.sooquna.store")

	r := httpx.NewRouter("test", e.log, httpx.NewHealth())
	r.With(tenancy.StorefrontMiddleware(e.res)).Get("/", func(w http.ResponseWriter, r *http.Request) {
		sc, ok := tenancy.FromContext(r.Context())
		require.True(t, ok)
		httpx.Logger(r.Context()).InfoContext(r.Context(), "rendered")
		_, _ = w.Write([]byte(sc.Handle))
	})

	tests := []struct {
		host string
		code int
		body string
	}{
		{"open.sooquna.store", http.StatusOK, "open"},
		{"frozen.sooquna.store", http.StatusOK, "frozen"}, // renderer shows password page
		{"closed.sooquna.store", http.StatusNotFound, ""},
		{"new.sooquna.store", http.StatusNotFound, ""},
		{"unknown.sooquna.store", http.StatusNotFound, ""},
		{"10.0.0.1", http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Host = tt.host
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		assert.Equal(t, tt.code, rec.Code, tt.host)
		if tt.body != "" {
			assert.Equal(t, tt.body, rec.Body.String(), tt.host)
		}
	}
	// store_id is resolved by an inner middleware but must reach the access log too.
	checked := 0
	for _, line := range strings.Split(e.logs.String(), "\n") {
		if strings.Contains(line, `"msg":"http request"`) && strings.Contains(line, `"status":200`) {
			assert.Contains(t, line, `"store_id"`, "access log line lacks store_id: %s", line)
			checked++
		}
	}
	assert.Equal(t, 2, checked, "expected access log lines for the two 200 responses")
}

type fakeMembers map[uuid.UUID]bool

func (f fakeMembers) CanAccessStore(_ context.Context, id uuid.UUID) (bool, error) { return f[id], nil }

func TestAdminMiddleware(t *testing.T) {
	e := newResolverEnv(t)
	mine := e.addStore(t, "mine", "active")
	other := e.addStore(t, "other", "active")
	closed := e.addStore(t, "gone", "closed")
	members := fakeMembers{mine: true, closed: true}

	r := chi.NewRouter()
	r.With(tenancy.AdminMiddleware(e.res, members)).Get("/stores/{store_id}/ping", func(w http.ResponseWriter, r *http.Request) {
		sc, _ := tenancy.FromContext(r.Context())
		_, _ = w.Write([]byte(sc.Handle))
	})

	tests := []struct {
		path string
		code int
	}{
		{"/stores/" + mine.String() + "/ping", http.StatusOK},
		{"/stores/" + other.String() + "/ping", http.StatusNotFound},  // not a member: indistinguishable from missing
		{"/stores/" + closed.String() + "/ping", http.StatusNotFound}, // closed
		{"/stores/" + uuid.NewString() + "/ping", http.StatusNotFound},
		{"/stores/not-a-uuid/ping", http.StatusNotFound},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tt.path, nil))
		assert.Equal(t, tt.code, rec.Code, tt.path)
	}
}

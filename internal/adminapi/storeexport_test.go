package adminapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/storeexport"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/s3test"
)

// The owner downloads the whole store (specs 34 §5): every exported table as
// JSON lines and CSV, without credentials.
func TestStoreExport(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	e.svc.StoreExport.SetStorage(storage.New(s3test.New(t)))
	e.createProduct(tshirt("Export Tee"))
	status, out := e.do(stepped(e.ownerID), http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Mona", "email": "mona@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	e.enable("tap", map[string]any{"enabled": true, "test_mode": true, "credentials": map[string]string{"secret_key": "sk_test_tap_SECRET"}})
	_, app := e.do(stepped(e.ownerID), http.MethodPost, e.store("/apps"), map[string]any{"name": "ERP", "scopes": []string{"read_products"}})
	token := app["tokens"].([]any)[0].(map[string]any)["value"].(string)

	// Owner only, with a fresh second factor.
	staff := e.addStaff("all@example.com", map[string]any{"role_key": "admin"})
	status, out = e.do(stepped(staff), http.MethodPost, e.store("/store-exports"), nil)
	assert.Equal(t, http.StatusForbidden, status, "staff can't export the store: %v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/store-exports"), nil)
	assert.Equal(t, http.StatusForbidden, status, "step-up needed: %v", out)
	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/store-exports"), nil)
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	jobID := out["job_id"].(string)

	var raw []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT args FROM river_job WHERE kind = 'store.export' ORDER BY id DESC LIMIT 1`).Scan(&raw))
	var a storeexport.Args
	require.NoError(t, json.Unmarshal(raw, &a))
	w := &storeexport.Worker{Export: e.svc.StoreExport, Runner: shell.Runner{TDB: e.tdb, RC: e.rc},
		Stores: tenancy.NewResolver(e.tdb.Pool(), e.rc, slog.New(slog.DiscardHandler))}
	require.NoError(t, w.Work(ctx, &river.Job[storeexport.Args]{Args: a}))
	status, job := e.do(plain(e.ownerID), http.MethodGet, e.store("/jobs/"+jobID), nil)
	require.Equal(t, http.StatusOK, status, "%v", job)
	require.Equal(t, "succeeded", job["status"], "%v", job)

	status, out = e.do(stepped(e.ownerID), http.MethodGet, e.store("/store-exports/"+jobID+"/download"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	res, err := http.Get(out["url"].(string)) //nolint:noctx // test download from the local S3
	require.NoError(t, err)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	require.NoError(t, err)
	files := map[string]string{}
	var all strings.Builder
	for _, f := range zr.File {
		rc, err := f.Open()
		require.NoError(t, err)
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
		all.Write(b)
	}
	assert.Contains(t, files, "README.txt")
	assert.Contains(t, files["data/products.jsonl"], "Export Tee")
	assert.Contains(t, files["csv/products.csv"], "Export Tee")
	assert.Contains(t, files["data/customers.jsonl"], "mona@example.com")
	assert.Contains(t, files, "data/audit_events.jsonl", "the activity log is the merchant's")
	assert.Contains(t, files["data/payment_providers.jsonl"], `"provider":"tap"`)
	assert.NotContains(t, files["data/payment_providers.jsonl"], "credentials_enc")
	assert.NotContains(t, files, "data/api_tokens.jsonl", "no tokens")
	assert.NotContains(t, files, "data/customer_sessions.jsonl")
	assert.NotContains(t, all.String(), "sk_test_tap_SECRET")
	assert.NotContains(t, all.String(), token)
	assert.NotContains(t, files["data/products.jsonl"], "store_id")
}

package inventory

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/catalog"
	"github.com/ecom-platform/ecom/internal/media"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/storage"
	"github.com/ecom-platform/ecom/internal/tenancy"
	"github.com/ecom-platform/ecom/internal/testutil/pgtest"
	"github.com/ecom-platform/ecom/internal/testutil/s3test"
	"github.com/ecom-platform/ecom/internal/testutil/valkeytest"
)

type fullEnv struct {
	t     *testing.T
	ctx   context.Context
	inv   *Service
	cat   *catalog.Service
	media *media.Service
	owner *pgx.Conn
	loc   uuid.UUID
}

func newFullEnv(t *testing.T) *fullEnv {
	t.Helper()
	ctx := context.Background()
	pg := pgtest.New(t)
	app, err := db.Connect(ctx, pg.AppURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(app.Close)
	owner, err := pgx.Connect(ctx, pg.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := valkeytest.New(t)
	jc, err := jobs.NewInsertClient(app, log)
	require.NoError(t, err)
	tdb := db.NewTenantDB(app)
	ms := media.NewService(tdb, storage.New(s3test.New(t)), jc, rc, nil, log)
	inv := NewService(Config{}, tdb, app, jc, rc, nil, ms, log)
	cat := catalog.NewService(tdb, app, jc, rc, ms, log)
	cat.SetInventory(inv)

	storeID, loc := ids.New(), ids.New()
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'full', 'Full', 'active', 'QA', 'QAR')`, storeID)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO locations (store_id, id, name, position) VALUES ($1, $2, 'Doha', 1)`, storeID, loc)
	require.NoError(t, err)
	reqCtx := tenancy.NewContext(ctx, tenancy.StoreContext{ID: storeID, Handle: "full", Status: tenancy.StatusActive, Currency: "QAR"})
	reqCtx = authz.WithEffective(reqCtx, authz.Effective{StoreID: storeID, UserID: uuid.New(), Kind: "owner", Permissions: authz.All()})
	reqCtx = audit.WithActor(reqCtx, audit.Actor{Type: "user", ID: "test"})
	return &fullEnv{t: t, ctx: reqCtx, inv: inv, cat: cat, media: ms, owner: owner, loc: loc}
}

func (e *fullEnv) upload(data string) uuid.UUID {
	e.t.Helper()
	ticket, err := e.media.CreateUpload(e.ctx, media.UploadRequest{Filename: "q.csv", ContentType: "text/csv", Size: int64(len(data)), Purpose: "import"})
	require.NoError(e.t, err)
	req, err := http.NewRequestWithContext(e.t.Context(), ticket.Method, ticket.URL, strings.NewReader(data))
	require.NoError(e.t, err)
	for k, v := range ticket.Headers {
		req.Header.Set(k, v)
	}
	req.ContentLength = int64(len(data))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	resp.Body.Close()
	require.Equal(e.t, http.StatusOK, resp.StatusCode)
	a, err := e.media.CompleteUpload(e.ctx, ticket.UploadID)
	require.NoError(e.t, err)
	return a.ID
}

func (e *fullEnv) importProducts(data string) catalog.ImportResult {
	e.t.Helper()
	args := catalog.ImportArgs{Input: catalog.ImportInput{AssetID: e.upload(data)}, JobID: uuid.New()}
	res, err := catalog.RunImportForTest(e.ctx, e.cat, args)
	require.NoError(e.t, err)
	return res
}

func TestProductCSVImportsStock(t *testing.T) {
	e := newFullEnv(t)
	res := e.importProducts("Handle,Title,Option1 Name,Option1 Value,Variant SKU,Variant Price,Variant Inventory Qty\n" +
		"cap,Cap,Size,S,CAP-S,30,12\ncap,,,M,CAP-M,30,0\nmug,Mug,Title,Default Title,MUG,25,7\n")
	require.Equal(t, 2, res.Created, "%+v", res.Errors)
	rows, _, err := e.inv.List(e.ctx, ListFilter{LocationID: &e.loc})
	require.NoError(t, err)
	got := map[string]int{}
	for _, r := range rows {
		got[r.SKU] = r.Available
	}
	assert.Equal(t, map[string]int{"CAP-S": 12, "CAP-M": 0, "MUG": 7}, got)
}

func TestQuantityCSVRoundTrip(t *testing.T) {
	e := newFullEnv(t)
	e.importProducts("Handle,Title,Variant SKU,Variant Barcode,Variant Price\nmug,Mug,MUG,6290000000001,25\n")
	jsonResult := func(r ImportResult) string { b, _ := json.Marshal(r); return string(b) }

	csvData := "\ufeffSKU;Location;Available\nMUG;doha;40\nNOPE;Doha;1\nMUG;Mars;1\nMUG;Doha;-2\n"
	res, err := e.inv.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: e.upload(csvData), Mode: "set"}, JobID: uuid.New()}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated, jsonResult(res))
	assert.Equal(t, 3, res.Failed)
	require.Len(t, res.Errors, 3)
	assert.Equal(t, 3, res.Errors[0].Row, "spreadsheet row numbers")

	// Adjust mode by barcode.
	res, err = e.inv.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: e.upload("Barcode,Available\n6290000000001,-5\n"), Mode: "adjust"}, JobID: uuid.New()},
		func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated, jsonResult(res))

	var buf bytes.Buffer
	require.NoError(t, e.inv.ExportCSV(e.ctx, &buf, nil))
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(buf.String(), "\ufeff"))).ReadAll()
	require.NoError(t, err)
	require.Len(t, recs, 2)
	assert.Equal(t, []string{"MUG", "6290000000001", "Mug", "", "Doha", "35", "35", "0", "0", "0"}, recs[1])

	// The export imports back without changes.
	res, err = e.inv.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: e.upload(buf.String())}, JobID: uuid.New()}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 1, res.Updated, jsonResult(res))
	assert.Zero(t, res.Failed)
}

func TestPurchaseOrderPDF(t *testing.T) {
	const gotenberg = "http://127.0.0.1:53000"
	if resp, err := http.Get(gotenberg + "/health"); err != nil { //nolint:noctx // test probe
		t.Skip("gotenberg not running")
	} else {
		resp.Body.Close()
	}
	e := newFullEnv(t)
	e.inv.cfg.GotenbergURL = gotenberg
	e.importProducts("Handle,Title,Variant SKU,Variant Price\nabaya,عباية سوداء,AB-1,350\n")
	rows, _, err := e.inv.List(e.ctx, ListFilter{})
	require.NoError(t, err)
	po, err := e.inv.CreatePurchaseOrder(e.ctx, POInput{DestinationID: e.loc, Lines: []LineInput{{ItemID: rows[0].ItemID, Qty: 5, Cost: "120.00"}}})
	require.NoError(t, err)
	out, name, err := e.inv.PurchaseOrderPDF(e.ctx, po.ID)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(out, []byte("%PDF")), "a PDF")
	assert.Equal(t, "purchase-order-1001.pdf", name)
}

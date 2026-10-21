package catalog

import (
	"bytes"
	"context"
	"encoding/csv"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/s3test"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

type csvEnv struct {
	t     *testing.T
	ctx   context.Context
	svc   *Service
	media *media.Service
	store *storage.Store
}

func newCSVEnv(t *testing.T) *csvEnv {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	app, err := db.Connect(ctx, tdb.AppURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(app.Close)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := valkeytest.New(t)
	jc, err := jobs.NewInsertClient(app, log)
	require.NoError(t, err)
	st := storage.New(s3test.New(t))
	tenant := db.NewTenantDB(app)
	storeID := ids.New()
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'csv', 'CSV', 'active', 'QA', 'QAR')`, storeID)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO taxonomy_categories (id, level, name_en, full_name_en) VALUES ('aa', 1, 'Apparel & Accessories', 'Apparel & Accessories')`)
	require.NoError(t, err)
	reqCtx := tenancy.NewContext(ctx, tenancy.StoreContext{ID: storeID, Handle: "csv", Status: tenancy.StatusActive, Currency: "QAR"})
	reqCtx = authz.WithEffective(reqCtx, authz.Effective{StoreID: storeID, UserID: uuid.New(), Kind: "owner", Permissions: authz.All()})
	reqCtx = audit.WithActor(reqCtx, audit.Actor{Type: "user", ID: "test"})
	ms := media.NewService(tenant, st, jc, rc, nil, log)
	return &csvEnv{t: t, ctx: reqCtx, svc: NewService(tenant, app, jc, rc, ms, log), media: ms, store: st}
}

func (e *csvEnv) upload(data string) uuid.UUID {
	e.t.Helper()
	ticket, err := e.media.CreateUpload(e.ctx, media.UploadRequest{Filename: "products.csv", ContentType: "text/csv", Size: int64(len(data)), Purpose: "import"})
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

// A Sooquna export (BOM, quoted HTML, multi-row products) with Arabic.
const sooqunaCSV = "\ufeff" + `Handle,Title,Body (HTML),Vendor,Product Category,Type,Tags,Published,Option1 Name,Option1 Value,Option2 Name,Option2 Value,Variant SKU,Variant Grams,Variant Inventory Qty,Variant Inventory Policy,Variant Price,Variant Compare At Price,Variant Requires Shipping,Variant Taxable,Variant Barcode,Image Src,Image Position,Image Alt Text,Gift Card,SEO Title,SEO Description,Variant Weight Unit,Cost per item,Status
abaya-classic,عباية كلاسيكية,"<p>قماش <b>ناعم</b></p>",Dar Al Azyaa,Apparel & Accessories,Abayas,"black, نسائي",TRUE,Size,S,Color,Black,AB-S-BK,800,5,deny,350.00,420.00,TRUE,TRUE,,https://cdn.example.com/abaya-1.jpg,1,front,FALSE,Classic abaya,Soft fabric,kg,120.00,active
abaya-classic,,,,,,,,,M,,Black,AB-M-BK,850,3,continue,350.00,,TRUE,TRUE,,https://cdn.example.com/abaya-2.jpg,2,back,,,,kg,,
mug,Coffee Mug,,Acme,,Kitchen,,FALSE,Title,Default Title,,,MUG-1,300,10,deny,25,,TRUE,TRUE,6291234567890,,,,FALSE,,,kg,,draft
broken,Broken,,,,,,TRUE,Title,Default Title,,,BR-1,0,0,deny,abc,,TRUE,TRUE,,,,,FALSE,,,kg,,active
`

func TestImportSooqunaCSV(t *testing.T) {
	e := newCSVEnv(t)
	asset := e.upload(sooqunaCSV)

	p, err := e.svc.PreviewImport(e.ctx, asset)
	require.NoError(t, err)
	assert.Equal(t, 4, p.Total)
	assert.Equal(t, 3, p.Products)
	assert.Empty(t, p.Problems)
	assert.Equal(t, "handle", p.Columns[0].Field, "BOM stripped from the first header")

	res, err := e.svc.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: asset}, JobID: uuid.New()}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 2, res.Created)
	assert.Equal(t, 1, res.Failed)
	require.Len(t, res.Errors, 1)
	assert.Equal(t, "broken", res.Errors[0].Handle)
	assert.Equal(t, 5, res.Errors[0].Row, "spreadsheet row number (header = row 1)")
	assert.Equal(t, 2, res.Images)
	assert.NotEmpty(t, res.ErrorsFile)
	assert.Contains(t, res.Notes[0], "Inventory")

	list, _, err := e.svc.ListProducts(e.ctx, ProductFilter{Query: "عباية"})
	require.NoError(t, err)
	require.Len(t, list, 1)
	abaya, err := e.svc.Get(e.ctx, list[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "abaya-classic", abaya.Handle)
	assert.Equal(t, []string{"Size", "Color"}, []string{abaya.Options[0].Name, abaya.Options[1].Name})
	require.Len(t, abaya.Variants, 2)
	assert.Equal(t, "S / Black", abaya.Variants[0].Title)
	assert.Equal(t, "350.00", abaya.Variants[0].Price)
	assert.Equal(t, "420.00", *abaya.Variants[0].CompareAtPrice)
	assert.Equal(t, "120.00", *abaya.Variants[0].Cost)
	assert.Equal(t, int32(850), abaya.Variants[1].WeightGrams)
	assert.Equal(t, "continue", abaya.Variants[1].InventoryPolicy)
	assert.ElementsMatch(t, []string{"black", "نسائي"}, abaya.Tags)
	assert.Equal(t, "aa", *abaya.CategoryID)
	assert.Len(t, abaya.Media, 2)
	assert.Equal(t, "front", abaya.Media[0].Alt)

	mug, _, err := e.svc.ListProducts(e.ctx, ProductFilter{Query: "mug"})
	require.NoError(t, err)
	require.Len(t, mug, 1)
	assert.Equal(t, "draft", mug[0].Status)
	assert.False(t, mug[0].Published)

	// Errors file is downloadable as CSV.
	rc, err := e.store.Get(e.ctx, false, res.ErrorsFile)
	require.NoError(t, err)
	body, _ := io.ReadAll(rc)
	rc.Close()
	assert.Contains(t, string(body), "broken")

	// Re-import with updates: variant ids are kept, no duplicate images.
	firstVariant := abaya.Variants[0].ID
	updated := strings.Replace(sooqunaCSV, "350.00,420.00", "399.00,420.00", 1)
	res, err = e.svc.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: e.upload(updated), UpdateExisting: true}, JobID: uuid.New()}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 2, res.Updated)
	assert.Equal(t, 0, res.Images)
	abaya, err = e.svc.Get(e.ctx, abaya.ID)
	require.NoError(t, err)
	assert.Equal(t, firstVariant, abaya.Variants[0].ID)
	assert.Equal(t, "399.00", abaya.Variants[0].Price)
	assert.Len(t, abaya.Media, 2)

	// Without update_existing, existing handles are skipped.
	res, err = e.svc.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: asset}, JobID: uuid.New()}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 2, res.Skipped)
}

func TestExportRoundTrip(t *testing.T) {
	e := newCSVEnv(t)
	res, err := e.svc.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: e.upload(sooqunaCSV)}, JobID: uuid.New()}, func(int) error { return nil })
	require.NoError(t, err)
	require.Equal(t, 2, res.Created)

	out, err := e.svc.runExport(e.ctx, ExportArgs{Store: jobs.Store{ID: current(e.ctx).ID}, JobID: uuid.New(), Input: ExportInput{Excel: true}}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 2, out.Products)
	rc, err := e.store.Get(e.ctx, false, out.File)
	require.NoError(t, err)
	raw, _ := io.ReadAll(rc)
	rc.Close()
	require.True(t, bytes.HasPrefix(raw, []byte("\ufeff")), "Excel BOM")
	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\ufeff")))).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, exportHeader, rows[0])
	assert.Len(t, rows, 1+2+1, "abaya: 2 variant rows; mug: 1")
	joined := string(raw)
	assert.Contains(t, joined, "عباية كلاسيكية")
	assert.Contains(t, joined, "Default Title")

	// The export imports back cleanly (Sooquna layout both ways).
	again, err := e.svc.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: e.upload(string(raw)), UpdateExisting: true}, JobID: uuid.New()}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 2, again.Updated)
	assert.Zero(t, again.Failed, "%+v", again.Errors)
}

func TestCategoryID(t *testing.T) {
	assert.Equal(t, "aa-1-13", categoryID("gid://example/TaxonomyCategory/aa-1-13"))
	assert.Equal(t, "aa-1-13", categoryID("aa-1-13"))
	assert.Equal(t, "Apparel & Accessories > Clothing", categoryID("Apparel & Accessories > Clothing"))
}

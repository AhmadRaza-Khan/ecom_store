package mediaproc

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sooquna/sooquna/internal/media"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/s3test"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

func TestMain(m *testing.M) {
	if err := StartVips(); err != nil {
		panic(err)
	}
	code := m.Run()
	vips.Shutdown()
	os.Exit(code)
}

type fixedQuota int64

func (q fixedQuota) StorageBytes(context.Context, uuid.UUID) (int64, error) { return int64(q), nil }

type env struct {
	t       *testing.T
	svc     *media.Service
	proc    *Processor
	store   *storage.Store
	owner   *pgx.Conn
	plat    *pgxpool.Pool // sooquna_platform, for the cross-store workers
	ctx     context.Context
	storeID uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	app, err := db.Connect(ctx, tdb.AppURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(app.Close)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	plat, err := pgxpool.New(ctx, tdb.PlatformURL)
	require.NoError(t, err)
	t.Cleanup(plat.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := valkeytest.New(t)
	jc, err := jobs.NewInsertClient(app, log)
	require.NoError(t, err)
	st := storage.New(s3test.New(t))
	tenant := db.NewTenantDB(app)

	storeID := ids.New()
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'media', 'Media', 'active', 'QA', 'QAR')`, storeID)
	require.NoError(t, err)
	reqCtx := tenancy.NewContext(ctx, tenancy.StoreContext{ID: storeID, Handle: "media", Status: tenancy.StatusActive})
	reqCtx = authz.WithEffective(reqCtx, authz.Effective{StoreID: storeID, UserID: uuid.New(), Kind: "owner", Permissions: authz.All()})
	reqCtx = audit.WithActor(reqCtx, audit.Actor{Type: "user", ID: "test"})

	return &env{t: t, svc: media.NewService(tenant, st, jc, rc, nil, log),
		proc:  &Processor{TDB: tenant, Store: st, Jobs: jc, RC: rc, Fetcher: netsafe.New(netsafe.Options{}), Log: log},
		store: st, owner: owner, plat: plat, ctx: reqCtx, storeID: storeID}
}

// upload runs the browser part of the flow: ticket -> presigned PUT -> complete.
func (e *env) upload(data []byte, filename, declared, purpose string) (media.Asset, error) {
	e.t.Helper()
	ticket, err := e.svc.CreateUpload(e.ctx, media.UploadRequest{Filename: filename, ContentType: declared, Size: int64(len(data)), Purpose: purpose})
	if err != nil {
		return media.Asset{}, err
	}
	req, err := http.NewRequestWithContext(e.t.Context(), ticket.Method, ticket.URL, bytes.NewReader(data))
	require.NoError(e.t, err)
	for k, v := range ticket.Headers {
		req.Header.Set(k, v)
	}
	req.ContentLength = int64(len(data))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(e.t, http.StatusOK, resp.StatusCode, "presigned PUT: %s", body)
	return e.svc.CompleteUpload(e.ctx, ticket.UploadID)
}

func (e *env) process(id uuid.UUID) media.Asset {
	e.t.Helper()
	require.NoError(e.t, e.proc.process(e.ctx, e.storeID, id))
	a, err := e.svc.Get(e.ctx, id)
	require.NoError(e.t, err)
	return a
}

// fetched is a response whose body was read and closed.
type fetched struct {
	StatusCode int
	Header     http.Header
}

func (e *env) fetch(url string) (fetched, []byte) {
	e.t.Helper()
	req, _ := http.NewRequestWithContext(e.t.Context(), http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return fetched{StatusCode: resp.StatusCode, Header: resp.Header}, b
}

const secretMarker = "SECRET-GPS-MARKER-25.2854N"

// exifAPP1 builds an APP1 segment with ImageDescription (a marker we can
// search for), Orientation=6 (rotate 90) and a GPS IFD.
func exifAPP1() []byte {
	le := binary.LittleEndian
	var t bytes.Buffer
	t.WriteString("II*\x00")
	_ = binary.Write(&t, le, uint32(8))
	desc := secretMarker + "\x00"
	const entries = 3
	ifd0End := 8 + 2 + entries*12 + 4
	descOff := ifd0End
	gpsOff := descOff + len(desc)
	entry := func(tag, typ uint16, count, value uint32) {
		_ = binary.Write(&t, le, tag)
		_ = binary.Write(&t, le, typ)
		_ = binary.Write(&t, le, count)
		_ = binary.Write(&t, le, value)
	}
	_ = binary.Write(&t, le, uint16(entries))
	entry(0x010E, 2, uint32(len(desc)), uint32(descOff)) // ImageDescription
	entry(0x0112, 3, 1, 6)                               // Orientation: rotate 90 CW
	entry(0x8825, 4, 1, uint32(gpsOff))                  // GPS IFD pointer
	_ = binary.Write(&t, le, uint32(0))
	t.WriteString(desc)
	_ = binary.Write(&t, le, uint16(1))
	entry(0x0001, 2, 2, uint32('N')) // GPSLatitudeRef "N"
	_ = binary.Write(&t, le, uint32(0))

	payload := append([]byte("Exif\x00\x00"), t.Bytes()...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2)) //nolint:gosec // small
	return append(seg, payload...)
}

// noisyJPEG makes a large, poorly compressible JPEG with EXIF (GPS) metadata.
func noisyJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // test data
	for i := range img.Pix {
		img.Pix[i] = uint8(r.UintN(256)) //nolint:gosec // test data
	}
	for x := range w / 4 { // a red band so orientation is observable
		for y := range h {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}))
	b := buf.Bytes()
	return append(append(append([]byte{}, b[:2]...), exifAPP1()...), b[2:]...) // after SOI
}

// Acceptance (specs 24 §8): a 20MB JPEG with EXIF GPS is ready in < 8s, GPS is
// gone, widths are generated, and renditions are served with the right type
// and immutable caching.
func TestImagePipeline(t *testing.T) {
	e := newEnv(t)
	src := noisyJPEG(t, 5200, 3800)
	t.Logf("source JPEG: %.1f MB", float64(len(src))/(1<<20))
	require.Greater(t, len(src), 15<<20)
	require.Contains(t, string(src), secretMarker)

	a, err := e.upload(src, "beach photo.jpg", "image/jpeg", "product_media")
	require.NoError(t, err)
	assert.Equal(t, "processing", a.Status)

	start := time.Now()
	a = e.process(a.ID)
	took := time.Since(start)
	t.Logf("processed in %s", took)
	if !raceEnabled {
		assert.Less(t, took, 8*time.Second)
	}
	require.Equal(t, "ready", a.Status, "%v", a.Error)

	// EXIF orientation applied: the landscape source is stored portrait,
	// capped at MaxEdge (5200 x 3800 -> 2993 x 4096).
	assert.EqualValues(t, 2993, *a.Width)
	assert.EqualValues(t, MaxEdge, *a.Height)
	assert.NotNil(t, a.Blurhash)
	assert.Regexp(t, `^#[0-9a-f]{6}$`, *a.DominantColor)

	resp, orig := e.fetch(a.URL)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.NotContains(t, string(orig), secretMarker, "EXIF stripped from the public original")
	assert.NotContains(t, string(orig), "Exif\x00\x00", "no EXIF segment at all (GPS gone)")
	assert.Equal(t, "image/jpeg", resp.Header.Get("Content-Type"))

	var widths []int
	for _, v := range a.Variants {
		widths = append(widths, v.Width)
		assert.Equal(t, "webp", v.Format)
	}
	assert.Equal(t, WidthsFor(3800), widths)
	resp, body := e.fetch(a.Variants[0].URL)
	assert.Equal(t, "image/webp", resp.Header.Get("Content-Type"))
	assert.Equal(t, storage.ImmutableCache, resp.Header.Get("Cache-Control"))
	assert.Equal(t, "image/webp", media.Sniff(body))

	// AVIF follows asynchronously.
	job := &river.Job[media.AVIFArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 3},
		Args: media.AVIFArgs{Store: jobs.Store{ID: e.storeID}, AssetID: a.ID}}
	require.NoError(t, (&avifWorker{p: e.proc}).Work(e.ctx, job))
	a, err = e.svc.Get(e.ctx, a.ID)
	require.NoError(t, err)
	var avif int
	for _, v := range a.Variants {
		if v.Format == "avif" {
			avif++
			if avif == 1 {
				resp, body := e.fetch(v.URL)
				assert.Equal(t, "image/avif", resp.Header.Get("Content-Type"))
				assert.Equal(t, "image/avif", media.Sniff(body))
			}
		}
	}
	assert.Equal(t, len(widths), avif)

	u, err := e.svc.StorageUsage(e.ctx)
	require.NoError(t, err)
	assert.Greater(t, u.BytesUsed, int64(0))
}

func TestRejections(t *testing.T) {
	e := newEnv(t)
	code := func(err error) string { return errs.As(err).Code }

	// Renamed executable (specs 24 §8).
	_, err := e.upload(append([]byte("MZ\x90\x00\x03"), make([]byte, 2000)...), "photo.jpg", "image/jpeg", "library")
	assert.Equal(t, "type_mismatch", code(err))

	// HTML is never accepted, whatever it is called.
	_, err = e.upload([]byte("<!DOCTYPE html><html><script>steal()</script></html>"), "notes.txt", "text/plain", "library")
	assert.Equal(t, "type_mismatch", code(err))
	_, err = e.svc.CreateUpload(e.ctx, media.UploadRequest{Filename: "x.html", ContentType: "text/html", Size: 10, Purpose: "library"})
	assert.Equal(t, "type_not_allowed", code(err))

	// Declared image but actually a PDF.
	_, err = e.upload([]byte("%PDF-1.7\n%...."), "x.png", "image/png", "library")
	assert.Equal(t, "type_mismatch", code(err))

	// Too large for the kind, wrong purpose for the kind.
	_, err = e.svc.CreateUpload(e.ctx, media.UploadRequest{Filename: "big.jpg", ContentType: "image/jpeg", Size: 26 << 20, Purpose: "library"})
	assert.Equal(t, "file_too_large", code(err))
	_, err = e.svc.CreateUpload(e.ctx, media.UploadRequest{Filename: "a.pdf", ContentType: "application/pdf", Size: 10, Purpose: "product_media"})
	assert.Equal(t, "type_not_allowed", code(err))

	// Quota checked before any bytes are sent.
	limitedSvc := media.NewService(e.proc.TDB, e.store, e.proc.Jobs, e.proc.RC, fixedQuota(1024), e.proc.Log)
	_, err = limitedSvc.CreateUpload(e.ctx, media.UploadRequest{Filename: "a.jpg", ContentType: "image/jpeg", Size: 2048, Purpose: "library"})
	assert.Equal(t, "storage_quota_exceeded", code(err))
	assert.Contains(t, err.Error(), "Storage limit reached")

	// Without the permission for the purpose.
	limited := authz.WithEffective(e.ctx, authz.Effective{Kind: "staff", Permissions: []authz.Permission{authz.ProductsView}})
	_, err = e.svc.CreateUpload(limited, media.UploadRequest{Filename: "a.jpg", ContentType: "image/jpeg", Size: 10, Purpose: "library"})
	assert.Equal(t, "permission_denied", code(err))
}

func TestSVGIsSanitizedAndFilesAreDownloads(t *testing.T) {
	e := newEnv(t)
	a, err := e.upload([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10" onload="alert(1)"><script>alert(2)</script><rect width="10" height="10"/></svg>`),
		"logo.svg", "image/svg+xml", "library")
	require.NoError(t, err)
	a = e.process(a.ID)
	require.Equal(t, "ready", a.Status)
	_, body := e.fetch(a.URL)
	assert.NotContains(t, string(body), "script")
	assert.NotContains(t, string(body), "onload")
	assert.Contains(t, string(body), "<rect")

	f, err := e.upload([]byte("sku,title\nA1,قميص\n"), "تقرير.csv", "text/csv", "library")
	require.NoError(t, err)
	f = e.process(f.ID)
	resp, _ := e.fetch(f.URL)
	assert.Contains(t, resp.Header.Get("Content-Disposition"), "attachment", "documents never render inline")
	assert.Contains(t, resp.Header.Get("Content-Disposition"), "filename*=UTF-8''%D8%AA")
}

func TestPrivateDigitalFile(t *testing.T) {
	e := newEnv(t)
	a, err := e.upload([]byte("%PDF-1.4\n1 0 obj<<>>endobj\ntrailer<<>>\n%%EOF\n"), "ebook.pdf", "application/pdf", "digital")
	require.NoError(t, err)
	a = e.process(a.ID)
	require.Equal(t, "ready", a.Status)
	assert.False(t, a.Public)
	assert.Empty(t, a.URL, "private files have no public URL")
	url, err := e.svc.DownloadURL(e.ctx, a.ID)
	require.NoError(t, err)
	assert.Contains(t, url, "X-Amz-Signature")
	resp, body := e.fetch(url)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, strings.HasPrefix(string(body), "%PDF"))
}

func TestTransformEndpoint(t *testing.T) {
	e := newEnv(t)
	src := noisyJPEG(t, 1600, 1200)
	a, err := e.upload(src, "p.jpg", "image/jpeg", "library")
	require.NoError(t, err)
	a = e.process(a.ID)
	require.Equal(t, "ready", a.Status)

	signer := Signer{Key: []byte("0123456789abcdef0123456789abcdef")}
	h := &TransformHandler{TDB: e.proc.TDB, Store: e.store, Signer: signer}
	r := chi.NewRouter()
	h.Routes(r)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, path, nil))
		return rec
	}
	base := "/t/" + e.storeID.String() + "/" + a.ID.String() + "/"

	rec := get(base + "w600-h600-cc.webp")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "image/webp", rec.Header().Get("Content-Type"))
	assert.Equal(t, storage.ImmutableCache, rec.Header().Get("Cache-Control"))
	img, err := vips.NewImageFromBuffer(rec.Body.Bytes())
	require.NoError(t, err)
	assert.Equal(t, 600, img.Width())
	assert.Equal(t, 600, img.Height())
	img.Close()
	assert.Equal(t, http.StatusOK, get(base+"w600-h600-cc.webp").Code, "second hit served from storage")

	assert.Equal(t, http.StatusNotFound, get(base+"w605.webp").Code, "off-grid sizes need a signature")
	signed := signer.URL("", e.storeID, a.ID, Transform{Width: 605, Format: "jpg"})
	assert.Equal(t, http.StatusOK, get(signed).Code)
	assert.Equal(t, http.StatusNotFound, get(base+"w5000.webp").Code, "max 4096")
	assert.Equal(t, http.StatusNotFound, get(base+"w600.gif").Code)
	assert.Equal(t, http.StatusNotFound, get("/t/"+uuid.NewString()+"/"+a.ID.String()+"/w600.webp").Code, "other store")

	rec = get(base + "w640.webp")
	assert.Equal(t, http.StatusMovedPermanently, rec.Code, "pre-generated width")
	assert.Contains(t, rec.Header().Get("Location"), "/w640.webp")
}

func TestImportFromURLIsSSRFSafe(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"http://169.254.169.254/latest/meta-data/", "http://127.0.0.1:8080/x.jpg", "http://10.0.0.1/x.jpg"} {
		a, err := e.svc.ImportURL(e.ctx, u, "library")
		require.NoError(t, err)
		job := &river.Job[media.ImportArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 3},
			Args: media.ImportArgs{Store: jobs.Store{ID: e.storeID}, AssetID: a.ID, URL: u}}
		require.NoError(t, (&importWorker{p: e.proc}).Work(e.ctx, job))
		a, err = e.svc.Get(e.ctx, a.ID)
		require.NoError(t, err)
		assert.Equal(t, "failed", a.Status, u)
		require.NotNil(t, a.Error)
		assert.Contains(t, *a.Error, "not allowed", u)
	}
	_, err := e.svc.ImportURL(e.ctx, "file:///etc/passwd", "library")
	assert.Equal(t, "invalid_url", errs.As(err).Code)
}

func TestLibraryOperations(t *testing.T) {
	e := newEnv(t)
	a, err := e.upload(noisyJPEG(t, 400, 300), "shirt.jpg", "image/jpeg", "library")
	require.NoError(t, err)
	a = e.process(a.ID)

	list, more, err := e.svc.List(e.ctx, media.ListFilter{Query: "shir", Limit: 10})
	require.NoError(t, err)
	assert.False(t, more)
	require.Len(t, list, 1)
	_, _, err = e.svc.List(e.ctx, media.ListFilter{Kind: "video", Limit: 10})
	require.NoError(t, err)

	x, y := float32(0.25), float32(0.75)
	upd, err := e.svc.UpdateMeta(e.ctx, a.ID, media.MetaUpdate{Alt: "Blue shirt", AltTranslations: map[string]string{"ar": "قميص أزرق"},
		FocalX: &x, FocalY: &y, Version: a.Version})
	require.NoError(t, err)
	assert.Equal(t, "قميص أزرق", upd.AltTranslations["ar"])
	_, err = e.svc.UpdateMeta(e.ctx, a.ID, media.MetaUpdate{Alt: "stale", Version: a.Version})
	assert.Equal(t, "version_conflict", errs.As(err).Code)

	// Referenced files need force to delete.
	_, err = e.owner.Exec(e.t.Context(), `INSERT INTO asset_references (store_id, asset_id, ref_type, ref_id, field) VALUES ($1, $2, 'product', 'p1', 'media')`, e.storeID, a.ID)
	require.NoError(t, err)
	refs, err := e.svc.Usage(e.ctx, a.ID)
	require.NoError(t, err)
	assert.Equal(t, []media.Reference{{RefType: "product", RefID: "p1", Field: "media"}}, refs)
	assert.Equal(t, "asset_in_use", errs.As(e.svc.Delete(e.ctx, a.ID, false)).Code)
	u, err := e.svc.StorageUsage(e.ctx)
	require.NoError(t, err)
	require.Positive(t, u.BytesUsed)
	require.NoError(t, e.svc.Delete(e.ctx, a.ID, true))
	_, err = e.svc.Get(e.ctx, a.ID)
	assert.Equal(t, "asset_not_found", errs.As(err).Code)
	// The space is free at once, not after the nightly recount.
	u, err = e.svc.StorageUsage(e.ctx)
	require.NoError(t, err)
	assert.Zero(t, u.BytesUsed)

	// And the file goes for good: the purge removes its stored copies and
	// its row (nothing kept for 30 days).
	urls := []string{a.URL}
	for _, v := range a.Variants {
		urls = append(urls, v.URL)
	}
	require.Greater(t, len(urls), 1)
	resp, _ := e.fetch(urls[0])
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, (&PurgeWorker{Pool: e.plat, Store: e.store, Log: e.proc.Log}).Work(e.t.Context(), &river.Job[media.PurgeArgs]{}))
	for _, u := range urls {
		resp, _ := e.fetch(u)
		assert.NotEqual(t, http.StatusOK, resp.StatusCode, u)
	}
	var rows int
	require.NoError(t, e.owner.QueryRow(e.t.Context(), `SELECT count(*) FROM assets WHERE id = $1`, a.ID).Scan(&rows))
	assert.Zero(t, rows, "no row left behind")

	var n int
	require.NoError(t, e.owner.QueryRow(e.t.Context(), `SELECT count(*) FROM audit_events WHERE action IN ('asset.created','asset.updated','asset.deleted')`).Scan(&n))
	assert.Equal(t, 3, n)
}

// A deleted product picture that a past order shows keeps just the copy
// the order links to; one never sold goes completely.
func TestPurgeKeepsWhatOrdersShow(t *testing.T) {
	e := newEnv(t)
	ctx := e.t.Context()
	sold, err := e.upload(noisyJPEG(t, 900, 900), "sold.jpg", "image/jpeg", "product_media")
	require.NoError(t, err)
	sold = e.process(sold.ID)
	unsold, err := e.upload(noisyJPEG(t, 900, 900), "unsold.jpg", "image/jpeg", "product_media")
	require.NoError(t, err)
	unsold = e.process(unsold.ID)
	require.Greater(t, len(sold.Variants), 1)

	// An order sold the product with its 320px picture.
	shown := sold.Variants[1].URL
	orderID := ids.New()
	_, err = e.owner.Exec(ctx, `INSERT INTO orders (store_id, id, number, name, token, currency, subtotal, total) VALUES ($1, $2, 1001, '#1001', 'tok', 'QAR', 100, 100)`, e.storeID, orderID)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO order_lines (store_id, id, order_id, position, title, quantity, price, original_price, image) VALUES ($1, $2, $3, 1, 'Tee', 1, 100, 100, $4)`,
		e.storeID, ids.New(), orderID, shown)
	require.NoError(t, err)

	require.NoError(t, e.svc.Delete(e.ctx, sold.ID, true))
	require.NoError(t, e.svc.Delete(e.ctx, unsold.ID, true))
	require.NoError(t, (&PurgeWorker{Pool: e.plat, Store: e.store, Log: e.proc.Log}).Work(ctx, &river.Job[media.PurgeArgs]{}))

	status := func(u string) int { resp, _ := e.fetch(u); return resp.StatusCode }
	assert.Equal(t, http.StatusOK, status(shown), "the order's picture stays")
	assert.NotEqual(t, http.StatusOK, status(sold.URL), "the original goes")
	for _, v := range sold.Variants {
		if v.URL != shown {
			assert.NotEqual(t, http.StatusOK, status(v.URL), "other sizes go: %s", v.URL)
		}
	}
	assert.NotEqual(t, http.StatusOK, status(unsold.URL))
	for _, v := range unsold.Variants {
		assert.NotEqual(t, http.StatusOK, status(v.URL), "an unsold picture goes completely")
	}
	var rows int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM assets WHERE store_id = $1`, e.storeID).Scan(&rows))
	assert.Zero(t, rows, "no rows left")
	u, err := e.svc.StorageUsage(e.ctx)
	require.NoError(t, err)
	assert.Zero(t, u.BytesUsed, "the kept picture doesn't count")
}

func TestWidthsFor(t *testing.T) {
	assert.Equal(t, []int{160, 320, 480, 640}, WidthsFor(700))
	assert.Equal(t, Widths, WidthsFor(4000))
	assert.Equal(t, []int{90}, WidthsFor(90))
}

// Shopify exports carry multi-megapixel PNGs: the original is stored at most
// MaxEdge wide, scaled while loading, so renditions decode a bounded image.
func TestLargeOriginalIsCapped(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 6000, 400))
	for i := range img.Pix {
		img.Pix[i] = uint8(i % 251) //nolint:gosec // test data
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	info, err := Inspect(buf.Bytes())
	require.NoError(t, err)
	assert.Equal(t, 6000, info.Width)
	orig, err := Sanitized(buf.Bytes(), info)
	require.NoError(t, err)
	assert.Equal(t, "png", orig.Format)
	assert.Equal(t, MaxEdge, orig.Width)
	assert.Equal(t, 273, orig.Height, "aspect ratio kept")
}

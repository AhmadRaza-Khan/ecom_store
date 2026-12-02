package mediaproc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/sooquna/sooquna/internal/media"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	"github.com/sooquna/sooquna/internal/media/mediadb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/platform/storage"
)

// ---------- worker ----------

// Processor runs the media jobs. DB work happens in short store-scoped
// transactions; processing runs outside them so no connection is held open.
type Processor struct {
	TDB     *db.TenantDB
	Store   *storage.Store
	Jobs    *jobs.Client
	RC      redis.Cmdable
	Fetcher *netsafe.Client
	Log     *slog.Logger
	// Model3DURL is the 3D model service (deploy/model3d): optimizes GLBs,
	// renders posters, converts to USDZ. Optional (specs-v2/68).
	Model3DURL string
}

// Register adds the media workers.
func (p *Processor) Register(w *river.Workers) {
	river.AddWorker[media.ProcessArgs](w, &processWorker{p: p})
	river.AddWorker[media.AVIFArgs](w, &avifWorker{p: p})
	river.AddWorker[media.ImportArgs](w, &importWorker{p: p})
}

type processWorker struct {
	river.WorkerDefaults[media.ProcessArgs]
	p *Processor
}

func (w *processWorker) Timeout(*river.Job[media.ProcessArgs]) time.Duration { return 10 * time.Minute }

func (w *processWorker) Work(ctx context.Context, job *river.Job[media.ProcessArgs]) error {
	err := w.p.process(ctx, job.Args.ID, job.Args.AssetID)
	if err != nil && job.Attempt >= job.MaxAttempts {
		w.p.fail(ctx, job.Args.ID, job.Args.AssetID, err)
	}
	return err
}

// permanent wraps errors that retrying cannot fix (corrupt or hostile files).
type permanent struct{ error }

func (p *Processor) fail(ctx context.Context, storeID, assetID uuid.UUID, cause error) {
	msg := cause.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	_ = p.TDB.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := mediadb.New(tx).SetAssetProcessed(ctx, mediadb.SetAssetProcessedParams{
			ID: assetID, Status: mediadb.AssetStatusFailed, Error: &msg, Variants: []byte("[]"), ContentType: "application/octet-stream",
		})
		return err
	})
	media.Publish(ctx, p.RC, storeID, "asset.failed", assetID)
	p.Log.WarnContext(ctx, "media processing failed", slog.String("asset_id", assetID.String()), slog.Any("error", cause))
}

func (p *Processor) loadAsset(ctx context.Context, storeID, assetID uuid.UUID) (mediadb.Asset, error) {
	var a mediadb.Asset
	err := p.TDB.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		a, err = mediadb.New(tx).GetAsset(ctx, assetID)
		return err
	})
	return a, err
}

// generation is the immutable key prefix for one version of an asset's source.
func generation(storeID uuid.UUID, a mediadb.Asset) string {
	return storage.StoreKey(storeID, "files", a.ID.String(), "v"+strconv.Itoa(int(a.Version)))
}

func extFor(contentType string) string {
	switch contentType {
	case "image/jpeg":
		return "jpg"
	case "image/svg+xml":
		return "svg"
	case "video/quicktime":
		return "mov"
	case "model/gltf-binary":
		return "glb"
	case "model/vnd.usdz+zip":
		return "usdz"
	case "application/pdf":
		return "pdf"
	case "text/plain":
		return "txt"
	case "audio/mpeg":
		return "mp3"
	}
	if i := strings.LastIndexByte(contentType, '/'); i >= 0 {
		return contentType[i+1:]
	}
	return "bin"
}

func (p *Processor) process(ctx context.Context, storeID, assetID uuid.UUID) error {
	a, err := p.loadAsset(ctx, storeID, assetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted meanwhile
	}
	if err != nil {
		return err
	}
	if a.Status != mediadb.AssetStatusProcessing || a.StagingKey == nil {
		return nil // already processed (job retried after success)
	}
	rc, err := p.Store.Get(ctx, false, *a.StagingKey)
	if err != nil {
		return err
	}
	src, err := io.ReadAll(io.LimitReader(rc, a.SizeBytes+1))
	rc.Close()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(src)
	res := result{status: mediadb.AssetStatusReady, contentType: a.ContentType, size: int64(len(src)), checksum: hex.EncodeToString(sum[:])}
	gen := generation(storeID, a)

	switch {
	case !a.Public:
		err = p.storePrivate(ctx, storeID, a, src, &res)
	case a.ContentType == "image/svg+xml":
		err = p.storeSVG(ctx, gen, src, &res)
	case a.Kind == mediadb.AssetKindImage:
		err = p.storeImage(ctx, gen, src, &res)
	case a.Kind == mediadb.AssetKindVideo:
		err = p.storeVideo(ctx, gen, a, src, &res)
	case a.Kind == mediadb.AssetKindModel3d:
		err = p.storeModel(ctx, gen, a, src, &res)
	default:
		err = p.storeFile(ctx, gen, a, src, &res)
	}
	var perm permanent
	if errors.As(err, &perm) {
		p.fail(ctx, storeID, assetID, err)
		_ = p.Store.Delete(ctx, false, *a.StagingKey)
		return nil
	}
	if err != nil {
		return err
	}

	if err := p.finish(ctx, storeID, a, res); err != nil {
		return err
	}
	_ = p.Store.Delete(ctx, false, *a.StagingKey)
	media.Publish(ctx, p.RC, storeID, "asset.ready", assetID)
	return nil
}

type result struct {
	status        mediadb.AssetStatus
	key           string
	contentType   string
	size          int64
	width, height *int32
	durationMS    *int32
	dominant      *string
	blurhash      *string
	checksum      string
	variants      []media.Variant
	avif          bool
	model         *modelResult
}

func (p *Processor) finish(ctx context.Context, storeID uuid.UUID, a mediadb.Asset, res result) error {
	vars, _ := json.Marshal(res.variants)
	if res.variants == nil {
		vars = []byte("[]")
	}
	var extra int64
	for _, v := range res.variants {
		extra += v.Size
	}
	return p.TDB.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := mediadb.New(tx)
		if _, err := q.SetAssetProcessed(ctx, mediadb.SetAssetProcessedParams{
			ID: a.ID, Status: res.status, StorageKey: &res.key, Variants: vars, Width: res.width, Height: res.height,
			DurationMs: res.durationMS, DominantColor: res.dominant, Blurhash: res.blurhash, ChecksumSha256: &res.checksum,
			ContentType: res.contentType, SizeBytes: res.size,
		}); err != nil {
			return err
		}
		// Usage: the stored original may differ in size from the upload (sanitized).
		if err := q.AddUsage(ctx, mediadb.AddUsageParams{StoreID: storeID, Delta: res.size - a.SizeBytes + extra}); err != nil {
			return err
		}
		if res.model != nil {
			if err := saveModelMetadata(ctx, tx, a.ID, res.model); err != nil {
				return err
			}
		}
		if res.avif {
			_, err := jobs.InsertForStore(ctx, p.Jobs, tx, media.AVIFArgs{Store: jobs.Store{ID: storeID}, AssetID: a.ID}, nil)
			return err
		}
		return nil
	})
}

func (p *Processor) put(ctx context.Context, public bool, key string, data []byte, contentType, disposition string) error {
	cc := storage.ImmutableCache
	if !public {
		cc = "private, no-store"
	}
	return p.Store.Put(ctx, public, key, bytes.NewReader(data), int64(len(data)),
		storage.PutOptions{ContentType: contentType, CacheControl: cc, ContentDisposition: disposition})
}

func i32(v int) *int32 { x := int32(v); return &x } //nolint:gosec // image dimensions are bounded by maxPixels

func (p *Processor) storeImage(ctx context.Context, gen string, src []byte, res *result) error {
	info, err := Inspect(src)
	if err != nil {
		return permanent{err}
	}
	orig, err := Sanitized(src, info)
	if err != nil {
		return permanent{err}
	}
	res.key = gen + "/original." + orig.Format
	if err := p.put(ctx, true, res.key, orig.Data, orig.ContentType(), ""); err != nil {
		return err
	}
	res.contentType, res.size = orig.ContentType(), int64(len(orig.Data))
	res.width, res.height = i32(orig.Width), i32(orig.Height)
	res.dominant, res.blurhash = &info.DominantColor, &info.Blurhash
	if info.Animated {
		return nil // animated GIFs are served as-is
	}
	// Widths render and upload in parallel (libvips is thread-safe); the
	// original is a baseline JPEG so each decode uses fast shrink-on-load.
	widths := WidthsFor(orig.Width)
	variants := make([]media.Variant, len(widths))
	g, gctx := errgroup.WithContext(ctx)
	// Each rendition decodes the original; PNGs can't shrink on load, so
	// large ones render two at a time to stay within the worker's memory.
	g.SetLimit(4)
	if orig.Format == "png" && orig.Width*orig.Height > 4_000_000 {
		g.SetLimit(2)
	}
	for i, w := range widths {
		g.Go(func() error {
			r, err := Resized(orig.Data, w, 0, vips.InterestingNone, "webp")
			if err != nil {
				return permanent{err}
			}
			key := fmt.Sprintf("%s/w%d.webp", gen, w)
			if err := p.put(gctx, true, key, r.Data, r.ContentType(), ""); err != nil {
				return err
			}
			variants[i] = media.Variant{Width: r.Width, Height: r.Height, Format: "webp", Key: key, Size: int64(len(r.Data))}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	res.variants = append(res.variants, variants...)
	res.avif = true
	return nil
}

func (p *Processor) storeSVG(ctx context.Context, gen string, src []byte, res *result) error {
	clean, err := media.SanitizeSVG(src)
	if err != nil {
		return permanent{err}
	}
	res.key = gen + "/original.svg"
	res.size = int64(len(clean))
	if info, err := Inspect(clean); err == nil { // dimensions when librsvg is available
		res.width, res.height = i32(info.Width), i32(info.Height)
	}
	return p.put(ctx, true, res.key, clean, "image/svg+xml", "")
}

// storeVideo keeps the video as uploaded and adds a poster frame and duration
// when ffmpeg is installed (HLS transcoding is phase 2).
func (p *Processor) storeVideo(ctx context.Context, gen string, a mediadb.Asset, src []byte, res *result) error {
	res.key = gen + "/original." + extFor(a.ContentType)
	if err := p.put(ctx, true, res.key, src, a.ContentType, ""); err != nil {
		return err
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil
	}
	tmp, err := os.CreateTemp("", "media-*."+extFor(a.ContentType))
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(src); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()

	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	probeCmd := exec.CommandContext(pctx, "ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", //nolint:gosec // G204: fixed binary, our own temp file
		"stream=width,height:format=duration", "-of", "json", tmp.Name())
	if out, err := probeCmd.Output(); err == nil {
		var probe struct {
			Streams []struct{ Width, Height int } `json:"streams"`
			Format  struct {
				Duration string `json:"duration"`
			} `json:"format"`
		}
		if json.Unmarshal(out, &probe) == nil {
			if len(probe.Streams) > 0 {
				res.width, res.height = i32(probe.Streams[0].Width), i32(probe.Streams[0].Height)
			}
			if d, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil {
				res.durationMS = i32(int(d * 1000))
			}
		}
	}
	poster, err := exec.CommandContext(pctx, "ffmpeg", //nolint:gosec // G204: fixed binary, our own temp file "-v", "error", "-ss", "1", "-i", tmp.Name(),
		"-frames:v", "1", "-f", "image2pipe", "-vcodec", "mjpeg", "-").Output()
	if err != nil || len(poster) == 0 {
		poster, err = exec.CommandContext(pctx, "ffmpeg", //nolint:gosec // G204: fixed binary, our own temp file "-v", "error", "-i", tmp.Name(),
			"-frames:v", "1", "-f", "image2pipe", "-vcodec", "mjpeg", "-").Output() // shorter than 1s
	}
	if err != nil || len(poster) == 0 {
		p.Log.InfoContext(ctx, "video poster frame failed", slog.String("asset_id", a.ID.String()))
		return nil
	}
	r, err := Resized(poster, 1280, 0, vips.InterestingNone, "webp")
	if err != nil {
		return nil
	}
	key := gen + "/poster.webp"
	if err := p.put(ctx, true, key, r.Data, "image/webp", ""); err != nil {
		return err
	}
	res.variants = append(res.variants, media.Variant{Width: r.Width, Height: r.Height, Format: "poster", Key: key, Size: int64(len(r.Data))})
	return nil
}

// storeFile stores documents as downloads (never rendered inline: specs 24 §7)
// and adds a first-page preview for PDFs.
func (p *Processor) storeFile(ctx context.Context, gen string, a mediadb.Asset, src []byte, res *result) error {
	res.key = gen + "/original." + extFor(a.ContentType)
	if err := p.put(ctx, true, res.key, src, a.ContentType, storage.Attachment(a.Filename)); err != nil {
		return err
	}
	if a.ContentType == "application/pdf" {
		if r, err := Resized(src, 640, 0, vips.InterestingNone, "webp"); err == nil {
			key := gen + "/preview.webp"
			if err := p.put(ctx, true, key, r.Data, "image/webp", ""); err != nil {
				return err
			}
			res.variants = append(res.variants, media.Variant{Width: r.Width, Height: r.Height, Format: "preview", Key: key, Size: int64(len(r.Data))})
		}
	}
	return nil
}

// storePrivate keeps digital goods and imports in the private bucket. They are
// only reachable through short-lived signed URLs.
func (p *Processor) storePrivate(ctx context.Context, storeID uuid.UUID, a mediadb.Asset, src []byte, res *result) error {
	res.key = storage.StoreKey(storeID, a.Purpose, a.ID.String(), "v"+strconv.Itoa(int(a.Version)), "original."+extFor(a.ContentType))
	return p.put(ctx, false, res.key, src, a.ContentType, storage.Attachment(a.Filename))
}

// ---------- AVIF ----------

type avifWorker struct {
	river.WorkerDefaults[media.AVIFArgs]
	p *Processor
}

func (w *avifWorker) Timeout(*river.Job[media.AVIFArgs]) time.Duration { return 15 * time.Minute }

func (w *avifWorker) Work(ctx context.Context, job *river.Job[media.AVIFArgs]) error {
	p, storeID := w.p, job.Args.ID
	a, err := p.loadAsset(ctx, storeID, job.Args.AssetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.Status != mediadb.AssetStatusReady || a.StorageKey == nil || a.Width == nil {
		return nil
	}
	var existing []media.Variant
	_ = json.Unmarshal(a.Variants, &existing)
	for _, v := range existing {
		if v.Format == "avif" {
			return nil // already done
		}
	}
	rc, err := p.Store.Get(ctx, true, *a.StorageKey)
	if err != nil {
		return err
	}
	src, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return err
	}
	gen := path.Dir(*a.StorageKey)
	var added []media.Variant
	var size int64
	for _, width := range WidthsFor(int(*a.Width)) {
		r, err := Resized(src, width, 0, vips.InterestingNone, "avif")
		if err != nil {
			p.Log.InfoContext(ctx, "avif rendition skipped", slog.String("asset_id", a.ID.String()), slog.Any("error", err))
			return nil //nolint:nilerr // AVIF is optional: the WebP renditions remain
		}
		key := fmt.Sprintf("%s/w%d.avif", gen, width)
		if err := p.put(ctx, true, key, r.Data, "image/avif", ""); err != nil {
			return err
		}
		added = append(added, media.Variant{Width: r.Width, Height: r.Height, Format: "avif", Key: key, Size: int64(len(r.Data))})
		size += int64(len(r.Data))
	}
	raw, _ := json.Marshal(added)
	return p.TDB.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := mediadb.New(tx)
		if err := q.AddAssetVariants(ctx, mediadb.AddAssetVariantsParams{ID: a.ID, Added: raw}); err != nil {
			return err
		}
		return q.AddUsage(ctx, mediadb.AddUsageParams{StoreID: storeID, Delta: size})
	})
}

// ---------- import by URL ----------

type importWorker struct {
	river.WorkerDefaults[media.ImportArgs]
	p *Processor
}

func (w *importWorker) Work(ctx context.Context, job *river.Job[media.ImportArgs]) error {
	p, storeID := w.p, job.Args.ID
	a, err := p.loadAsset(ctx, storeID, job.Args.AssetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.Status != mediadb.AssetStatusUploading {
		return nil
	}
	purpose := media.Purposes[a.Purpose]
	body, _, err := p.Fetcher.Fetch(ctx, job.Args.URL, purpose.MaxBytes[mediadb.AssetKindImage])
	if err != nil {
		if errors.Is(err, netsafe.ErrBlocked) || errors.Is(err, netsafe.ErrTooLarge) || job.Attempt >= job.MaxAttempts {
			p.fail(ctx, storeID, a.ID, fmt.Errorf("import failed: %w", err))
			return nil
		}
		return err
	}
	sniffed := media.Sniff(body)
	if sniffed == "" || !purpose.Types[sniffed] || !purpose.Kinds[media.KindOf(sniffed)] {
		p.fail(ctx, storeID, a.ID, errors.New("import failed: unsupported file type"))
		return nil
	}
	staging := storage.StoreKey(storeID, "uploads", "import-"+a.ID.String())
	if err := p.put(ctx, false, staging, body, sniffed, ""); err != nil {
		return err
	}
	err = p.TDB.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := mediadb.New(tx)
		if _, err := q.ReplaceAssetSource(ctx, mediadb.ReplaceAssetSourceParams{ID: a.ID, Filename: a.Filename,
			ContentType: sniffed, SizeBytes: int64(len(body)), Kind: media.KindOf(sniffed), StagingKey: &staging}); err != nil {
			return err
		}
		return q.AddUsage(ctx, mediadb.AddUsageParams{StoreID: storeID, Delta: int64(len(body))})
	})
	if err != nil {
		return err
	}
	return p.process(ctx, storeID, a.ID)
}

// ---------- cleanup (cross-store, sooquna_platform pool) ----------

// CleanupWorker expires uploads never completed (24h), purges deleted files
// the purge job missed, and recomputes storage usage (specs 24 §7).
type CleanupWorker struct {
	river.WorkerDefaults[media.CleanupArgs]
	Pool  *pgxpool.Pool // sooquna_platform (bypasses RLS: every query filters by store_id)
	Store *storage.Store
	Log   *slog.Logger
}

func (w *CleanupWorker) Work(ctx context.Context, _ *river.Job[media.CleanupArgs]) error {
	q := mediadb.New(w.Pool)
	ups, err := q.ExpiredUploads(ctx, 500)
	if err != nil {
		return err
	}
	for _, u := range ups {
		if err := w.Store.Delete(ctx, false, u.StorageKey); err != nil {
			return err
		}
		if err := q.MarkUploadExpired(ctx, mediadb.MarkUploadExpiredParams{StoreID: u.StoreID, ID: u.ID}); err != nil {
			return err
		}
	}
	gone, _, err := purgeDeleted(ctx, w.Pool, w.Store, w.Log)
	if err != nil {
		return err
	}
	stores, err := q.StoresWithAssets(ctx)
	if err != nil {
		return err
	}
	for _, s := range stores {
		if err := q.RecomputeUsage(ctx, s); err != nil {
			return err
		}
	}
	if len(ups)+gone > 0 {
		w.Log.InfoContext(ctx, "media cleanup", slog.Int("expired_uploads", len(ups)), slog.Int("purged_assets", gone))
	}
	return nil
}

// PurgeWorker removes deleted files for good, right after they're deleted:
// their stored copies, then their rows (cross-store, sooquna_platform pool).
type PurgeWorker struct {
	river.WorkerDefaults[media.PurgeArgs]
	Pool  *pgxpool.Pool
	Store *storage.Store
	Log   *slog.Logger
}

func (w *PurgeWorker) Work(ctx context.Context, _ *river.Job[media.PurgeArgs]) error {
	q := mediadb.New(w.Pool)
	gone, stores, err := purgeDeleted(ctx, w.Pool, w.Store, w.Log)
	if err != nil {
		return err
	}
	for s := range stores {
		if err := q.RecomputeUsage(ctx, s); err != nil {
			return err
		}
	}
	if gone > 0 {
		w.Log.InfoContext(ctx, "media purge", slog.Int("purged_assets", gone))
	}
	return nil
}

// purgeDeleted deletes every deleted file's objects (original, resized
// copies, an upload never processed) and then its row, 200 at a time.
// Objects go first, so a failure leaves the row to retry, never an object
// nothing points at. The one exception is what past orders show: an order
// line keeps the link of the picture it was sold with (usually one small
// resized copy), so that copy stays, outside the storage count, and order
// pages never lose their pictures.
func purgeDeleted(ctx context.Context, conn mediadb.DBTX, st *storage.Store, log *slog.Logger) (int, map[uuid.UUID]bool, error) {
	q := mediadb.New(conn)
	n, stores := 0, map[uuid.UUID]bool{}
	for {
		gone, err := q.PurgeableAssets(ctx, 200)
		if err != nil {
			return n, stores, err
		}
		keep, err := soldPictures(ctx, conn, gone)
		if err != nil {
			return n, stores, err
		}
		purged := 0
		for _, a := range gone {
			var vars []media.Variant
			_ = json.Unmarshal(a.Variants, &vars)
			keys := make([]string, 0, len(vars)+1)
			if a.StorageKey != nil && !keep[*a.StorageKey] {
				keys = append(keys, *a.StorageKey)
			}
			for _, v := range vars {
				if !keep[v.Key] {
					keys = append(keys, v.Key)
				}
			}
			if err := st.Delete(ctx, a.Public, keys...); err != nil {
				return n, stores, err
			}
			if a.StagingKey != nil {
				if err := st.Delete(ctx, false, *a.StagingKey); err != nil {
					return n, stores, err
				}
			}
			if err := q.HardDeleteAsset(ctx, mediadb.HardDeleteAssetParams{StoreID: a.StoreID, ID: a.ID}); err != nil {
				// Still referenced: skip it rather than stop purging every
				// other store's files.
				if pe := (*pgconn.PgError)(nil); errors.As(err, &pe) && pe.Code == "23503" { // foreign_key_violation
					log.WarnContext(ctx, "media purge: deleted asset still referenced", slog.String("asset_id", a.ID.String()))
					continue
				}
				return n, stores, err
			}
			n++
			purged++
			stores[a.StoreID] = true
		}
		if len(gone) < 200 || purged == 0 {
			return n, stores, nil
		}
	}
}

// soldPictures returns the object keys among these files that order lines
// link to (an order line's image is the public URL: base + "/" + key).
func soldPictures(ctx context.Context, conn mediadb.DBTX, assets []mediadb.Asset) (map[string]bool, error) {
	byStore := map[uuid.UUID][]string{}
	for _, a := range assets {
		if !a.Public {
			continue // private files (digital goods, imports) are never order pictures
		}
		if a.StorageKey != nil {
			byStore[a.StoreID] = append(byStore[a.StoreID], *a.StorageKey)
		}
		var vars []media.Variant
		_ = json.Unmarshal(a.Variants, &vars)
		for _, v := range vars {
			byStore[a.StoreID] = append(byStore[a.StoreID], v.Key)
		}
	}
	keep := map[string]bool{}
	for store, keys := range byStore {
		patterns := make([]string, len(keys))
		for i, k := range keys {
			patterns[i] = "%/" + likeEscape(k)
		}
		rows, err := conn.Query(ctx, `SELECT DISTINCT image FROM order_lines WHERE store_id = $1 AND image LIKE ANY($2::text[])`, store, patterns)
		if err != nil {
			return nil, err
		}
		images, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, img := range images {
			for _, k := range keys {
				if strings.HasSuffix(img, "/"+k) {
					keep[k] = true
				}
			}
		}
	}
	return keep, nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// PurgeJob runs the purge every minute, for deletes that didn't queue one.
func PurgeJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return media.PurgeArgs{}, nil }, nil)
}

func CleanupJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return media.CleanupArgs{}, nil }, nil)
}

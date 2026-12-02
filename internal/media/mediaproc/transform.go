package mediaproc

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sooquna/sooquna/internal/media"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/sooquna/sooquna/internal/media/mediadb"
	"github.com/sooquna/sooquna/internal/media/mediaurl"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/storage"
)

// Transform and Signer live in mediaurl (pure Go) so binaries that only
// build media URLs, like the api, don't link libvips.
type (
	Transform = mediaurl.Transform
	Signer    = mediaurl.Signer
)

// ParseTransform parses "w600-h600-cc-s<sig>" and the extension.
func ParseTransform(params, format string) (Transform, error) {
	return mediaurl.ParseTransform(params, format)
}

// TransformHandler serves /t/{store_id}/{asset_id}/{params}.{fmt}: generated
// once, stored under the asset's derived/ prefix, served with immutable cache
// headers so the CDN keeps it forever.
type TransformHandler struct {
	TDB    *db.TenantDB
	Store  *storage.Store
	Signer Signer
	group  singleflight.Group
}

func (h *TransformHandler) Routes(r chi.Router) {
	r.Get("/t/{store_id}/{asset_id}/{file}", h.serve)
}

func (h *TransformHandler) serve(w http.ResponseWriter, r *http.Request) {
	storeID, err1 := uuid.Parse(chi.URLParam(r, "store_id"))
	assetID, err2 := uuid.Parse(chi.URLParam(r, "asset_id"))
	file := chi.URLParam(r, "file")
	ext := path.Ext(file)
	t, err3 := ParseTransform(strings.TrimSuffix(file, ext), strings.TrimPrefix(ext, "."))
	if err1 != nil || err2 != nil || err3 != nil || !h.Signer.Valid(storeID, assetID, t) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	ctx := r.Context()
	var a mediadb.Asset
	err := h.TDB.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		a, err = mediadb.New(tx).GetAsset(ctx, assetID)
		return err
	})
	if err != nil || !a.Public || a.Status != mediadb.AssetStatusReady || a.StorageKey == nil ||
		a.ContentType == "image/svg+xml" || a.ContentType == "image/gif" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// A 3D model or video is resized from its poster (specs-v2/68).
	srcKey := *a.StorageKey
	if a.Kind != mediadb.AssetKindImage {
		var vars []media.Variant
		_ = json.Unmarshal(a.Variants, &vars)
		i := slices.IndexFunc(vars, func(v media.Variant) bool { return v.Format == "poster" })
		if i < 0 || (a.Kind != mediadb.AssetKindModel3d && a.Kind != mediadb.AssetKindVideo) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		srcKey = vars[i].Key
	}

	// Plain widths that already exist are served from the pre-generated renditions.
	if t.Height == 0 && t.Crop == "" {
		var vars []media.Variant
		_ = json.Unmarshal(a.Variants, &vars)
		if i := slices.IndexFunc(vars, func(v media.Variant) bool { return v.Width == t.Width && v.Format == t.Format }); i >= 0 {
			http.Redirect(w, r, h.Store.PublicURL(vars[i].Key), http.StatusMovedPermanently)
			return
		}
	}

	key := path.Dir(*a.StorageKey) + "/derived/" + t.String() + "." + t.Format
	data, err, _ := h.group.Do(key, func() (any, error) { return h.render(ctx, srcKey, key, t) })
	if err != nil {
		http.Error(w, "could not render image", http.StatusUnprocessableEntity)
		return
	}
	out := data.([]byte)
	w.Header().Set("Content-Type", Rendition{Format: t.Format}.ContentType())
	w.Header().Set("Cache-Control", storage.ImmutableCache)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	_, _ = w.Write(out) //nolint:gosec // G705: image bytes with an explicit image/* type and nosniff
}

func (h *TransformHandler) render(ctx context.Context, srcKey, key string, t Transform) ([]byte, error) {
	if rc, err := h.Store.Get(ctx, true, key); err == nil {
		defer rc.Close()
		return io.ReadAll(rc)
	}
	rc, err := h.Store.Get(ctx, true, srcKey)
	if err != nil {
		return nil, err
	}
	src, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return nil, err
	}
	crop := vips.InterestingNone
	switch t.Crop {
	case "c":
		crop = vips.InterestingCentre
	case "a":
		crop = vips.InterestingAttention
	}
	r, err := Resized(src, t.Width, t.Height, crop, t.Format)
	if err != nil {
		return nil, err
	}
	if err := h.Store.Put(ctx, true, key, bytes.NewReader(r.Data), int64(len(r.Data)),
		storage.PutOptions{ContentType: r.ContentType(), CacheControl: storage.ImmutableCache}); err != nil {
		return nil, err
	}
	return r.Data, nil
}

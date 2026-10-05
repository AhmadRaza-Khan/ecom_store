package mediaproc

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/ecom-platform/ecom/internal/media"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/ecom-platform/ecom/internal/media/mediadb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/storage"
)

// Transform parameters (specs 24 §3): width, optional height and crop, bucketed
// to 10px steps up to 4096 so the cache can't be busted with arbitrary sizes.
// Off-grid sizes must carry an HMAC signature issued by our own templates.
type Transform struct {
	Width  int
	Height int
	Crop   string // "" (fit), "c" (centre), "a" (attention / smart)
	Format string // webp | avif | jpg
	Sig    string
}

const maxTransformDim = 4096

var errBadTransform = errors.New("media: invalid transform")

// String is the canonical params segment (without signature).
func (t Transform) String() string {
	s := "w" + strconv.Itoa(t.Width)
	if t.Height > 0 {
		s += "-h" + strconv.Itoa(t.Height)
	}
	if t.Crop != "" {
		s += "-c" + t.Crop
	}
	return s
}

// ParseTransform parses "w600-h600-cc-s<sig>" and the extension.
func ParseTransform(params, format string) (Transform, error) {
	t := Transform{Format: format}
	if format != "webp" && format != "avif" && format != "jpg" {
		return t, errBadTransform
	}
	for _, part := range strings.Split(params, "-") {
		if len(part) < 2 {
			return t, errBadTransform
		}
		val := part[1:]
		switch part[0] {
		case 'w', 'h':
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > maxTransformDim {
				return t, errBadTransform
			}
			if part[0] == 'w' {
				t.Width = n
			} else {
				t.Height = n
			}
		case 'c':
			if val != "c" && val != "a" {
				return t, errBadTransform
			}
			t.Crop = val
		case 's':
			t.Sig = val
		default:
			return t, errBadTransform
		}
	}
	if t.Width == 0 || (t.Crop != "" && t.Height == 0) {
		return t, errBadTransform
	}
	return t, nil
}

func (t Transform) onGrid() bool { return t.Width%10 == 0 && t.Height%10 == 0 }

// Signer issues and checks transform signatures.
type Signer struct{ Key []byte }

func (s Signer) sign(storeID, assetID uuid.UUID, t Transform) string {
	m := hmac.New(sha256.New, s.Key)
	fmt.Fprintf(m, "%s/%s/%s.%s", storeID, assetID, t.String(), t.Format)
	return hex.EncodeToString(m.Sum(nil))[:16]
}

// URL builds a transform URL on the media host, signing off-grid sizes.
func (s Signer) URL(baseURL string, storeID, assetID uuid.UUID, t Transform) string {
	params := t.String()
	if !t.onGrid() {
		params += "-s" + s.sign(storeID, assetID, t)
	}
	return fmt.Sprintf("%s/t/%s/%s/%s.%s", strings.TrimRight(baseURL, "/"), storeID, assetID, params, t.Format)
}

func (s Signer) valid(storeID, assetID uuid.UUID, t Transform) bool {
	if t.onGrid() {
		return true
	}
	return t.Sig != "" && hmac.Equal([]byte(t.Sig), []byte(s.sign(storeID, assetID, t)))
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
	if err1 != nil || err2 != nil || err3 != nil || !h.Signer.valid(storeID, assetID, t) {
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
	if err != nil || !a.Public || a.Status != mediadb.AssetStatusReady || a.Kind != mediadb.AssetKindImage ||
		a.StorageKey == nil || a.ContentType == "image/svg+xml" || a.ContentType == "image/gif" {
		http.Error(w, "not found", http.StatusNotFound)
		return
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
	data, err, _ := h.group.Do(key, func() (any, error) { return h.render(ctx, *a.StorageKey, key, t) })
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

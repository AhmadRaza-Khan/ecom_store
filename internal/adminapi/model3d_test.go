package adminapi

import (
	"context"

	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 3D models and AR (specs-v2/68): model media in the API and on the
// storefront, with the viewer loaded only where there's a model.

func TestModelMedia(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	own := plain(e.ownerID)
	asset := func(kind, ctype, key, variants string) string {
		id := uuid.New()
		_, err := e.owner.Exec(ctx, `INSERT INTO assets (store_id, id, kind, purpose, filename, content_type, size_bytes, public, status, storage_key, variants)
			VALUES ($1, $2, $3, 'product_media', 'f', $4, 10, true, 'ready', $5, $6)`, e.storeID, id, kind, ctype, key, variants)
		require.NoError(t, err)
		return id.String()
	}
	glb := asset("model3d", "model/gltf-binary", "s/m/original.glb",
		`[{"format":"glb","key":"s/m/optimized.glb","size":5},{"format":"usdz","key":"s/m/model.usdz","size":5},`+
			`{"format":"poster","width":1600,"height":1600,"key":"s/m/poster.webp","size":5},{"format":"webp","width":720,"height":720,"key":"s/m/poster-w720.webp","size":5}]`)
	_, err := e.owner.Exec(ctx, `INSERT INTO model_metadata (store_id, asset_id, vertices, triangles, file_size, optimized_size, dimensions, has_usdz, validation_report)
		VALUES ($1, $2, 1200, 800, 3000000, 700000, '{"x":0.4,"y":1.2,"z":0.3}', true, '{"valid":true,"warnings":["check it"]}')`, e.storeID, glb)
	require.NoError(t, err)
	usdz := asset("model3d", "model/vnd.usdz+zip", "s/u/original.usdz", "[]")
	video := asset("video", "video/mp4", "s/v/original.mp4", `[{"format":"poster","width":1280,"key":"s/v/poster.webp","size":5}]`)
	photo := asset("image", "image/jpeg", "s/p/original.jpg", "[]")

	p := e.createProduct(sized("Oak chair", "oak-chair"))
	pid := p["id"].(string)
	media := func(body map[string]any) (int, map[string]any) {
		return e.do(own, http.MethodPost, e.store("/products/"+pid+"/media"), body)
	}
	status, out := media(map[string]any{"asset_id": usdz})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a USDZ alone isn't a model: %v", out)
	status, out = media(map[string]any{"asset_id": photo, "usdz_asset_id": usdz})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "only models take a USDZ: %v", out)
	status, out = media(map[string]any{"asset_id": glb, "usdz_asset_id": photo})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	status, out = media(map[string]any{"asset_id": glb, "alt": "Oak chair in 3D", "usdz_asset_id": usdz})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	mid := out["id"].(string)
	assert.Equal(t, "model3d", out["kind"])
	m := out["model"].(map[string]any)
	assert.Contains(t, m["glb_url"], "s/m/optimized.glb", "viewers get the optimized file")
	assert.Contains(t, m["usdz_url"], "s/u/original.usdz", "the merchant's own USDZ first")
	assert.Contains(t, m["poster_url"], "s/m/poster.webp")
	assert.EqualValues(t, 1200, m["vertices"])
	assert.EqualValues(t, 700000, m["optimized_size"])
	assert.Equal(t, map[string]any{"x": 0.4, "y": 1.2, "z": 0.3}, m["dimensions"])
	assert.Equal(t, []any{"check it"}, m["warnings"])
	assert.Contains(t, out["preview"], "poster-w720.webp", "lists show the model's picture")
	status, out = media(map[string]any{"asset_id": video})
	require.Equal(t, http.StatusCreated, status, "%v", out)

	// The USDZ is "in use" by the product.
	var refs int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM asset_references WHERE asset_id = $1 AND ref_type = 'product'`, usdz).Scan(&refs))
	assert.Equal(t, 1, refs)

	// Storefront: a viewer with AR, the poster first, the loader once.
	s := e.storefront()
	status, body := s.page("/products/oak-chair")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "<model-viewer")
	assert.Contains(t, body, "optimized.glb")
	assert.Contains(t, body, `ios-src="`)
	assert.Contains(t, body, "original.usdz")
	assert.Contains(t, body, `slot="poster"`)
	assert.Contains(t, body, `ar-modes="webxr scene-viewer quick-look"`)
	assert.Equal(t, 1, strings.Count(body, "/loader.js"), "the viewer's loader, once")
	assert.NotContains(t, body, "model-viewer.min.js", "the viewer itself loads only when the model is seen")
	assert.Contains(t, body, `<video playsinline preload="none"`)
	assert.Contains(t, body, "poster.webp")

	// The loader and viewer are served from the platform, cached for good.
	i := strings.Index(body, "/cdn/sooquna/3d/")
	require.Positive(t, i)
	base := body[i : i+strings.Index(body[i:], "loader.js")]
	for _, f := range []string{"loader.js", "model-viewer.min.js", "draco/draco_decoder.wasm"} {
		res, data := s.do(http.MethodGet, base+f, "", nil)
		require.Equal(t, http.StatusOK, res.StatusCode, f)
		assert.Contains(t, res.Header.Get("Cache-Control"), "immutable")
		assert.NotEmpty(t, data)
	}
	res, _ := s.do(http.MethodGet, base+"LICENSE-three", "", nil)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)

	// A product without a model loads none of it.
	e.createProduct(sized("Plain chair", "plain-chair"))
	_, body = s.page("/products/plain-chair")
	assert.NotContains(t, body, "model-viewer")

	// Removing the USDZ leaves the converted one.
	status, _ = e.do(own, http.MethodPatch, e.store("/products/"+pid+"/media/"+mid), map[string]any{"alt": "Oak chair", "usdz_asset_id": ""})
	require.Equal(t, http.StatusNoContent, status)
	got, _ := e.getProduct(pid)
	m = got["media"].([]any)[0].(map[string]any)["model"].(map[string]any)
	assert.Contains(t, m["usdz_url"], "s/m/model.usdz")
	assert.Nil(t, m["usdz_asset_id"])
}

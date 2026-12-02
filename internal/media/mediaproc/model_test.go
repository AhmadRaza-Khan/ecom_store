package mediaproc

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/testutil/glbtest"
)

func TestInspectGLB(t *testing.T) {
	info, err := InspectGLB(glbtest.Cube(glbtest.Options{Size: 0.5, Scale: []float64{1, 2, 1}, Translation: []float64{3, 0, 0}}))
	require.NoError(t, err)
	assert.True(t, info.Report.Valid)
	assert.EqualValues(t, 8, info.Vertices)
	assert.EqualValues(t, 12, info.Triangles)
	require.NotNil(t, info.Dimensions)
	assert.InDeltaSlice(t, []float64{0.5, 1, 0.5}, info.Dimensions[:], 1e-6, "scale applies; translation doesn't change size")

	// A quarter turn about Y swaps x and z.
	info, err = InspectGLB(glbtest.Cube(glbtest.Options{Size: 1, Extra: map[string]any{
		"nodes": []any{map[string]any{"mesh": 0, "scale": []float64{2, 1, 1}, "rotation": glbtest.Quarter}}}}))
	require.NoError(t, err)
	assert.InDeltaSlice(t, []float64{1, 1, 2}, info.Dimensions[:], 1e-6)

	info, err = InspectGLB(glbtest.Cube(glbtest.Options{Size: 300}))
	require.NoError(t, err)
	assert.Contains(t, info.Report.Warnings[0], "check its units")

	bad := map[string][]byte{
		"not a glb":         []byte("PK\x03\x04 nope nope nope nope"),
		"truncated":         glbtest.Cube(glbtest.Options{})[:100],
		"external buffer":   glbtest.Cube(glbtest.Options{Extra: map[string]any{"buffers": []any{map[string]any{"byteLength": 168, "uri": "https://evil.example/data.bin"}}}}),
		"external texture":  glbtest.Cube(glbtest.Options{Extra: map[string]any{"images": []any{map[string]any{"uri": "tex.png"}}}}),
		"unknown extension": glbtest.Cube(glbtest.Options{Extra: map[string]any{"extensionsRequired": []string{"VENDOR_magic"}}}),
		"view out of range": glbtest.Cube(glbtest.Options{Extra: map[string]any{"bufferViews": []any{map[string]any{"buffer": 0, "byteLength": 9999}}}}),
		"loop":              glbtest.Cube(glbtest.Options{Extra: map[string]any{"nodes": []any{map[string]any{"mesh": 0, "children": []int{0}}}}}),
		"no geometry":       glbtest.Cube(glbtest.Options{Extra: map[string]any{"meshes": []any{map[string]any{"primitives": []any{}}}}}),
	}
	for name, b := range bad {
		info, err := InspectGLB(b)
		assert.Error(t, err, name)
		assert.False(t, info.Report.Valid, name)
	}
}

func TestCheckUSDZ(t *testing.T) {
	require.NoError(t, checkUSDZ(glbtest.USDZ()))
	assert.Equal(t, "model/vnd.usdz+zip", media.Sniff(glbtest.USDZ()))
	assert.Error(t, checkUSDZ([]byte("PK\x03\x04garbage")))
}

// fakeModelService stands in for deploy/model3d.
func fakeModelService(t *testing.T, optimized []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	img := image.NewRGBA(image.Rect(0, 0, 400, 400))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(10, 10, color.RGBA{255, 0, 0, 255})
	var poster bytes.Buffer
	require.NoError(t, png.Encode(&poster, img))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if string(body[:4]) != "glTF" {
			http.Error(w, "not a glb", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/optimize":
			w.Header().Set("Content-Type", "model/gltf-binary")
			_, _ = w.Write(optimized)
		case "/poster":
			assert.Equal(t, "1600", r.URL.Query().Get("size"))
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(poster.Bytes())
		case "/usdz":
			w.Header().Set("Content-Type", "model/vnd.usdz+zip")
			_, _ = w.Write(glbtest.USDZ())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestModelPipeline(t *testing.T) {
	e := newEnv(t)
	big := glbtest.Cube(glbtest.Options{Size: 0.4, Pad: 200_000})

	// Without the model service: checked, measured and stored as uploaded.
	a, err := e.upload(big, "chair.glb", "model/gltf-binary", "product_media")
	require.NoError(t, err)
	assert.Equal(t, "model3d", a.Kind)
	a = e.process(a.ID)
	require.Equal(t, "ready", a.Status, "%v", a.Error)
	assert.Equal(t, "model/gltf-binary", a.ContentType)
	assert.Empty(t, a.Variants)
	res, body := e.fetch(a.URL)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "model/gltf-binary", res.Header.Get("Content-Type"))
	assert.Empty(t, res.Header.Get("Content-Disposition"), "the viewer loads it; not a download")
	assert.Len(t, body, len(big))
	var vertices, size int64
	var hasUSDZ bool
	var dims string
	require.NoError(t, e.owner.QueryRow(e.ctx, `SELECT vertices, file_size, has_usdz, dimensions::text FROM model_metadata WHERE asset_id = $1`, a.ID).
		Scan(&vertices, &size, &hasUSDZ, &dims))
	assert.EqualValues(t, 8, vertices)
	assert.EqualValues(t, len(big), size)
	assert.False(t, hasUSDZ)
	assert.JSONEq(t, `{"x":0.4,"y":0.4,"z":0.4}`, dims)

	// With it: an optimized copy, a poster at image widths, and a USDZ.
	srv, calls := fakeModelService(t, glbtest.Cube(glbtest.Options{Size: 0.4}))
	e.proc.Model3DURL = srv.URL
	a, err = e.upload(big, "chair.glb", "", "product_media")
	require.NoError(t, err)
	a = e.process(a.ID)
	require.Equal(t, "ready", a.Status)
	assert.EqualValues(t, 3, calls.Load())
	formats := map[string]int{}
	for _, v := range a.Variants {
		formats[v.Format]++
	}
	assert.Equal(t, 1, formats["glb"])
	assert.Equal(t, 1, formats["usdz"])
	assert.Equal(t, 1, formats["poster"])
	assert.Positive(t, formats["webp"])
	var opt int64
	var report string
	require.NoError(t, e.owner.QueryRow(e.ctx, `SELECT optimized_size, has_usdz, validation_report::text FROM model_metadata WHERE asset_id = $1`, a.ID).
		Scan(&opt, &hasUSDZ, &report))
	assert.Less(t, opt, int64(len(big)))
	assert.True(t, hasUSDZ)
	assert.Contains(t, report, `"optimized": true`)

	// A model service that fails leaves the model as uploaded, with a note.
	e.proc.Model3DURL = "http://127.0.0.1:1"
	a, err = e.upload(big, "chair.glb", "", "product_media")
	require.NoError(t, err)
	a = e.process(a.ID)
	assert.Equal(t, "ready", a.Status)
	require.NoError(t, e.owner.QueryRow(e.ctx, `SELECT validation_report::text FROM model_metadata WHERE asset_id = $1`, a.ID).Scan(&report))
	assert.Contains(t, report, "shown as uploaded")

	// A broken model fails with the reason; a USDZ is kept for iOS.
	a, err = e.upload(glbtest.Cube(glbtest.Options{Extra: map[string]any{"extensionsRequired": []string{"VENDOR_magic"}}}), "bad.glb", "", "product_media")
	require.NoError(t, err)
	a = e.process(a.ID)
	assert.Equal(t, "failed", a.Status)
	require.NotNil(t, a.Error)
	assert.Contains(t, *a.Error, "VENDOR_magic")
	a, err = e.upload(glbtest.USDZ(), "chair.usdz", "model/vnd.usdz+zip", "product_media")
	require.NoError(t, err)
	assert.Equal(t, "model3d", a.Kind)
	a = e.process(a.ID)
	assert.Equal(t, "ready", a.Status)
	assert.Equal(t, "model/vnd.usdz+zip", a.ContentType)
}

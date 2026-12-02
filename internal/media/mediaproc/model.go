package mediaproc

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/media/mediadb"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// 3D models (specs-v2/68). A GLB is checked and measured here (InspectGLB),
// stored as uploaded, and, when the model service is set up (MODEL3D_URL,
// deploy/model3d), optimized (meshopt geometry, textures at most 2048 px as
// WebP), given a poster image and converted to USDZ for iOS Quick Look.
// Without the service the model is shown as uploaded: the storefront viewer
// builds the USDZ on the phone and shows the product photo until it loads.

const (
	usdzType     = "model/vnd.usdz+zip"
	posterSize   = 1600
	maxUSDZBytes = 200 << 20 // unpacked
)

// modelResult is what finish stores in model_metadata.
type modelResult struct {
	info          ModelInfo
	fileSize      int64
	optimizedSize *int64
	hasUSDZ       bool
}

func (p *Processor) storeModel(ctx context.Context, gen string, a mediadb.Asset, src []byte, res *result) error {
	if a.ContentType == usdzType {
		if err := checkUSDZ(src); err != nil {
			return permanent{err}
		}
		res.key = gen + "/original.usdz"
		return p.put(ctx, true, res.key, src, usdzType, "")
	}
	info, err := InspectGLB(src)
	if err != nil {
		return permanent{err}
	}
	res.key = gen + "/original.glb"
	if err := p.put(ctx, true, res.key, src, "model/gltf-binary", ""); err != nil {
		return err
	}
	mr := &modelResult{info: info, fileSize: int64(len(src))}
	res.model = mr
	if p.Model3DURL == "" {
		return nil
	}
	serve := src
	warn := func(step string, err error) {
		p.Log.WarnContext(ctx, "3d model "+step+" failed", slog.String("asset_id", a.ID.String()), slog.Any("err", err))
		mr.info.Report.Warnings = append(mr.info.Report.Warnings, "couldn't "+step+" the model; it's shown as uploaded")
	}

	// Optimized copy: kept only when it's smaller and still a valid model.
	if opt, err := p.model3d(ctx, "/optimize", src, "model/gltf-binary"); err != nil {
		warn("optimize", err)
	} else if oi, err := InspectGLB(opt); err != nil || len(opt) >= len(src) {
		if err != nil {
			warn("optimize", err)
		}
	} else {
		key := gen + "/optimized.glb"
		if err := p.put(ctx, true, key, opt, "model/gltf-binary", ""); err != nil {
			return err
		}
		res.variants = append(res.variants, media.Variant{Format: "glb", Key: key, Size: int64(len(opt))})
		n := int64(len(opt))
		mr.optimizedSize = &n
		mr.info.Report.Optimized = true
		mr.info.Report.Extensions = oi.Report.Extensions
		serve = opt
	}

	// Poster: a square render, stored at the widths images get.
	if png, err := p.model3d(ctx, fmt.Sprintf("/poster?size=%d", posterSize), serve, "image/png"); err != nil {
		warn("render a picture of", err)
	} else if err := p.storePoster(ctx, gen, png, res); err != nil {
		var perm permanent
		if !errors.As(err, &perm) {
			return err
		}
		warn("render a picture of", err)
	}

	// USDZ for iPhone and iPad AR.
	if usdz, err := p.model3d(ctx, "/usdz", serve, usdzType); err != nil {
		warn("convert to USDZ", err)
	} else if err := checkUSDZ(usdz); err != nil {
		warn("convert to USDZ", err)
	} else {
		key := gen + "/model.usdz"
		if err := p.put(ctx, true, key, usdz, usdzType, ""); err != nil {
			return err
		}
		res.variants = append(res.variants, media.Variant{Format: "usdz", Key: key, Size: int64(len(usdz))})
		mr.hasUSDZ = true
	}
	return nil
}

// storePoster keeps the render as the poster (the transform server's source
// for other sizes) and at the standard widths as WebP.
func (p *Processor) storePoster(ctx context.Context, gen string, png []byte, res *result) error {
	full, err := Resized(png, posterSize, 0, vips.InterestingNone, "webp")
	if err != nil {
		return permanent{err}
	}
	key := gen + "/poster.webp"
	if err := p.put(ctx, true, key, full.Data, "image/webp", ""); err != nil {
		return err
	}
	res.variants = append(res.variants, media.Variant{Width: full.Width, Height: full.Height, Format: "poster", Key: key, Size: int64(len(full.Data))})
	for _, w := range WidthsFor(full.Width) {
		r, err := Resized(full.Data, w, 0, vips.InterestingNone, "webp")
		if err != nil {
			return permanent{err}
		}
		k := fmt.Sprintf("%s/poster-w%d.webp", gen, w)
		if err := p.put(ctx, true, k, r.Data, "image/webp", ""); err != nil {
			return err
		}
		res.variants = append(res.variants, media.Variant{Width: r.Width, Height: r.Height, Format: "webp", Key: k, Size: int64(len(r.Data))})
	}
	return nil
}

// model3d calls the model service: the GLB in, the result out.
func (p *Processor) model3d(ctx context.Context, path string, glb []byte, want string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.Model3DURL, "/")+path, bytes.NewReader(glb))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "model/gltf-binary")
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: MODEL3D_URL is operator configuration, not user input
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 120<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model service %s: %d %s", path, resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 200)])))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, want) {
		return nil, fmt.Errorf("model service %s: got %q, want %s", path, ct, want)
	}
	return body, nil
}

// checkUSDZ: a zip whose first entry is a USD layer, with no paths leaving
// the package and a bounded unpacked size.
func checkUSDZ(src []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		return errors.New("not a USDZ file")
	}
	if len(zr.File) == 0 || len(zr.File) > 10_000 {
		return errors.New("the USDZ file is empty or has too many parts")
	}
	first := strings.ToLower(zr.File[0].Name)
	if !strings.HasSuffix(first, ".usdc") && !strings.HasSuffix(first, ".usda") && !strings.HasSuffix(first, ".usd") {
		return errors.New("not a USDZ file: its first part isn't a USD scene")
	}
	var total uint64
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "/") || strings.Contains(f.Name, "..") {
			return errors.New("the USDZ file has an invalid path")
		}
		total += f.UncompressedSize64
		if total > maxUSDZBytes {
			return errors.New("the USDZ file unpacks to more than 200 MB")
		}
	}
	return nil
}

func saveModelMetadata(ctx context.Context, tx db.TenantTx, assetID uuid.UUID, m *modelResult) error {
	report, err := json.Marshal(m.info.Report)
	if err != nil {
		return err
	}
	var dims []byte
	if d := m.info.Dimensions; d != nil {
		dims, _ = json.Marshal(map[string]float64{"x": d[0], "y": d[1], "z": d[2]})
	}
	_, err = tx.Exec(ctx, `INSERT INTO model_metadata (store_id, asset_id, vertices, triangles, file_size, optimized_size, dimensions, has_usdz, validation_report)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (store_id, asset_id) DO UPDATE SET vertices = $3, triangles = $4, file_size = $5, optimized_size = $6,
			dimensions = $7, has_usdz = $8, validation_report = $9`,
		tx.StoreID(), assetID, m.info.Vertices, m.info.Triangles, m.fileSize, m.optimizedSize, dims, m.hasUSDZ, report)
	return err
}

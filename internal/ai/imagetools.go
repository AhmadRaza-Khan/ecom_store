package ai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // decode WebP sources

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

// Image tools (specs-v2/54 §2c): remove a product photo's background, put
// it on a clean background, or enlarge a small photo. Background removal is
// a self-hosted model (rembg) the worker calls; compositing and enlarging
// happen here. The result is a new file in the library; the original stays.
// No credits: nothing goes to the AI provider.

var (
	ImageOps          = []string{"remove_background", "replace_background", "enlarge"}
	BackgroundPresets = []string{"white", "light", "dark", "soft", "color"}
	reHexColor        = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	ErrImageToolsOff  = errs.Unavailable("image_tools_unavailable", "Background removal isn't set up on this platform yet.", nil)
)

const maxEnlargeSide = 4096

type ImageEdit struct {
	ID            uuid.UUID  `json:"id"`
	SourceAssetID uuid.UUID  `json:"source_asset_id"`
	Operation     string     `json:"operation"`
	Preset        string     `json:"preset"`
	Status        string     `json:"status"`
	ResultAssetID *uuid.UUID `json:"result_asset_id"`
	Error         string     `json:"error"`
	CreatedAt     time.Time  `json:"created_at"`
	FinishedAt    *time.Time `json:"finished_at"`
}

// ImageToolsStatus says which tools the platform offers.
func (s *Service) ImageToolsStatus() map[string]bool {
	return map[string]bool{"remove_background": s.ImageTools != "", "replace_background": s.ImageTools != "", "enlarge": true}
}

type ImageEditInput struct {
	AssetID   uuid.UUID `json:"asset_id"`
	Operation string    `json:"operation"`
	Preset    string    `json:"preset"` // backgrounds: white | light | dark | soft | color:#rrggbb
}

// StartImageEdit queues an edit of a library image.
func (s *Service) StartImageEdit(ctx context.Context, in ImageEditInput) (ImageEdit, error) {
	if err := authz.Require(ctx, authz.AIUse); err != nil {
		return ImageEdit{}, err
	}
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return ImageEdit{}, err
	}
	if !slices.Contains(ImageOps, in.Operation) {
		return ImageEdit{}, errs.Invalid("invalid_operation", "Choose what to do with the image.")
	}
	if in.Operation != "enlarge" && s.ImageTools == "" {
		return ImageEdit{}, ErrImageToolsOff
	}
	if in.Operation == "replace_background" {
		name, hex, _ := strings.Cut(in.Preset, ":")
		if !slices.Contains(BackgroundPresets, name) || (name == "color") != reHexColor.MatchString(hex) {
			return ImageEdit{}, errs.Invalid("invalid_preset", "Choose a background.")
		}
	} else {
		in.Preset = ""
	}
	if s.Media == nil {
		return ImageEdit{}, ErrImageToolsOff
	}
	a, err := s.Media.Get(ctx, in.AssetID)
	if err != nil {
		return ImageEdit{}, err
	}
	if a.Kind != "image" {
		return ImageEdit{}, errs.Invalid("not_an_image", "Choose an image.")
	}
	e, _ := authz.FromContext(ctx)
	var out ImageEdit
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var running int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM ai_image_edits WHERE status IN ('queued', 'running')`).Scan(&running); err != nil {
			return err
		}
		if running >= 5 {
			return errs.Conflict("image_edits_busy", "Several images are being edited already. Wait for them to finish.")
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO ai_image_edits (store_id, id, source_asset_id, operation, preset, created_by) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), id, in.AssetID, in.Operation, in.Preset, e.UserID); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.Jobs, tx, imageEditArgs{Store: jobs.Store{ID: tx.StoreID()}, EditID: id}, nil); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "ai.image_edit_started", ResourceType: "asset", ResourceID: in.AssetID.String(),
			Metadata: map[string]any{"operation": in.Operation, "preset": in.Preset}}); err != nil {
			return err
		}
		out, err = getImageEdit(ctx, tx, id)
		return err
	})
	return out, err
}

func getImageEdit(ctx context.Context, tx db.TenantTx, id uuid.UUID) (ImageEdit, error) {
	var e ImageEdit
	err := tx.QueryRow(ctx, `SELECT id, source_asset_id, operation, preset, status, result_asset_id, error, created_at, finished_at
		FROM ai_image_edits WHERE id = $1`, id).Scan(&e.ID, &e.SourceAssetID, &e.Operation, &e.Preset, &e.Status, &e.ResultAssetID, &e.Error,
		&e.CreatedAt, &e.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, errs.NotFound("image_edit_not_found", "Image edit not found.")
	}
	return e, err
}

// GetImageEdit returns an edit's status.
func (s *Service) GetImageEdit(ctx context.Context, id uuid.UUID) (ImageEdit, error) {
	if err := authz.Require(ctx, authz.AIUse); err != nil {
		return ImageEdit{}, err
	}
	var e ImageEdit
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		e, err = getImageEdit(ctx, tx, id)
		return err
	})
	return e, err
}

type imageEditArgs struct {
	jobs.Store
	EditID uuid.UUID `json:"edit_id"`
}

func (imageEditArgs) Kind() string { return "ai.image_edit" }
func (imageEditArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 2}
}

type imageEditWorker struct {
	river.WorkerDefaults[imageEditArgs]
	s *Service
}

func (w *imageEditWorker) Timeout(*river.Job[imageEditArgs]) time.Duration { return 5 * time.Minute }

func (w *imageEditWorker) Work(ctx context.Context, job *river.Job[imageEditArgs]) error {
	return w.s.RunImageEdit(ctx, job.Args.ID, job.Args.EditID)
}

// RunImageEdit does a queued edit (the job; tests call it directly).
func (s *Service) RunImageEdit(ctx context.Context, storeID, id uuid.UUID) error {
	var e ImageEdit
	var by *uuid.UUID
	err := s.Tenant.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		if e, err = getImageEdit(ctx, tx, id); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT created_by FROM ai_image_edits WHERE id = $1`, id).Scan(&by); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE ai_image_edits SET status = 'running' WHERE id = $1`, id)
		return err
	})
	if err != nil || e.Status == "done" || e.Status == "failed" {
		return err
	}
	finish := func(result *uuid.UUID, msg string) error {
		status := "done"
		if msg != "" {
			status = "failed"
		}
		return s.Tenant.WithStore(context.WithoutCancel(ctx), storeID, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE ai_image_edits SET status = $2, result_asset_id = $3, error = $4, finished_at = now() WHERE id = $1`,
				id, status, result, msg)
			return err
		})
	}
	if by == nil {
		return finish(nil, "The person who started this edit is no longer in the store.")
	}
	actx, err := s.workerContext(ctx, storeID, audit.Actor{Type: "user", ID: by.String()})
	if err != nil {
		return finish(nil, "The person who started this edit can't edit images any more.")
	}
	var src []byte
	var name string
	if err := s.Tenant.WithStore(actx, storeID, func(tx db.TenantTx) error {
		rc, a, err := s.Media.Open(actx, tx, e.SourceAssetID)
		if err != nil {
			return err
		}
		defer rc.Close()
		name = a.Filename
		src, err = io.ReadAll(io.LimitReader(rc, 40<<20))
		return err
	}); err != nil {
		return finish(nil, "The original image couldn't be read.")
	}
	out, ext, err := s.editImage(ctx, src, e.Operation, e.Preset)
	if err != nil {
		var te toolError
		if errors.As(err, &te) {
			return finish(nil, te.Message)
		}
		return err // the removal service failed: retried once
	}
	base := strings.TrimSuffix(name, pathExt(name))
	suffix := map[string]string{"remove_background": "no-background", "replace_background": "new-background", "enlarge": "enlarged"}[e.Operation]
	a, err := s.Media.ImportBytes(actx, "product_media", fmt.Sprintf("%s-%s.%s", base, suffix, ext), out)
	if err != nil {
		return finish(nil, "The edited image couldn't be saved: "+err.Error())
	}
	return finish(&a.ID, "")
}

func pathExt(name string) string {
	if i := strings.LastIndex(name, "."); i > 0 {
		return name[i:]
	}
	return ""
}

func (s *Service) editImage(ctx context.Context, src []byte, op, preset string) ([]byte, string, error) {
	switch op {
	case "remove_background":
		cut, err := s.removeBackground(ctx, src)
		return cut, "png", err
	case "replace_background":
		cut, err := s.removeBackground(ctx, src)
		if err != nil {
			return nil, "", err
		}
		img, err := png.Decode(bytes.NewReader(cut))
		if err != nil {
			return nil, "", toolError{Message: "The cut-out image couldn't be read."}
		}
		out := onBackground(img, preset)
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 92}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "jpg", nil
	case "enlarge":
		img, format, err := image.Decode(bytes.NewReader(src))
		if err != nil {
			return nil, "", toolError{Message: "This image type can't be enlarged here; use a JPG, PNG or WebP."}
		}
		b := img.Bounds()
		w, h := b.Dx()*2, b.Dy()*2
		if max(w, h) > maxEnlargeSide {
			f := float64(maxEnlargeSide) / float64(max(w, h))
			w, h = int(float64(w)*f), int(float64(h)*f)
		}
		if w <= b.Dx() {
			return nil, "", toolError{Message: "The image is already large; enlarging it wouldn't help."}
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, xdraw.Over, nil)
		var buf bytes.Buffer
		if format == "png" {
			err = png.Encode(&buf, dst)
			return buf.Bytes(), "png", err
		}
		err = jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 92})
		return buf.Bytes(), "jpg", err
	}
	return nil, "", toolError{Message: "Unknown operation."}
}

// removeBackground calls the rembg service (POST /api/remove, the image as
// "file"); it answers a PNG with a transparent background.
func (s *Service) removeBackground(ctx context.Context, src []byte) ([]byte, error) {
	if s.ImageTools == "" {
		return nil, toolError{Message: "Background removal isn't set up on this platform yet."}
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "image")
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(src); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(s.ImageTools, "/")+"/api/remove", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	client := s.imageClient
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("image tools: %w", err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, 80<<20))
	if err != nil {
		return nil, err
	}
	switch {
	case res.StatusCode >= 500:
		return nil, fmt.Errorf("image tools: status %d", res.StatusCode)
	case res.StatusCode != http.StatusOK:
		return nil, toolError{Message: "The background couldn't be removed from this image."}
	}
	return out, nil
}

// onBackground puts a cut-out on a background preset.
func onBackground(cut image.Image, preset string) image.Image {
	b := cut.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	name, hex, _ := strings.Cut(preset, ":")
	fill := func(c color.Color) { xdraw.Draw(dst, dst.Bounds(), &image.Uniform{C: c}, image.Point{}, xdraw.Src) }
	switch name {
	case "white":
		fill(color.White)
	case "light":
		fill(color.RGBA{R: 0xf5, G: 0xf5, B: 0xf4, A: 0xff})
	case "dark":
		fill(color.RGBA{R: 0x1c, G: 0x19, B: 0x17, A: 0xff})
	case "color":
		var r, g, bl uint8
		_, _ = fmt.Sscanf(hex, "#%02x%02x%02x", &r, &g, &bl)
		fill(color.RGBA{R: r, G: g, B: bl, A: 0xff})
	default: // soft: white at the top to warm grey at the bottom
		for y := 0; y < b.Dy(); y++ {
			t := float64(y) / float64(max(b.Dy()-1, 1))
			c := color.RGBA{R: uint8(255 - 16*t), G: uint8(255 - 21*t), B: uint8(255 - 27*t), A: 0xff}
			for x := 0; x < b.Dx(); x++ {
				dst.SetRGBA(x, y, c)
			}
		}
	}
	xdraw.Draw(dst, dst.Bounds(), cut, b.Min, xdraw.Over)
	return dst
}

package mediaproc

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/png" // decode the tiny PNG thumbnails used for blurhash / colour
	"sync"

	"github.com/buckket/go-blurhash"
	"github.com/davidbyttow/govips/v2/vips"
)

// Widths generated for every image (specs 24 §2), capped at the original width.
var Widths = []int{160, 320, 480, 640, 800, 1080, 1440, 1920, 2560}

const maxPixels = 100_000_000 // refuse decompression bombs (e.g. 1x1 KB PNG of 50k x 50k)

// MaxEdge caps the stored original's longest side: above the largest width
// served (2560 at 2x is plenty), and small enough that decoding it for each
// rendition fits the worker's memory. A 6000 px PNG decoded whole is 144 MB.
const MaxEdge = 4096

var (
	startOnce sync.Once
	startErr  error
)

// StartVips initialises libvips once per process (worker and image service).
func StartVips() error {
	startOnce.Do(func() {
		vips.LoggingSettings(func(string, vips.LogLevel, string) {}, vips.LogLevelError)
		startErr = vips.Startup(&vips.Config{ConcurrencyLevel: 2, MaxCacheMem: 64 << 20})
	})
	return startErr
}

// ImageInfo describes a decoded image.
type ImageInfo struct {
	Width, Height int
	Format        vips.ImageType
	DominantColor string // #rrggbb
	Blurhash      string
	Animated      bool
}

var errNotImage = errors.New("media: not a decodable image")

// Inspect reads dimensions, format, dominant colour and blurhash.
func Inspect(src []byte) (ImageInfo, error) {
	img, err := vips.NewImageFromBuffer(src)
	if err != nil {
		return ImageInfo{}, fmt.Errorf("%w: %w", errNotImage, err)
	}
	defer img.Close()
	if err := img.AutoRotate(); err != nil {
		return ImageInfo{}, err
	}
	info := ImageInfo{Width: img.Width(), Height: img.Height(), Format: img.Format(), Animated: img.Pages() > 1}
	if info.Width*info.Height > maxPixels {
		return ImageInfo{}, fmt.Errorf("%w: %dx%d exceeds %d pixels", errNotImage, info.Width, info.Height, maxPixels)
	}

	// Tiny thumbnail for blurhash (4x3 components) and the 1x1 dominant colour.
	if tiny, err := thumbPNG(src, 32); err == nil {
		if hash, err := blurhash.Encode(4, 3, tiny); err == nil {
			info.Blurhash = hash
		}
	}
	if dot, err := thumbPNG(src, 1); err == nil {
		r, g, b, _ := dot.At(dot.Bounds().Min.X, dot.Bounds().Min.Y).RGBA()
		info.DominantColor = fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
	}
	return info, nil
}

func thumbPNG(src []byte, size int) (image.Image, error) {
	t, err := vips.NewThumbnailWithSizeFromBuffer(src, size, size, vips.InterestingNone, vips.SizeDown)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	if err := t.ToColorSpace(vips.InterpretationSRGB); err != nil {
		return nil, err
	}
	raw, _, err := t.ExportPng(&vips.PngExportParams{StripMetadata: true, Compression: 1})
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	return img, err
}

// Rendition is one generated file.
type Rendition struct {
	Width  int
	Height int
	Format string // webp | avif | jpg | png | gif
	Data   []byte
}

func (r Rendition) ContentType() string {
	switch r.Format {
	case "jpg":
		return "image/jpeg"
	default:
		return "image/" + r.Format
	}
}

// Sanitized re-encodes the original in a web format without metadata: EXIF,
// GPS, XMP and comments are dropped (privacy), orientation is applied and
// colour converted to sRGB. Animated GIFs are kept as uploaded (no EXIF in GIF).
// Larger than MaxEdge, it's scaled down while loading: the thumbnailer
// streams the source instead of decoding it whole.
func Sanitized(src []byte, info ImageInfo) (Rendition, error) {
	if info.Format == vips.ImageTypeGIF && info.Animated {
		return Rendition{Width: info.Width, Height: info.Height, Format: "gif", Data: src}, nil
	}
	var img *vips.ImageRef
	var err error
	if max(info.Width, info.Height) > MaxEdge {
		img, err = vips.NewThumbnailWithSizeFromBuffer(src, MaxEdge, MaxEdge, vips.InterestingNone, vips.SizeDown)
	} else {
		img, err = vips.NewImageFromBuffer(src)
	}
	if err != nil {
		return Rendition{}, err
	}
	defer img.Close()
	if err := prepare(img); err != nil {
		return Rendition{}, err
	}
	r := Rendition{Width: img.Width(), Height: img.Height()}
	switch info.Format {
	case vips.ImageTypePNG:
		r.Format = "png"
		r.Data, _, err = img.ExportPng(&vips.PngExportParams{StripMetadata: true, Compression: 6})
	case vips.ImageTypeWEBP:
		r.Format = "webp"
		r.Data, _, err = img.ExportWebp(&vips.WebpExportParams{StripMetadata: true, Quality: 90})
	default: // JPEG, HEIF/AVIF, TIFF, ... become JPEG
		r.Format = "jpg"
		r.Data, _, err = img.ExportJpeg(&vips.JpegExportParams{StripMetadata: true, Quality: 90}) // baseline: shrink-on-load stays fast
	}
	return r, err
}

func prepare(img *vips.ImageRef) error {
	if err := img.AutoRotate(); err != nil {
		return err
	}
	if err := img.ToColorSpace(vips.InterpretationSRGB); err != nil {
		return err
	}
	return img.RemoveMetadata()
}

// Resized renders src at width (height follows the aspect ratio), or cropped
// to width x height when height > 0, in format (webp | avif | jpg).
func Resized(src []byte, width, height int, crop vips.Interesting, format string) (Rendition, error) {
	h := height
	if h == 0 {
		h = 100_000 // unconstrained: fit to width
	}
	img, err := vips.NewThumbnailWithSizeFromBuffer(src, width, h, crop, vips.SizeDown)
	if err != nil {
		return Rendition{}, err
	}
	defer img.Close()
	if err := prepare(img); err != nil {
		return Rendition{}, err
	}
	r := Rendition{Width: img.Width(), Height: img.Height(), Format: format}
	switch format {
	case "webp":
		r.Data, _, err = img.ExportWebp(&vips.WebpExportParams{StripMetadata: true, Quality: 80, ReductionEffort: 4})
	case "avif":
		r.Data, _, err = img.ExportAvif(&vips.AvifExportParams{StripMetadata: true, Quality: 55, Effort: 4})
	case "jpg":
		r.Data, _, err = img.ExportJpeg(&vips.JpegExportParams{StripMetadata: true, Quality: 82, Interlace: true, OptimizeCoding: true})
	default:
		return Rendition{}, fmt.Errorf("media: unsupported format %q", format)
	}
	return r, err
}

// WidthsFor returns the generated widths for an image of the given width.
func WidthsFor(original int) []int {
	out := make([]int, 0, len(Widths))
	for _, w := range Widths {
		if w <= original {
			out = append(out, w)
		}
	}
	if len(out) == 0 { // tiny images still get one rendition at their own size
		out = append(out, original)
	}
	return out
}

// RasterizeSVG renders an SVG (platform-drawn pictures: sample data,
// specs 32) to a JPEG at its own size, on white.
func RasterizeSVG(svg []byte, quality int) ([]byte, error) {
	if err := StartVips(); err != nil {
		return nil, err
	}
	img, err := vips.NewImageFromBuffer(svg)
	if err != nil {
		return nil, err
	}
	defer img.Close()
	if img.HasAlpha() {
		if err := img.Flatten(&vips.Color{R: 255, G: 255, B: 255}); err != nil {
			return nil, err
		}
	}
	if err := img.ToColorSpace(vips.InterpretationSRGB); err != nil {
		return nil, err
	}
	out, _, err := img.ExportJpeg(&vips.JpegExportParams{StripMetadata: true, Quality: quality, Interlace: true, OptimizeCoding: true})
	return out, err
}

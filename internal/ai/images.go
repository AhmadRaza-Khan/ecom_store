package ai

import "context"

// Images (brief section 2D). The model reads images (analyze_image) for alt
// text and attributes. Resizing, cropping and format conversion are already
// done for every product image by the media pipeline (renditions at the
// widths the theme asks for, WebP/AVIF, originals capped at 4096 px) and by
// the image_url filter's crop, so there's no AI tool for them.
//
// Image generation is not in v1: ImageProvider is where a provider plugs in
// once one is chosen. Nothing implements it, and no tool offers it.
type ImageProvider interface {
	Generate(ctx context.Context, prompt string, width, height int) ([]byte, error)
}

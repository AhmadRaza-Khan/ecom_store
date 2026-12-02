package render

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/media"
)

// 3D models and native video among a product's media (specs-v2/68, 18 §5):
// the model and video objects, media_tag, model_viewer_tag, video_tag,
// external_video_url and external_video_tag. <model-viewer> is served from
// here (static/model-viewer) and loaded by a small module only on pages with
// a model, when the model nears the viewport or is touched.

//go:embed static/model-viewer
var modelViewerFS embed.FS

// modelViewerBase is the versioned (immutable) path of the viewer files.
var modelViewerBase = func() string {
	h := sha256.New()
	_ = fs.WalkDir(modelViewerFS, "static/model-viewer", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := modelViewerFS.ReadFile(p)
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	return "/cdn/sooquna/3d/" + hex.EncodeToString(h.Sum(nil))[:12] + "/"
}()

func (r *Renderer) httpModelViewer(w http.ResponseWriter, req *http.Request) {
	file := chi.URLParam(req, "*")
	if strings.Contains(file, "..") || strings.HasPrefix(file, "LICENSE") {
		http.NotFound(w, req)
		return
	}
	b, err := modelViewerFS.ReadFile(path.Join("static/model-viewer", file))
	if err != nil {
		http.NotFound(w, req)
		return
	}
	ct := map[string]string{".js": "text/javascript; charset=utf-8", ".wasm": "application/wasm"}[path.Ext(file)]
	if ct == "" {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", ct)
	if "/cdn/sooquna/3d/"+chi.URLParam(req, "version")+"/" == modelViewerBase {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b) //nolint:gosec // G705: embedded platform scripts with explicit types
}

// mediaSources are a product media's extra sources (product_media.sources).
type mediaSources struct {
	USDZ *uuid.UUID `json:"usdz_asset_id"`
}

// modelObj is a 3D model among a product's media.
func (l *loader) modelObj(m mediaRow, fallback *Obj) *Obj {
	a, ok := l.asset(*m.Asset)
	if !ok || a.Status != "ready" || a.ContentType != "model/gltf-binary" {
		return nil
	}
	var src mediaSources
	_ = json.Unmarshal(m.Sources, &src)
	var usdz *media.Asset
	if src.USDZ != nil {
		if u, ok := l.asset(*src.USDZ); ok && u.Status == "ready" {
			usdz = &u
		}
	}
	glb, usdzURL, _ := catalog.ModelSources(a, usdz)
	sources := []any{map[string]any{"url": glb, "mime_type": "model/gltf-binary", "format": "glb"}}
	if usdzURL != "" {
		sources = append(sources, map[string]any{"url": usdzURL, "mime_type": "model/vnd.usdz+zip", "format": "usdz"})
	}
	alt := m.Alt
	if alt == "" {
		alt = a.Alt
	}
	o := newObj("model", glb, map[string]any{"id": m.ID.String(), "media_type": "model", "alt": alt, "position": m.Position,
		"sources": sources})
	if p := l.posterObj(a, alt, m.Position); p != nil {
		o.Set("preview_image", p)
	} else if fallback != nil {
		o.Set("preview_image", fallback)
	}
	return o
}

// videoObj is a video file among a product's media.
func (l *loader) videoObj(m mediaRow, fallback *Obj) *Obj {
	a, ok := l.asset(*m.Asset)
	if !ok || a.Status != "ready" || a.URL == "" {
		return nil
	}
	alt := m.Alt
	if alt == "" {
		alt = a.Alt
	}
	w, h, dur := 0, 0, 0
	if a.Width != nil && a.Height != nil {
		w, h = int(*a.Width), int(*a.Height)
	}
	if a.DurationMS != nil {
		dur = int(*a.DurationMS)
	}
	ratio := 16.0 / 9
	if w > 0 && h > 0 {
		ratio = float64(w) / float64(h)
	}
	o := newObj("video", a.URL, map[string]any{"id": m.ID.String(), "media_type": "video", "alt": alt, "position": m.Position,
		"duration": dur, "aspect_ratio": ratio,
		"sources": []any{map[string]any{"url": a.URL, "mime_type": a.ContentType, "format": strings.TrimPrefix(a.ContentType, "video/"),
			"width": w, "height": h}}})
	if p := l.posterObj(a, alt, m.Position); p != nil {
		o.Set("preview_image", p)
	} else if fallback != nil {
		o.Set("preview_image", fallback)
	}
	return o
}

// posterObj is an image object for a model's or video's poster: its
// renditions are the poster's, and the transform server resizes the poster.
func (l *loader) posterObj(a media.Asset, alt string, position int) *Obj {
	var poster media.VariantView
	var webps []media.VariantView
	for _, v := range a.Variants {
		switch v.Format {
		case "poster":
			if v.Width > poster.Width {
				poster = v
			}
		case "webp":
			webps = append(webps, v)
		}
	}
	if poster.URL == "" {
		return nil
	}
	h := poster.Height
	if h == 0 {
		h = poster.Width
		if a.Width != nil && a.Height != nil && *a.Width > 0 {
			h = poster.Width * int(*a.Height) / int(*a.Width)
		}
	}
	w32, h32 := int32(poster.Width), int32(h) //nolint:gosec // poster sizes are small
	img := media.Asset{ID: a.ID, Kind: "image", ContentType: "image/webp", URL: poster.URL, Width: &w32, Height: &h32,
		Alt: a.Alt, Status: "ready", Public: true, Variants: webps}
	return l.imageObjFrom(img, alt, position)
}

var (
	youtubeID = regexp.MustCompile(`(?:youtu\.be/|[?&]v=|/embed/|/shorts/|/live/)([A-Za-z0-9_-]{6,20})`)
	vimeoID   = regexp.MustCompile(`vimeo\.com/(?:video/)?(\d{4,15})`)
)

// externalVideoID is a YouTube or Vimeo link's video id.
func externalVideoID(u string) string {
	if m := vimeoID.FindStringSubmatch(u); m != nil {
		return m[1]
	}
	if m := youtubeID.FindStringSubmatch(u); m != nil {
		return m[1]
	}
	return ""
}

// externalVideoURL is the privacy-friendly embed URL of an external video.
func externalVideoURL(o *Obj, kw map[string]any) string {
	id := o.Str("external_id")
	if id == "" {
		return ""
	}
	q := url.Values{}
	for _, k := range []string{"autoplay", "loop", "muted", "controls", "playsinline", "rel", "start"} {
		if v, ok := kw[k]; ok {
			q.Set(k, boolOr01(v))
		}
	}
	if o.Str("host") == "vimeo" {
		if q.Get("muted") == "1" {
			q.Del("muted")
			q.Set("muted", "1")
		}
		q.Set("dnt", "1")
		return "https://player.vimeo.com/video/" + id + "?" + q.Encode()
	}
	if q.Get("loop") == "1" {
		q.Set("playlist", id)
	}
	if q.Get("muted") == "1" {
		q.Del("muted")
		q.Set("mute", "1")
	}
	enc := q.Encode()
	if enc != "" {
		enc = "?" + enc
	}
	return "https://www.youtube-nocookie.com/embed/" + id + enc
}

func boolOr01(v any) string {
	switch t := v.(type) {
	case bool:
		if t {
			return "1"
		}
		return "0"
	case string:
		if t == "true" {
			return "1"
		}
		if t == "false" {
			return "0"
		}
		return t
	}
	return fmt.Sprint(v)
}

// attrs renders extra attributes passed to a media filter (class, id,
// style, data-*, aria-*), escaped.
func attrs(kw map[string]any, skip ...string) string {
	var b strings.Builder
	keys := make([]string, 0, len(kw))
	for k := range kw {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if slices.Contains(skip, k) {
			continue
		}
		if k != "class" && k != "id" && k != "style" && k != "title" && !strings.HasPrefix(k, "data-") && !strings.HasPrefix(k, "aria-") {
			continue
		}
		fmt.Fprintf(&b, ` %s="%s"`, k, esc(str(kw[k])))
	}
	return b.String()
}

// modelViewerTag is <model-viewer> with AR (Scene Viewer on Android, Quick
// Look on iOS, WebXR) and the poster shown until the viewer loads.
func (st *state) modelViewerTag(o *Obj, kw map[string]any) string {
	var glb, usdz string
	if srcs, ok := o.Get("sources").([]any); ok {
		for _, s := range srcs {
			if m, ok := s.(map[string]any); ok {
				switch m["format"] {
				case "glb":
					glb = str(m["url"])
				case "usdz":
					usdz = str(m["url"])
				}
			}
		}
	}
	if glb == "" {
		return ""
	}
	alt := o.Str("alt")
	if v, ok := kw["alt"]; ok {
		alt = str(v)
	}
	var b strings.Builder
	b.WriteString(`<model-viewer src="` + esc(glb) + `"`)
	if usdz != "" {
		b.WriteString(` ios-src="` + esc(usdz) + `"`)
	}
	b.WriteString(` alt="` + esc(alt) + `" camera-controls touch-action="pan-y" interaction-prompt="auto" shadow-intensity="1" loading="lazy" reveal="auto"`)
	if v, ok := kw["ar"]; !ok || boolOr01(v) != "0" {
		b.WriteString(` ar ar-modes="webxr scene-viewer quick-look" ar-scale="fixed"`)
	}
	if v, ok := kw["auto_rotate"]; ok && boolOr01(v) == "1" {
		b.WriteString(` auto-rotate`)
	}
	b.WriteString(` data-media-id="` + esc(o.Str("id")) + `"` + attrs(kw) + `>`)
	if img, ok := o.Get("preview_image").(*Obj); ok && img != nil {
		size := int(toInt(kw["image_size"]))
		if size == 0 {
			size = 1440
		}
		src := st.imageURL(img, map[string]any{"width": size})
		ikw := map[string]any{"width": size, "__max": size, "alt": alt, "slot": "poster", "class": "model-viewer__poster"}
		for _, k := range []string{"sizes", "preload", "loading"} {
			if v, ok := kw[k]; ok {
				ikw[k] = v
			}
		}
		b.WriteString(st.imageTag(src, img, ikw)) // the poster is the page's main image when the model comes first
	}
	b.WriteString(`</model-viewer>`)
	if !st.modelLoader {
		st.modelLoader = true
		b.WriteString(`<script type="module" src="` + modelViewerBase + `loader.js"></script>`)
	}
	return b.String()
}

// videoTag is a <video> for a video file: muted autoplay only when asked,
// metadata loaded lazily, the poster first.
func (st *state) videoTag(o *Obj, kw map[string]any) string {
	var b strings.Builder
	b.WriteString(`<video playsinline preload="none"`)
	for _, k := range []string{"autoplay", "loop", "muted", "controls"} {
		v, set := kw[k]
		if (set && boolOr01(v) == "1") || (!set && k == "controls") {
			b.WriteString(" " + k)
		}
	}
	if img, ok := o.Get("preview_image").(*Obj); ok && img != nil {
		size := int(toInt(kw["image_size"]))
		if size == 0 {
			size = 1440
		}
		b.WriteString(` poster="` + esc(st.imageURL(img, map[string]any{"width": size})) + `"`)
	}
	if v, ok := o.Get("aspect_ratio").(float64); ok && v > 0 {
		b.WriteString(` style="aspect-ratio:` + strconv.FormatFloat(v, 'f', 4, 64) + `"`)
	}
	b.WriteString(` aria-label="` + esc(o.Str("alt")) + `"` + attrs(kw, "style") + `>`)
	if srcs, ok := o.Get("sources").([]any); ok {
		for _, s := range srcs {
			if m, ok := s.(map[string]any); ok {
				b.WriteString(`<source src="` + esc(str(m["url"])) + `" type="` + esc(str(m["mime_type"])) + `">`)
			}
		}
	}
	b.WriteString(`</video>`)
	return b.String()
}

// mediaTag renders any product media the right way.
func (st *state) mediaTag(v any, kw map[string]any) string {
	o, ok := unsafe(v).(*Obj)
	if !ok || o == nil {
		return ""
	}
	switch o.kind {
	case "model":
		return st.modelViewerTag(o, kw)
	case "video":
		return st.videoTag(o, kw)
	case "external_video":
		return externalVideoTag(o, kw)
	case "image":
		size := int(toInt(kw["image_size"]))
		if size == 0 {
			size = 1440
		}
		ikw := map[string]any{"width": size}
		for k, v := range kw {
			if k != "image_size" {
				ikw[k] = v
			}
		}
		return st.imageTag(st.imageURL(o, map[string]any{"width": size}), o, ikw)
	}
	return ""
}

func externalVideoTag(o *Obj, kw map[string]any) string {
	src := externalVideoURL(o, kw)
	if src == "" {
		return ""
	}
	title := o.Str("alt")
	if title == "" {
		title = "Video"
	}
	return `<iframe src="` + esc(src) + `" title="` + esc(title) + `" loading="lazy" allow="autoplay; encrypted-media; picture-in-picture; fullscreen" allowfullscreen` +
		attrs(kw) + `></iframe>`
}

func addMediaFilters(reg func(string, any)) {
	reg("media_tag", func(v any, st *state, args ...any) any {
		kw, _ := kwargs(args)
		return html(st.mediaTag(v, kw))
	})
	reg("model_viewer_tag", func(v any, st *state, args ...any) any {
		kw, _ := kwargs(args)
		o, ok := unsafe(v).(*Obj)
		if !ok || o == nil || o.kind != "model" {
			return html("")
		}
		return html(st.modelViewerTag(o, kw))
	})
	reg("video_tag", func(v any, st *state, args ...any) any {
		kw, _ := kwargs(args)
		o, ok := unsafe(v).(*Obj)
		if !ok || o == nil || o.kind != "video" {
			return html("")
		}
		return html(st.videoTag(o, kw))
	})
	reg("external_video_url", func(v any, args ...any) any {
		kw, _ := kwargs(args)
		o, ok := unsafe(v).(*Obj)
		if !ok || o == nil || o.kind != "external_video" {
			return ""
		}
		return externalVideoURL(o, kw)
	})
	reg("external_video_tag", func(v any, args ...any) any {
		kw, _ := kwargs(args)
		o, ok := unsafe(v).(*Obj)
		if !ok || o == nil || o.kind != "external_video" {
			return html("")
		}
		return html(externalVideoTag(o, kw))
	})
}

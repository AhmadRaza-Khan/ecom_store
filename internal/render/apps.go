package render

// Installed apps on the storefront (specs-v2/43): app blocks merged into the
// theme as blocks/@app/<app>/<block>.liquid, app embeds rendered into every
// page's head or body, and app assets served from /cdn/apps/.

import (
	"context"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/osteele/liquid"
	"github.com/osteele/liquid/values"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// AppSource is the store's installed apps.
type AppSource interface {
	ThemeApps(ctx context.Context, tx db.TenantTx) (*themepkg.AppLayer, error)
	// AppAsset is a file of an app version (immutable).
	AppAsset(ctx context.Context, versionID uuid.UUID, file string) ([]byte, string, error)
}

// SetApps connects installed apps. Without it themes render without them.
func (r *Renderer) SetApps(a AppSource) { r.apps = a }

// appThemes caches themes merged with an app layer, by theme version and
// layer key.
type appThemes struct {
	mu sync.Mutex
	m  map[string]*compiled
}

func (r *Renderer) withApps(c *compiled, layer *themepkg.AppLayer) *compiled {
	key := fmt.Sprintf("%s:%d:%s", c.id, c.version, layer.Key)
	r.appCache.mu.Lock()
	defer r.appCache.mu.Unlock()
	if m, ok := r.appCache.m[key]; ok {
		return m
	}
	files := make(map[string][]byte, len(c.files)+len(layer.Files))
	for p, b := range c.files {
		files[p] = b
	}
	for p, b := range layer.Files {
		if _, ok := files[p]; !ok { // a theme's own file always wins
			files[p] = b
		}
	}
	m := compile(theme.Snapshot{ID: c.id, Version: c.version, Name: c.name, Files: files}, c.assets)
	// Fresh template caches: an app's files differ between its versions.
	m.mu, m.tpls, m.tplErrs, m.schemas = &sync.Mutex{}, map[string]*liquid.Template{}, map[string]error{}, map[string]*themepkg.Schema{}
	m.apps = layer
	if r.appCache.m == nil || len(r.appCache.m) >= maxCachedThemes {
		r.appCache.m = map[string]*compiled{}
	}
	r.appCache.m[key] = m
	return m
}

// appOf is the app handle of an app block type (@app/<app>/<block>).
func appOf(typ string) string {
	rest, ok := strings.CutPrefix(typ, themepkg.AppBlockPrefix)
	if !ok {
		return ""
	}
	app, _, _ := strings.Cut(rest, "/")
	return app
}

// inApp runs fn while an app's file renders: asset_url points at the app's
// assets.
func (st *state) inApp(app string, fn func() string) string {
	saved := st.appAssets
	st.appAssets = ""
	if st.c.apps != nil {
		st.appAssets = st.c.apps.Assets[app]
	}
	defer func() { st.appAssets = saved }()
	return fn()
}

// appPlaceholder stands in for an app block whose app isn't installed, in
// the editor only (the storefront skips it).
func (st *state) appPlaceholder(b *Obj) string {
	if !st.design {
		return ""
	}
	return `<div class="sooquna-app-block-missing" ` + attrsOf(b) + ` style="padding:12px;border:1px dashed #b45309;color:#b45309;font:13px system-ui">` +
		template.HTMLEscapeString(fmt.Sprintf("App block %s: the app isn't installed.", strings.TrimPrefix(b.Str("type"), themepkg.AppBlockPrefix))) + `</div>`
}

// embeds renders the store's app embeds for a target (head | body).
func (st *state) embeds(target string) string {
	if st.c.apps == nil {
		return ""
	}
	var b strings.Builder
	for _, e := range st.c.apps.Embeds {
		if e.Target != target {
			continue
		}
		p := themepkg.EmbedPath(e.App, e.Handle)
		if !st.c.has(p) {
			continue
		}
		schema := st.c.schema(p)
		o := newObj("block", "@app/"+e.App+"/"+e.Handle, map[string]any{"id": "embed-" + e.App + "-" + e.Handle,
			"type": "@app/" + e.App + "/" + e.Handle, "sooquna_attributes": html("")})
		o.Set("settings", st.l.settingsObj(schema.Settings, e.Settings))
		b.WriteString(st.inApp(e.App, func() string {
			out, err := st.renderFile(p, map[string]any{"block": o, "app": map[string]any{"handle": e.App}})
			if err != nil {
				return out + st.errorHTML(p, err)
			}
			return out
		}))
	}
	return b.String()
}

// withBodyEmbeds puts body embeds before </body>.
func (st *state) withBodyEmbeds(page string) string {
	e := st.embeds("body")
	if e == "" {
		return page
	}
	if i := strings.LastIndex(page, "</body>"); i >= 0 {
		return page[:i] + e + page[i:]
	}
	return page + e
}

// httpAppAsset serves an app version's asset (immutable: the URL has the version).
func (r *Renderer) httpAppAsset(w http.ResponseWriter, req *http.Request) {
	version, err := uuid.Parse(chi.URLParam(req, "version"))
	file := chi.URLParam(req, "*")
	if err != nil || r.apps == nil || file == "" || strings.Contains(file, "..") || strings.Contains(file, "/") {
		http.NotFound(w, req)
		return
	}
	b, sha, err := r.apps.AppAsset(req.Context(), version, "extensions/theme/assets/"+file)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	h := w.Header()
	ctype := mime.TypeByExtension(path.Ext(file))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	if strings.HasSuffix(file, ".svg") {
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	}
	etag := `"` + sha[:16] + `"`
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", etag)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	if req.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(b)
}

func attrsOf(b *Obj) string {
	if v, ok := b.Get("sooquna_attributes").(values.SafeValue); ok {
		s, _ := v.Value.(string)
		return s
	}
	return ""
}

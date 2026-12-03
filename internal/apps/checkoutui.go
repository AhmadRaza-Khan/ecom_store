package apps

// Checkout UI extensions and app pixels (specs-v2/43 §5, §7 "26 web pixels
// sandbox reuse").
//
//	extensions/checkout_ui/<handle>/
//	  extension.js     runs in a Web Worker on checkout pages; draws Sooquna's components only
//	  extension.json   {"name", "target", "description", "settings", "default_on", "network_access"}
//	extensions/pixels/<handle>/
//	  pixel.js         runs in the customer events sandbox (module 26)
//	  pixel.json       {"name", "description", "settings", "default_on", "purposes"}
//
// Both are checked when the version is uploaded, switched on per store
// (store_app_extensions), and served from the version's copy: extension
// code from /cdn/apps/{version}/checkout/{handle}.js, pixels inside the
// sandbox frame. An extension with network_access calls its app's backend
// (the app proxy URL) through POST /.sooquna/extensions/{app}/fetch, which
// adds a session token.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

var (
	checkoutFileRe = regexp.MustCompile(`^extensions/checkout_ui/([a-z0-9][a-z0-9_-]{0,48})/(extension\.js|extension\.json)$`)
	pixelFileRe    = regexp.MustCompile(`^extensions/pixels/([a-z0-9][a-z0-9_-]{0,48})/(pixel\.js|pixel\.json)$`)
	extHandleRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,48}$`)
	// What an extension can't use (warnings: it fails at run time).
	domRe = regexp.MustCompile(`\b(document|window|localStorage|sessionStorage|XMLHttpRequest|WebSocket|eval)\b`)
)

const (
	maxCheckoutExtensions = 10
	maxPixels             = 5
	maxExtensionJS        = 64 << 10
	maxPixelJS            = 32 << 10
	extFetchMaxBody       = 64 << 10
	extFetchMaxAnswer     = 256 << 10
	extFetchRequests      = 300 // a store's extension fetches per minute
)

// Extension kinds in store_app_extensions.
const (
	KindCheckoutUI = "checkout_ui"
	KindWebPixel   = "web_pixel"
)

type checkoutSpec struct {
	Name          string             `json:"name"`
	Target        string             `json:"target"`
	Description   string             `json:"description"`
	Settings      []themepkg.Setting `json:"settings"`
	DefaultOn     bool               `json:"default_on"`
	NetworkAccess bool               `json:"network_access"`
}

type pixelSpec struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Settings    []themepkg.Setting `json:"settings"`
	DefaultOn   bool               `json:"default_on"`
	// Purposes: the consent it needs, "analytics" and/or "marketing".
	Purposes []string `json:"purposes"`
}

// group collects a kind's files by handle.
func (b *Bundle) group(re *regexp.Regexp) (map[string]map[string][]byte, []string) {
	out := map[string]map[string][]byte{}
	for p, data := range b.Files {
		if m := re.FindStringSubmatch(p); m != nil {
			if out[m[1]] == nil {
				out[m[1]] = map[string][]byte{}
			}
			out[m[1]][m[2]] = data
		}
	}
	names := make([]string, 0, len(out))
	for h := range out {
		names = append(names, h)
	}
	slices.Sort(names)
	return out, names
}

func checkSettings(at string, defs []themepkg.Setting) string {
	for _, st := range defs {
		if st.ID == "" || st.Type == "" {
			return at + ": every setting needs an id and a type"
		}
	}
	return ""
}

func nonNil(defs []themepkg.Setting) []themepkg.Setting {
	if defs == nil {
		return []themepkg.Setting{}
	}
	return defs
}

// checkCheckoutUI checks the version's checkout UI extensions.
func (b *Bundle) checkCheckoutUI(add func(key, status, detail string)) {
	files, names := b.group(checkoutFileRe)
	if len(names) == 0 {
		return
	}
	var fails, warns []string
	if len(names) > maxCheckoutExtensions {
		fails = append(fails, fmt.Sprintf("at most %d checkout extensions", maxCheckoutExtensions))
	}
	for _, h := range names {
		f, at := files[h], "extensions/checkout_ui/"+h
		var spec checkoutSpec
		switch {
		case f["extension.js"] == nil || f["extension.json"] == nil:
			fails = append(fails, at+": needs extension.js and extension.json")
			continue
		case json.Unmarshal(f["extension.json"], &spec) != nil:
			fails = append(fails, at+"/extension.json: invalid JSON")
			continue
		case !slices.Contains(checkout.UITargets, spec.Target):
			fails = append(fails, fmt.Sprintf("%s: target %q isn't one of %s", at, spec.Target, strings.Join(checkout.UITargets, ", ")))
			continue
		case len(f["extension.js"]) > maxExtensionJS:
			fails = append(fails, fmt.Sprintf("%s/extension.js is over %d KB", at, maxExtensionJS>>10))
			continue
		case !utf8.Valid(f["extension.js"]) || len(bytes.TrimSpace(f["extension.js"])) == 0:
			fails = append(fails, at+"/extension.js: empty or not UTF-8")
			continue
		case spec.NetworkAccess && b.Manifest.AppProxy == nil:
			fails = append(fails, at+": network_access calls the app's backend through its app proxy: add [app_proxy] to the manifest")
			continue
		}
		if msg := checkSettings(at+"/extension.json", spec.Settings); msg != "" {
			fails = append(fails, msg)
			continue
		}
		if !bytes.Contains(f["extension.js"], []byte("sooquna.extend")) {
			warns = append(warns, at+"/extension.js never calls sooquna.extend: it shows nothing")
		}
		if m := domRe.Find(f["extension.js"]); m != nil {
			warns = append(warns, fmt.Sprintf("%s/extension.js uses %s: extensions run in a worker without the page, storage or network", at, m))
		}
		name := spec.Name
		if name == "" {
			name = h
		}
		b.Extensions = append(b.Extensions, Extension{Kind: KindCheckoutUI, Handle: h, Name: name, Target: spec.Target, Config: map[string]any{
			"settings": nonNil(spec.Settings), "default_on": spec.DefaultOn, "network_access": spec.NetworkAccess, "description": spec.Description,
		}})
	}
	switch {
	case len(fails) > 0:
		add("checkout_ui", "fail", strings.Join(first(fails, 5), "; ")+".")
	case len(warns) > 0:
		add("checkout_ui", "warn", strings.Join(first(warns, 5), "; ")+".")
	default:
		add("checkout_ui", "pass", fmt.Sprintf("%d extensions", len(names)))
	}
}

// checkPixels checks the version's pixels.
func (b *Bundle) checkPixels(add func(key, status, detail string)) {
	files, names := b.group(pixelFileRe)
	if len(names) == 0 {
		return
	}
	var fails []string
	if len(names) > maxPixels {
		fails = append(fails, fmt.Sprintf("at most %d pixels", maxPixels))
	}
	for _, h := range names {
		f, at := files[h], "extensions/pixels/"+h
		var spec pixelSpec
		switch {
		case f["pixel.js"] == nil || f["pixel.json"] == nil:
			fails = append(fails, at+": needs pixel.js and pixel.json")
			continue
		case json.Unmarshal(f["pixel.json"], &spec) != nil:
			fails = append(fails, at+"/pixel.json: invalid JSON")
			continue
		case len(f["pixel.js"]) > maxPixelJS:
			fails = append(fails, fmt.Sprintf("%s/pixel.js is over %d KB", at, maxPixelJS>>10))
			continue
		case !utf8.Valid(f["pixel.js"]):
			fails = append(fails, at+"/pixel.js: not UTF-8")
			continue
		case len(spec.Purposes) == 0 || slices.ContainsFunc(spec.Purposes, func(p string) bool { return p != "analytics" && p != "marketing" }):
			fails = append(fails, at+`/pixel.json: purposes lists "analytics", "marketing" or both`)
			continue
		}
		if msg := checkSettings(at+"/pixel.json", spec.Settings); msg != "" {
			fails = append(fails, msg)
			continue
		}
		name := spec.Name
		if name == "" {
			name = h
		}
		b.Extensions = append(b.Extensions, Extension{Kind: KindWebPixel, Handle: h, Name: name, Config: map[string]any{
			"settings": nonNil(spec.Settings), "default_on": spec.DefaultOn, "purposes": spec.Purposes, "description": spec.Description,
		}})
	}
	if len(fails) > 0 {
		add("pixels", "fail", strings.Join(first(fails, 5), "; ")+".")
	} else {
		add("pixels", "pass", fmt.Sprintf("%d pixels", len(names)))
	}
}

// ---------- the store's switches ----------

type extRow struct {
	enabled  bool
	settings map[string]any
	updated  time.Time
}

func extKey(kind string, app uuid.UUID, handle string) string {
	return kind + "/" + app.String() + "/" + handle
}

func extRows(ctx context.Context, tx db.TenantTx) (map[string]extRow, error) {
	rows, err := tx.Query(ctx, `SELECT kind, app_id, handle, enabled, settings, updated_at FROM store_app_extensions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]extRow{}
	for rows.Next() {
		var kind, h string
		var app uuid.UUID
		var r extRow
		var raw []byte
		if err := rows.Scan(&kind, &app, &h, &r.enabled, &raw, &r.updated); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &r.settings)
		out[extKey(kind, app, h)] = r
	}
	return out, rows.Err()
}

// ExtensionState is a checkout extension or pixel of an installed app and
// the store's choice.
type ExtensionState struct {
	Handle      string             `json:"handle"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Target      string             `json:"target,omitempty"`
	Network     bool               `json:"network_access,omitempty"`
	Purposes    []string           `json:"purposes,omitempty"`
	Enabled     bool               `json:"enabled"`
	Settings    map[string]any     `json:"settings"`
	Schema      []themepkg.Setting `json:"schema"`
}

func extensionState(e Extension, rows map[string]extRow, appID uuid.UUID) ExtensionState {
	st := ExtensionState{Handle: e.Handle, Name: e.Name, Target: e.Target, Settings: map[string]any{}, Schema: schemaSettings(e.Config)}
	st.Description, _ = e.Config["description"].(string)
	st.Network, _ = e.Config["network_access"].(bool)
	st.Enabled, _ = e.Config["default_on"].(bool)
	if ps, ok := e.Config["purposes"].([]any); ok {
		for _, p := range ps {
			if s, ok := p.(string); ok {
				st.Purposes = append(st.Purposes, s)
			}
		}
	}
	if r, ok := rows[extKey(e.Kind, appID, e.Handle)]; ok {
		st.Enabled = r.enabled
		if r.settings != nil {
			st.Settings = r.settings
		}
	}
	return st
}

// ExtensionInput switches a checkout extension or pixel on or off, with
// its settings.
type ExtensionInput struct {
	Enabled  bool           `json:"enabled"`
	Settings map[string]any `json:"settings"`
}

// SetExtension saves a store's choice for an app's checkout extension
// (kind checkout_ui) or pixel (web_pixel).
func (s *Service) SetExtension(ctx context.Context, appID uuid.UUID, kind, handle string, in ExtensionInput) (ExtensionState, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return ExtensionState{}, err
	}
	if kind != KindCheckoutUI && kind != KindWebPixel {
		return ExtensionState{}, ErrNotFound
	}
	var out ExtensionState
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var version *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT app_version_id FROM apps WHERE id = $1 AND status = 'active'`, appID).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && version == nil) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		exts, err := s.extensions(ctx, *version)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(exts, func(e Extension) bool { return e.Kind == kind && e.Handle == handle })
		if i < 0 {
			return errs.NotFound("extension_not_found", "This app has no such extension.")
		}
		ext := exts[i]
		if in.Settings == nil {
			in.Settings = map[string]any{}
		}
		if probs := themepkg.CheckSettingValues(schemaSettings(ext.Config), in.Settings); len(probs) > 0 {
			return errs.Invalid("invalid_settings", probs[0])
		}
		settings, _ := json.Marshal(in.Settings)
		if _, err := tx.Exec(ctx, `INSERT INTO store_app_extensions (store_id, app_id, kind, handle, enabled, settings) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (store_id, app_id, kind, handle) DO UPDATE SET enabled = EXCLUDED.enabled, settings = EXCLUDED.settings`,
			tx.StoreID(), appID, kind, handle, in.Enabled, settings); err != nil {
			return err
		}
		out = extensionState(ext, map[string]extRow{extKey(kind, appID, handle): {enabled: in.Enabled, settings: in.Settings}}, appID)
		action := "app.extension_disabled"
		if in.Enabled {
			action = "app.extension_enabled"
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "app", ResourceID: appID.String(),
			Metadata: map[string]any{"kind": kind, "extension": handle}})
	})
	if err == nil && kind == KindWebPixel && s.pixelsChanged != nil {
		s.pixelsChanged(ctx, current(ctx).ID)
	}
	return out, err
}

// SetPixelsChanged is called when a store's app pixels change (analytics
// drops its cached pixel list).
func (s *Service) SetPixelsChanged(fn func(ctx context.Context, storeID uuid.UUID)) {
	s.pixelsChanged = fn
}

func (s *Service) httpSetExtension(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := param(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		in, err := decode[ExtensionInput](w, r)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.SetExtension(r.Context(), id, kind, chi.URLParam(r, "handle"), in)
		reply(w, r, http.StatusOK, out, err)
	}
}

// ---------- what pages run ----------

type storeExt struct {
	app  installedTheme
	ext  Extension
	row  extRow
	on   bool
	vals map[string]any
}

// storeExtensions lists the store's extensions of kind that are on.
func (s *Service) storeExtensions(ctx context.Context, tx db.TenantTx, kind string) ([]storeExt, error) {
	installs, err := s.themeInstalls(ctx, tx) // active partner apps not switched off by Sooquna
	if err != nil || len(installs) == 0 {
		return nil, err
	}
	var rows map[string]extRow
	var out []storeExt
	for _, in := range installs {
		exts, err := s.extensions(ctx, in.versionID)
		if err != nil {
			return nil, err
		}
		for _, e := range exts {
			if e.Kind != kind {
				continue
			}
			if rows == nil {
				if rows, err = extRows(ctx, tx); err != nil {
					return nil, err
				}
			}
			on, _ := e.Config["default_on"].(bool)
			r, has := rows[extKey(kind, in.appID, e.Handle)]
			if has {
				on = r.enabled
			}
			if !on {
				continue
			}
			vals := defaultSettings(schemaSettings(e.Config))
			for k, v := range r.settings {
				vals[k] = v
			}
			out = append(out, storeExt{app: in, ext: e, row: r, on: on, vals: vals})
		}
	}
	return out, nil
}

// UIExtensions lists the store's checkout UI extensions at targets
// (checkout.UIExtensions).
func (s *Service) UIExtensions(ctx context.Context, tx db.TenantTx, targets []string) ([]checkout.UIExtension, error) {
	list, err := s.storeExtensions(ctx, tx, KindCheckoutUI)
	if err != nil {
		return nil, err
	}
	out := []checkout.UIExtension{}
	for _, x := range list {
		if !slices.Contains(targets, x.ext.Target) {
			continue
		}
		network, _ := x.ext.Config["network_access"].(bool)
		out = append(out, checkout.UIExtension{App: x.app.handle, AppName: x.app.name, Handle: x.ext.Handle, Name: x.ext.Name, Target: x.ext.Target,
			Src: "/cdn/apps/" + x.app.versionID.String() + "/checkout/" + x.ext.Handle + ".js", Settings: x.vals, Network: network})
	}
	return out, nil
}

// AppPixels lists the store's app pixels with their code (analytics).
func (s *Service) AppPixels(ctx context.Context, tx db.TenantTx) ([]analytics.AppPixel, error) {
	list, err := s.storeExtensions(ctx, tx, KindWebPixel)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	out := make([]analytics.AppPixel, 0, len(list))
	for _, x := range list {
		var code []byte
		err := s.platform.QueryRow(ctx, `SELECT content FROM app_version_files WHERE version_id = $1 AND path = $2`, x.app.versionID,
			"extensions/pixels/"+x.ext.Handle+"/pixel.js").Scan(&code)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		p := analytics.AppPixel{Key: fmt.Sprintf("%s@%s/%s:%d", x.app.handle, x.app.versionID, x.ext.Handle, x.row.updated.UnixMicro()),
			App: x.app.handle, Code: string(code), Settings: x.vals}
		if ps, ok := x.ext.Config["purposes"].([]any); ok {
			for _, v := range ps {
				switch v {
				case "analytics":
					p.Analytics = true
				case "marketing":
					p.Marketing = true
				}
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// StorefrontRoutes serves checkout extension code and their backend calls
// on store domains.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Get("/cdn/apps/{version}/checkout/{file}", s.httpExtensionJS)
	r.Post("/.sooquna/extensions/{app}/fetch", s.httpExtensionFetch)
}

// httpExtensionJS serves a version's extension.js (immutable: the URL has
// the version).
func (s *Service) httpExtensionJS(w http.ResponseWriter, r *http.Request) {
	version, err := uuid.Parse(chi.URLParam(r, "version"))
	handle, ok := strings.CutSuffix(chi.URLParam(r, "file"), ".js")
	if err != nil || !ok || !extHandleRe.MatchString(handle) {
		http.NotFound(w, r)
		return
	}
	b, sha, err := s.AppAsset(r.Context(), version, "extensions/checkout_ui/"+handle+"/extension.js")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", `"`+sha[:16]+`"`)
	_, _ = w.Write(b)
}

type extFetchInput struct {
	Extension   string  `json:"extension"`
	Checkout    string  `json:"checkout"`
	Order       string  `json:"order"`
	Path        string  `json:"path"`
	Method      string  `json:"method"`
	Body        *string `json:"body"`
	ContentType string  `json:"content_type"`
}

// ExtensionAnswer is the app backend's answer an extension gets.
type ExtensionAnswer struct {
	Status      int    `json:"status"`
	Body        string `json:"body"`
	ContentType string `json:"content_type"`
}

// httpExtensionFetch sends an extension's request to its app's backend:
// the app proxy URL plus path, with a session token naming the store, the
// checkout or order, and the signed-in customer.
func (s *Service) httpExtensionFetch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Only checkout pages ask (a header a form can't send; same origin).
	if r.Header.Get("X-Sooquna-Checkout") == "" {
		httpx.WriteError(w, r, errs.Forbidden("csrf", "Reload the page and try again."))
		return
	}
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			httpx.WriteError(w, r, errs.Forbidden("csrf", "Reload the page and try again."))
			return
		}
	}
	sc := current(ctx)
	if sc.ID == uuid.Nil {
		http.NotFound(w, r)
		return
	}
	var in extFetchInput
	if err := httpx.DecodeJSON(w, r, &in, extFetchMaxBody+4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	method := strings.ToUpper(in.Method)
	if !slices.Contains([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, method) {
		method = http.MethodGet
	}
	if !strings.HasPrefix(in.Path, "/") || strings.HasPrefix(in.Path, "//") || len(in.Path) > 2000 {
		httpx.WriteError(w, r, errs.Invalid("invalid_path", "Use a path on the app's backend, like /offers."))
		return
	}
	if in.Body != nil && len(*in.Body) > extFetchMaxBody {
		httpx.WriteError(w, r, errs.Invalid("too_large", "The request is over 64 KB."))
		return
	}
	if s.limiter != nil {
		if res, err := s.limiter.Allow(ctx, "app_ext_fetch:"+sc.ID.String(), ratelimit.PerMinute(extFetchRequests, extFetchRequests/4)); err == nil && !res.Allowed {
			httpx.WriteError(w, r, errs.RateLimited("rate_limited", "Too many requests.", time.Minute))
			return
		}
	}
	appHandle := chi.URLParam(r, "app")
	var target *extTarget
	err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		target, err = s.extFetchTarget(ctx, tx, appHandle, in)
		return err
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	secret, err := s.partnerSecret(ctx, target.partner)
	if err != nil {
		httpx.WriteError(w, r, errs.Unavailable("app_unavailable", "The app didn't answer.", err))
		return
	}
	u, err := url.Parse(strings.TrimRight(target.base, "/") + in.Path)
	if err != nil || u.Scheme != "https" && !s.allowPrivate {
		httpx.WriteError(w, r, errs.Invalid("invalid_path", "Use a path on the app's backend, like /offers."))
		return
	}
	now := s.now().UTC()
	claims := map[string]any{
		"iss": "https://" + r.Host, "dest": sc.Handle, "aud": target.clientID, "sub": target.customer, "store_id": sc.ID, "store": sc.Handle,
		"extension": in.Extension, "exp": now.Add(sessionTokenTTL).Unix(), "nbf": now.Add(-5 * time.Second).Unix(), "iat": now.Unix(), "jti": ids.New().String(),
	}
	if target.checkoutID != nil {
		claims["checkout_id"] = *target.checkoutID
	}
	if target.orderID != nil {
		claims["order_id"] = *target.orderID
	}
	var body io.Reader
	if in.Body != nil && method != http.MethodGet {
		body = strings.NewReader(*in.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body) //nolint:gosec // G704: sent through netsafe (public addresses only, checked at every dial)
	if err != nil {
		httpx.WriteError(w, r, errs.Unavailable("app_unavailable", "The app didn't answer.", err))
		return
	}
	req.Header.Set("Authorization", "Bearer "+signJWT(secret, claims))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Sooquna-Shop", sc.Handle)
	if in.ContentType != "" && len(in.ContentType) < 200 {
		req.Header.Set("Content-Type", in.ContentType)
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.proxyClient().Do(req)
	if err != nil {
		s.log.InfoContext(ctx, "app extension fetch", "client_id", target.clientID, "error", err)
		httpx.WriteError(w, r, errs.Unavailable("app_unavailable", "The app didn't answer.", err))
		return
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, extFetchMaxAnswer+1))
	if err != nil || len(out) > extFetchMaxAnswer {
		httpx.WriteError(w, r, errs.Unavailable("app_answer_too_large", "The app's answer is too large.", err))
		return
	}
	if !utf8.Valid(out) {
		httpx.WriteError(w, r, errs.Unavailable("app_answer_binary", "The app answered with something that isn't text.", nil))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ExtensionAnswer{Status: resp.StatusCode, Body: string(out), ContentType: resp.Header.Get("Content-Type")})
}

type extTarget struct {
	base, clientID      string
	partner             uuid.UUID
	customer            string
	checkoutID, orderID *uuid.UUID
}

// extFetchTarget finds the app's backend for an extension that may call it
// on the page's checkout or order.
func (s *Service) extFetchTarget(ctx context.Context, tx db.TenantTx, appHandle string, in extFetchInput) (*extTarget, error) {
	notFound := errs.NotFound("extension_not_found", "This app has no such extension here.")
	list, err := s.storeExtensions(ctx, tx, KindCheckoutUI)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(x storeExt) bool { return x.app.handle == appHandle && x.ext.Handle == in.Extension })
	if i < 0 {
		return nil, notFound
	}
	x := list[i]
	if network, _ := x.ext.Config["network_access"].(bool); !network {
		return nil, errs.Forbidden("no_network_access", "This extension didn't ask for network access.")
	}
	m, err := s.installedManifest(ctx, &x.app.versionID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.AppProxy == nil || m.AppProxy.URL == "" {
		return nil, notFound
	}
	t := &extTarget{base: m.AppProxy.URL, partner: x.app.partner}
	if err := s.platform.QueryRow(ctx, `SELECT client_id FROM partner_apps WHERE id = $1`, x.app.partner).Scan(&t.clientID); err != nil {
		return nil, err
	}
	// The page's checkout or order: the token is the page's secret.
	var customer *uuid.UUID
	switch {
	case in.Checkout != "" && len(in.Checkout) <= 100:
		var id uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id, customer_id FROM checkouts WHERE token = $1`, in.Checkout).Scan(&id, &customer); err != nil {
			return nil, notFound
		}
		t.checkoutID = &id
	case in.Order != "" && len(in.Order) <= 100:
		var id uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id, customer_id FROM orders WHERE token = $1`, in.Order).Scan(&id, &customer); err != nil {
			return nil, notFound
		}
		t.orderID = &id
	default:
		return nil, notFound
	}
	if customer != nil {
		t.customer = customer.String()
	}
	return t, nil
}

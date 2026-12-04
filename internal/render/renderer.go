package render

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/media/mediaurl"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

type Config struct {
	// MediaBaseURL is the image transform host (https://cdn.sooquna-cdn.com).
	MediaBaseURL string
	Signer       mediaurl.Signer
	Argon2       identity.Argon2Params
	IPSource     httpx.ClientIPSource
	// AdminURL may frame the storefront (theme editor, module 20).
	AdminURL string
	// PublicPort is added to redirects to the primary domain (dev: 8443).
	PublicPort string
}

type Renderer struct {
	cfg       Config
	tdb       *db.TenantDB
	themes    *theme.Service
	media     *media.Service
	checkout  *checkout.Service
	customers *customers.Service
	hasher    *identity.Hasher
	limiter   *ratelimit.Limiter
	content   *content.Service
	search    *search.Service
	rc        redis.Cmdable
	gates     gates
	features  FeatureSource
	analytics Analytics
	loyalty   Loyalty   // rewards program (specs-v2/50)
	apps      AppSource // installed apps' blocks and embeds (specs-v2/43)
	cache     themeCache
	appCache  appThemes
	launch    LaunchPreviewer // launch event previews (specs-v2/57)
	log       *slog.Logger
}

func New(cfg Config, tdb *db.TenantDB, rc redis.Cmdable, themes *theme.Service, ms *media.Service, co *checkout.Service, cust *customers.Service,
	limiter *ratelimit.Limiter, log *slog.Logger) *Renderer {
	if co != nil {
		co.SetThemedCart(true)
	}
	return &Renderer{cfg: cfg, tdb: tdb, themes: themes, media: ms, checkout: co, customers: cust, hasher: identity.NewHasher(cfg.Argon2), limiter: limiter, rc: rc,
		cache: themeCache{m: map[uuid.UUID]*compiled{}}, log: log}
}

const (
	previewCookie  = "sooquna_preview_theme"
	passwordCookie = "storefront_digest"
)

// Routes mounts the themed storefront. Mount it after the other storefront
// modules (cart API, checkout, accounts): it owns everything they don't.
func (r *Renderer) Routes(rt chi.Router) {
	rt.Get("/", r.page("index", r.prepIndex))
	rt.Get("/products/{handle}", r.productRoute)
	rt.Get("/collections", r.page("list-collections", r.prepListCollections))
	rt.Get("/collections/{handle}", r.page("collection", r.prepCollection))
	rt.Get("/collections/{handle}/products/{product}", r.productRoute)
	rt.Get("/blogs/{blog}", func(w http.ResponseWriter, req *http.Request) {
		if h, ok := strings.CutSuffix(chi.URLParam(req, "blog"), ".atom"); ok {
			r.httpAtom(w, req, h)
			return
		}
		r.page("blog", r.prepBlog)(w, req)
	})
	r.contentRoutes(rt)
	rt.Get("/search", r.limited(r.page("search", r.prepSearch)))
	rt.Get("/search/suggest.json", r.limited(r.httpSuggest))
	rt.Get("/search/suggest", r.limited(r.page("search", r.prepSuggest)))
	rt.Get("/cart", r.page("cart", r.prepCart))
	rt.Get("/wishlist", r.page("wishlist", r.prepWishlist))
	rt.Get("/browsing_context_suggestions.json", r.httpBrowsingContext)
	rt.Get("/custom/{name}", r.page("custom_page", r.prepCustomPage))
	rt.Get("/recommendations/products", r.page("product", r.prepRecommendations))
	rt.Get("/recommendations/products.json", r.httpRecommendationsJSON)
	rt.Get("/password", r.page("password", r.prepPassword))
	rt.Post("/password", r.httpPassword)
	rt.Post("/contact", r.httpContact)
	rt.Post("/localization", r.httpLocalization)
	rt.Get("/cdn/shop/t/{theme}/assets/{file}", r.httpAsset)
	rt.Get("/cdn/sooquna/3d/{version}/*", r.httpModelViewer)
	rt.Get("/cdn/apps/{version}/assets/*", r.httpAppAsset)
	r.seoRoutes(rt)
	rt.NotFound(r.page("404", r.prep404))
}

// ---------- the render pipeline ----------

type prepFn func(st *state, w http.ResponseWriter) (status int, err error)

var errHandled = errors.New("response written")

// page renders a page type: theme lookup, password gate, data, template,
// layout; ?sections= / ?section_id= answer with just those sections.
func (r *Renderer) page(pageType string, prep prepFn) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		sc, ok := tenancy.FromContext(req.Context())
		if !ok {
			http.NotFound(w, req)
			return
		}
		// Page cache first: a hit needs no database and no theme.
		cacheable := r.rc != nil && cacheableRequest(req) && sc.StorefrontMode() == tenancy.StorefrontOpen
		var key string
		if cacheable {
			var err error
			if key, err = r.pageKey(req.Context(), sc, req); err != nil {
				cacheable = false
			} else if p, hit := r.cacheGet(req.Context(), key); hit {
				r.write(w, sc, pageType, p.status, p.ctype, p.body, true, "HIT")
				return
			}
		}
		release, err := r.gates.acquire(req.Context(), sc.ID)
		if err != nil {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "This store is very busy. Please try again in a moment.", http.StatusServiceUnavailable)
			return
		}
		defer release()
		ctx, cancel := context.WithTimeout(req.Context(), 2*renderBudget)
		defer cancel()
		var out []byte
		var status int
		var ctype = "text/html; charset=utf-8"
		shareable := cacheable
		err = r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
			st, err := r.newState(ctx, tx, req, sc, w)
			if err != nil {
				return err
			}
			defer st.close(ctx)
			st.pageType, st.templateName = pageType, pageType
			if st.badLocale != "" {
				// A language the store doesn't publish: the same page in the primary language.
				target := st.req.URL.Path
				if st.req.URL.RawQuery != "" {
					target += "?" + st.req.URL.RawQuery
				}
				http.Redirect(w, req, target, http.StatusFound)
				return errHandled
			}
			if pageType != "password" && st.locked() {
				http.Redirect(w, req, st.rootURL()+"/password", http.StatusFound)
				return errHandled
			}
			if st.preview || st.shopSettings().passwordProtected {
				shareable = false // personal (preview) or not public yet
			}
			// "Force redirect even if the page exists" (21 §4).
			if target, kind, ok := content.LookupRedirect(ctx, tx, req.URL.Path, req.URL.RawQuery, true); ok {
				http.Redirect(w, req, target, kind) //nolint:gosec // the merchant's own redirect
				return errHandled
			}
			if prefs := st.prefs(); len(prefs.BlockedCountries) > 0 {
				shareable = false // depends on the visitor's country
				if c := strings.ToUpper(req.Header.Get("CF-IPCountry")); c != "" && slices.Contains(prefs.BlockedCountries, c) {
					status, out = http.StatusForbidden, []byte(blockedPage(st))
					return nil
				}
			}
			if status, err = prep(st, w); err != nil {
				return err
			}
			st.finishGlobals()
			if ids := sectionIDs(req); ids != nil {
				out, ctype = st.renderSectionsAPI(ids, req.URL.Query().Get("section_id") != "")
				return nil
			}
			tpl := st.templatePath(st.templateName, st.templateSuffix)
			var content string
			switch {
			case st.policyHTML != "":
				content, st.layout = st.policyHTML, "theme"
			case strings.HasPrefix(st.templateName, "custom_pages/"):
				st.layout = "theme"
				if c := st.c.schema(st.templateName); c.Layout != nil && (*c.Layout == "none" || *c.Layout == "false") {
					st.layout = ""
				}
				content, err = st.renderFile(st.templateName, nil)
				if err != nil {
					content += st.errorHTML(st.templateName, err)
				}
			case tpl == "" && builtinTemplates[st.templateName]:
				content, st.layout = st.builtinTemplate(), "theme"
			case tpl == "":
				content = st.errorHTML("templates/"+st.templateName, fmt.Errorf("the theme has no %s template", st.templateName))
				st.layout = "theme"
			default:
				content = st.renderTemplate(tpl)
			}
			if pageType == "password" && st.layout == "theme" && st.c.has("layout/password.liquid") {
				st.layout = "password"
			}
			page := st.renderLayout(content)
			if st.previewing() && !st.design {
				page = injectBeforeBody(page, previewBar(st))
			}
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("render took too long: %w", err)
			}
			out = []byte(page)
			return nil
		})
		if errors.Is(err, errHandled) {
			return
		}
		if err != nil {
			r.log.ErrorContext(req.Context(), "storefront page failed", slog.String("store", sc.Handle), slog.String("path", req.URL.Path), slog.Any("error", err))
			http.Error(w, "This page can't be shown right now.", http.StatusInternalServerError)
			return
		}
		if len(out) > 5<<20 {
			http.Error(w, "This page is too large.", http.StatusInternalServerError)
			return
		}
		if status == 0 {
			status = http.StatusOK
		}
		if shareable && (status == http.StatusOK || status == http.StatusNotFound) {
			r.cacheSet(context.WithoutCancel(req.Context()), key, cachedPage{status: status, ctype: ctype, body: out})
		} else {
			shareable = false
		}
		r.write(w, sc, pageType, status, ctype, out, shareable, "MISS")
	}
}

// noindexPages are never in search results (specs 17 §6).
var noindexPages = map[string]bool{"search": true, "cart": true, "password": true, "404": true, "wishlist": true}

// write sends a page with the storefront's security and caching headers.
func (r *Renderer) write(w http.ResponseWriter, sc tenancy.StoreContext, pageType string, status int, ctype string, body []byte, shared bool, cacheState string) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), browsing-topics=()")
	// Themes run merchant JS, so scripts aren't restricted; framing (only the
	// admin's theme editor), plugins and <base> hijacks are.
	frame := "'self'"
	if r.cfg.AdminURL != "" {
		frame += " " + strings.TrimRight(r.cfg.AdminURL, "/")
	}
	h.Set("Content-Security-Policy", "frame-ancestors "+frame+"; object-src 'none'; base-uri 'self'; upgrade-insecure-requests")
	if noindexPages[pageType] || sc.StorefrontMode() != tenancy.StorefrontOpen {
		h.Set("X-Robots-Tag", "noindex")
	}
	h.Set("X-Cache", cacheState)
	cacheHeaders(h, shared, sc.ID.String())
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func sectionIDs(req *http.Request) []string {
	q := req.URL.Query()
	if id := q.Get("section_id"); id != "" {
		return []string{id}
	}
	if s := q.Get("sections"); s != "" {
		ids := strings.Split(s, ",")
		if len(ids) > 5 {
			ids = ids[:5]
		}
		return ids
	}
	return nil
}

// renderSectionsAPI renders sections by id (specs 17 §5): the page's own
// template and group sections, or any section file by type.
func (st *state) renderSectionsAPI(ids []string, single bool) ([]byte, string) {
	out := map[string]any{}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		sd, group, ok := st.findSection(id)
		if !ok {
			out[id] = nil
			continue
		}
		out[id] = st.renderSection(id, sd, group)
	}
	if single {
		s, _ := out[ids[0]].(string)
		return []byte(s), "text/html; charset=utf-8"
	}
	b, _ := json.Marshal(out)
	return b, "application/json"
}

func (st *state) findSection(id string) (themepkg.SectionData, string, bool) {
	switch {
	case strings.HasPrefix(id, "template--"):
		if t := st.c.jsonTemplate(st.templatePath(st.templateName, st.templateSuffix)); t != nil {
			if sd, ok := t.Sections[strings.TrimPrefix(id, "template--")]; ok {
				return sd, "", true
			}
		}
	case strings.HasPrefix(id, "sections--"):
		group, key, ok := strings.Cut(strings.TrimPrefix(id, "sections--"), "__")
		if ok && snippetName.MatchString(group) {
			if g := st.c.jsonTemplate("sections/" + group + ".json"); g != nil {
				if sd, ok := g.Sections[key]; ok {
					return sd, "sooquna-section-group-" + group, true
				}
			}
		}
	default:
		if snippetName.MatchString(id) && st.c.has("sections/"+id+".liquid") {
			return themepkg.SectionData{Type: id}, "", true
		}
	}
	return themepkg.SectionData{}, "", false
}

// ---------- state ----------

func (r *Renderer) newState(ctx context.Context, tx db.TenantTx, req *http.Request, sc tenancy.StoreContext, w http.ResponseWriter) (*state, error) {
	st := &state{r: r, ctx: ctx, tx: tx, req: req, sc: sc, styles: map[string]bool{}, counters: map[string]int{}, role: "main", globals: map[string]any{}}
	st.l = &loader{ctx: ctx, tx: tx, r: r, st: st, products: map[uuid.UUID]*Obj{}, colls: map[uuid.UUID]*Obj{}, assets: map[uuid.UUID]media.Asset{}}
	// A launch preview first: its theme and changes are what the page shows.
	if err := r.applyLaunch(ctx, tx, req, sc, w, st); err != nil {
		return nil, err
	}
	// Which theme: the visual editor (design token), a preview link (staff), else the live one.
	themeID := uuid.Nil
	if tok := req.URL.Query().Get("design_token"); tok != "" {
		if id, ok := r.themes.ResolveDesign(ctx, sc.ID, tok); ok {
			themeID, st.design, st.designToken = id, true, tok
		}
	}
	if themeID != uuid.Nil {
		// design mode: no preview cookie, the token travels in every URL
	} else if tok := req.URL.Query().Get("preview_theme"); tok != "" || req.URL.Query().Has("preview_theme") {
		if id, ok := r.themes.ResolvePreview(ctx, sc.ID, tok); ok {
			themeID = id
			http.SetCookie(w, &http.Cookie{Name: previewCookie, Value: tok, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 86400})
		} else {
			http.SetCookie(w, &http.Cookie{Name: previewCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		}
	} else if c, err := req.Cookie(previewCookie); err == nil {
		if id, ok := r.themes.ResolvePreview(ctx, sc.ID, c.Value); ok {
			themeID = id
		}
	}
	var version int
	if themeID != uuid.Nil {
		v, err := r.themes.Version(ctx, tx, themeID)
		if err != nil {
			themeID = uuid.Nil
		} else {
			version = v
			st.preview = true
		}
	}
	if themeID == uuid.Nil {
		id, v, err := r.themes.EnsureMain(ctx, tx)
		if err != nil {
			return nil, err
		}
		themeID, version = id, v
	}
	var c *compiled
	if st.launchSP == nil { // a launch preview's theme files aren't shared
		c = r.cache.get(themeID, version)
	}
	if c == nil {
		snap, err := r.themes.LoadSnapshot(ctx, tx, themeID)
		if err != nil {
			return nil, err
		}
		assets, err := r.themes.AssetShas(ctx, tx, themeID)
		if err != nil {
			return nil, err
		}
		c = compile(snap, assets)
		if st.launchSP == nil {
			r.cache.put(c)
		}
	}
	if r.apps != nil {
		layer, err := r.apps.ThemeApps(ctx, tx)
		if err != nil {
			r.log.WarnContext(ctx, "storefront: installed apps", "error", err)
		} else if layer != nil && (len(layer.Files) > 0 || len(layer.Embeds) > 0) {
			c = r.withApps(c, layer)
		}
	}
	st.c = c
	if st.design {
		draft, _, err := r.themes.DraftFiles(ctx, tx, themeID)
		if err != nil {
			return nil, err
		}
		if len(draft) > 0 {
			st.c = c.overlay(draft)
		}
	}
	if st.preview {
		var role string
		_ = tx.QueryRow(ctx, `SELECT role::text FROM themes WHERE id = $1`, themeID).Scan(&role)
		st.role = role
	}
	st.lang = st.langOf()
	st.layout = "theme"
	return st, nil
}

// previewing: a staff preview link is active (preview bar, inline errors).
func (st *state) previewing() bool { return st.preview }

// langOf: the /xx path prefix (set by LocaleMiddleware) when the store
// publishes that language, else the primary language.
func (st *state) langOf() string {
	if l, ok := st.ctx.Value(langKey{}).(string); ok && l != st.primaryLang() {
		if st.localeAllowed(l) {
			return l
		}
		st.badLocale = l
	}
	return st.primaryLang()
}

func (st *state) rootURL() string {
	if st.lang != st.primaryLang() {
		return "/" + st.lang
	}
	return ""
}

// primaryLang is the language served without a URL prefix: the store's
// primary language. Every other published language lives under /{lang};
// theme texts fall back to the theme's default where it lacks one.
func (st *state) primaryLang() string {
	if l := strings.ToLower(st.sc.PrimaryLocale); l != "" {
		return l
	}
	return st.c.defaultLang
}

func (st *state) origin() string {
	scheme := "https"
	if st.req.TLS == nil && strings.HasPrefix(st.req.Host, "localhost") {
		scheme = "http"
	}
	return scheme + "://" + st.req.Host
}

type storeSettings struct {
	email, phone      string
	passwordProtected bool
	passwordHash      string
	brand             map[string]any
	paymentTypes      []any
}

func (st *state) settingsRow() storeSettings {
	var s storeSettings
	var brand []byte
	var hash *string
	err := st.tx.QueryRow(st.ctx, `SELECT coalesce(contact_email::text, ''), support_phone, password_protected, storefront_password_hash, brand
		FROM store_settings`).Scan(&s.email, &s.phone, &s.passwordProtected, &hash, &brand)
	if err != nil {
		st.logErr("store_settings", err)
	}
	if hash != nil {
		s.passwordHash = *hash
	}
	_ = json.Unmarshal(brand, &s.brand)
	s.paymentTypes = []any{}
	rows, err := st.tx.Query(st.ctx, `SELECT provider FROM payment_providers WHERE enabled ORDER BY provider`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var p string
			if rows.Scan(&p) == nil {
				switch p {
				case "skipcash", "qnb", "sadad", "myfatoorah", "tap":
					s.paymentTypes = append(s.paymentTypes, "visa", "master")
				case "bank_transfer", "manual":
				default:
					s.paymentTypes = append(s.paymentTypes, p)
				}
			}
		}
	}
	return s
}

// locked: the store is behind its password (until launch) or closed, and
// this visitor hasn't entered the password or come through a staff preview.
func (st *state) locked() bool {
	if st.preview {
		return false
	}
	mode := st.sc.StorefrontMode()
	if mode != tenancy.StorefrontOpen {
		return true
	}
	s := st.shopSettings()
	if !s.passwordProtected {
		return false
	}
	c, err := st.req.Cookie(passwordCookie)
	return err != nil || s.passwordHash == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(passwordDigest(st.sc.ID, s.passwordHash))) != 1
}

func passwordDigest(storeID uuid.UUID, hash string) string {
	h := sha256.Sum256([]byte(storeID.String() + "|" + hash))
	return hex.EncodeToString(h[:])
}

func (st *state) shopSettings() storeSettings {
	if st.globals == nil {
		st.globals = map[string]any{}
	}
	if s, ok := st.globals["__settings"].(storeSettings); ok {
		return s
	}
	s := st.settingsRow()
	st.globals["__settings"] = s
	return s
}

// finishGlobals sets the objects every template can use.
func (st *state) finishGlobals() {
	g := st.globals
	s := st.shopSettings()
	delete(g, "__settings")
	origin := st.origin()
	shop := newObj("shop", st.sc.Name, map[string]any{"name": st.sc.Name, "email": s.email, "phone": s.phone, "url": origin,
		"secure_url": origin, "domain": st.req.Host, "permanent_domain": st.req.Host, "currency": st.sc.Currency,
		"money_format": "{{amount}} " + st.sc.Currency, "money_with_currency_format": "{{amount}} " + st.sc.Currency,
		"locale": st.lang, "description": "", "enabled_payment_types": s.paymentTypes, "policies": []any{},
		"customer_accounts_enabled": true, "customer_accounts_optional": true, "id": st.sc.ID.String(), "brand": s.brand,
		"published_locales": st.languages(), "password_message": st.prefs().PasswordMessage})
	shop.lazy = func(k string) (any, bool) {
		switch k {
		case "metafields":
			return st.l.metafields("store", st.sc.ID), true
		case "policies":
			return st.l.policies(), true
		case "reviews":
			return st.storeReviewsObj(), true
		case "refund_policy", "privacy_policy", "terms_of_service", "shipping_policy", "contact_information", "legal_notice":
			want := map[string]string{"refund_policy": "refund", "privacy_policy": "privacy", "terms_of_service": "terms", "shipping_policy": "shipping",
				"contact_information": "contact", "legal_notice": "legal"}[k]
			for _, p := range st.l.policies() {
				if p.(*Obj).Str("kind") == want {
					return p, true
				}
			}
			return nil, true
		}
		return nil, false
	}
	g["shop"] = shop
	g["settings"] = st.l.settingsObj(st.c.settingsDefs, st.c.settings)
	root := st.rootURL()
	locale := map[string]any{"iso_code": st.lang, "name": langName(st.lang), "endonym_name": langName(st.lang), "primary": st.lang == st.primaryLang(),
		"root_url": root + "/", "direction": localize.Dir(st.lang)}
	g["request"] = map[string]any{"host": st.req.Host, "path": st.req.URL.Path, "origin": origin, "locale": locale, "page_type": st.pageType,
		"design_mode": st.design, "visual_preview_mode": st.design}
	g["routes"] = map[string]any{"root_url": root + "/", "account_url": "/account", "account_login_url": "/account/login",
		"account_logout_url": "/account/logout", "account_register_url": "/account/register", "account_addresses_url": "/account/addresses",
		"account_recover_url": "/account/recover", "cart_url": root + "/cart", "cart_add_url": "/cart/add", "cart_change_url": "/cart/change",
		"cart_update_url": "/cart/update", "cart_clear_url": "/cart/clear", "collections_url": root + "/collections",
		"all_products_collection_url": root + "/collections/all", "search_url": root + "/search", "predictive_search_url": root + "/search/suggest",
		"product_recommendations_url": root + "/recommendations/products"}
	langs := st.languages()
	available := make([]any, 0, len(langs))
	for _, l := range langs {
		available = append(available, map[string]any{"iso_code": l, "name": langName(l.(string)), "endonym_name": langName(l.(string)),
			"primary": l == st.primaryLang(), "root_url": map[bool]string{true: "/", false: "/" + l.(string)}[l == st.primaryLang()]})
	}
	country := map[string]any{"iso_code": st.sc.Country, "name": st.sc.Country, "currency": map[string]any{"iso_code": st.sc.Currency, "symbol": st.sc.Currency}}
	g["localization"] = map[string]any{"language": locale, "available_languages": nonNil(available), "country": country,
		"available_countries": []any{country}}
	g["linklists"] = &Obj{kind: "linklists", fields: map[string]any{}, lazy: func(k string) (any, bool) {
		v, ok := st.linklists()[k]
		return v, ok
	}}
	g["collections"] = &Obj{kind: "collections", fields: map[string]any{}, lazy: func(k string) (any, bool) {
		if k == "all" {
			return st.l.allProductsCollection(), true
		}
		c, err := st.l.collectionByHandle(k)
		if err != nil || c == nil {
			return nil, false
		}
		return c, true
	}, iter: func() []any {
		cs, err := st.l.allCollections(250)
		if err != nil {
			st.logErr("collections", err)
		}
		return list(cs)
	}}
	g["all_products"] = &Obj{kind: "all_products", fields: map[string]any{}, lazy: func(k string) (any, bool) {
		p, err := st.l.productByHandle(k)
		if err != nil || p == nil {
			return nil, false
		}
		return p, true
	}}
	g["pages"] = &Obj{kind: "pages", fields: map[string]any{}, lazy: func(k string) (any, bool) {
		p, _, err := st.l.pageByHandle(k)
		if err != nil || p == nil {
			return nil, false
		}
		return p, true
	}}
	g["blogs"] = &Obj{kind: "blogs", fields: map[string]any{}, lazy: func(k string) (any, bool) {
		b, err := st.l.blogByHandle(k)
		if err != nil || b == nil {
			return nil, false
		}
		return st.l.blogObj(b, ""), true
	}}
	prefs := st.prefs()
	if st.pageType == "index" {
		if prefs.HomeTitle != "" {
			g["page_title"] = prefs.HomeTitle
		}
		if prefs.HomeDescription != "" {
			g["page_description"] = prefs.HomeDescription
		}
	}
	if _, ok := g["page_image"]; !ok && prefs.ShareImageAssetID != nil {
		if img := st.l.imageObj(*prefs.ShareImageAssetID, st.sc.Name, 1); img != nil {
			g["page_image"] = img
		}
	}
	g["cart"] = st.cartObj()
	g["features"] = st.featuresObj()
	g["recently_viewed"] = st.recentlyViewedObj()
	g["customer"] = st.customerObj()
	st.loyaltyGlobals(g)
	g["theme"] = map[string]any{"id": st.c.id.String(), "name": st.c.name, "role": st.role}
	g["template"] = newObj("template", st.templateName, map[string]any{"name": st.templateName, "suffix": nilIfEmpty(st.templateSuffix),
		"directory": nil})
	g["powered_by_link"] = html(`<a target="_blank" rel="nofollow" href="https://sooquna.com">Powered by Sooquna</a>`)
	g["current_page"] = max(1, atoi(st.query("page")))
	if _, ok := g["page_title"]; !ok {
		g["page_title"] = st.sc.Name
	}
	if _, ok := g["canonical_url"]; !ok {
		g["canonical_url"] = origin + st.req.URL.Path
	}
	// Paginated pages are their own canonical (page 2 isn't page 1).
	if p := atoi(st.query("page")); p > 1 {
		g["canonical_url"] = str(g["canonical_url"]) + "?page=" + strconv.Itoa(p)
	}
	if _, ok := g["page_description"]; !ok {
		g["page_description"] = ""
	}
}

// languages: the store's published languages, primary first.
func (st *state) languages() []any {
	langs := st.published()
	out := make([]any, 0, len(langs))
	for _, l := range langs {
		out = append(out, l)
	}
	return out
}

func langName(l string) string {
	if lang := localize.LanguageOf(l); lang != nil {
		return lang.Endonym
	}
	return l
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// cartObj loads the cart (Sooquna cart JSON) on first use.
func (st *state) cartObj() *Obj {
	var data map[string]any
	load := func() map[string]any {
		if data == nil {
			var err error
			if st.r.checkout != nil {
				data, err = st.r.checkout.ThemeCart(st.req)
			}
			if err != nil || data == nil {
				if err != nil {
					st.logErr("cart", err)
				}
				data = map[string]any{"item_count": int64(0), "items": []any{}, "total_price": int64(0), "currency": st.sc.Currency}
			}
			if items, ok := data["items"].([]any); ok {
				st.translateCartItems(items)
				for _, it := range items {
					if m, ok := it.(map[string]any); ok {
						m["variant"] = map[string]any{"id": m["variant_id"], "title": m["variant_title"], "image": m["image"]}
						m["product"] = map[string]any{"id": m["product_id"], "title": m["product_title"], "url": m["url"], "handle": m["handle"],
							"vendor": m["vendor"], "featured_image": m["image"]}
						m["options_with_values"] = []any{}
					}
				}
			}
			data["empty?"] = toInt(data["item_count"]) == 0
		}
		return data
	}
	return &Obj{kind: "cart", fields: map[string]any{}, str: "", lazy: func(k string) (any, bool) {
		if k == "free_shipping_threshold" {
			return st.freeShippingThreshold(), true
		}
		v, ok := load()[k]
		return v, ok
	}}
}

func (st *state) customerObj() any {
	if st.r.customers == nil {
		return nil
	}
	c, err := st.req.Cookie(customers.SessionCookie)
	if err != nil {
		return nil
	}
	sess, err := st.r.customers.SessionFor(st.ctx, c.Value)
	if err != nil {
		return nil
	}
	var first, last, email string
	var orders int64
	if err := st.tx.QueryRow(st.ctx, `SELECT first_name, last_name, coalesce(email::text, ''), orders_count FROM customers WHERE id = $1`,
		sess.CustomerID).Scan(&first, &last, &email, &orders); err != nil {
		return nil
	}
	name := strings.TrimSpace(first + " " + last)
	st.customerID = &sess.CustomerID
	return newObj("customer", name, map[string]any{"id": sess.CustomerID.String(), "first_name": first, "last_name": last, "name": name,
		"email": email, "orders_count": orders, "has_account": true})
}

// ---------- page preparation ----------

func (r *Renderer) prepIndex(st *state, w http.ResponseWriter) (int, error) {
	st.globals["page_title"] = st.sc.Name
	return 0, nil
}

func (r *Renderer) productRoute(w http.ResponseWriter, req *http.Request) {
	handle := chi.URLParam(req, "handle")
	if p := chi.URLParam(req, "product"); p != "" {
		handle = p
	}
	for _, ext := range []string{".js", ".json", ".oembed"} {
		if strings.HasSuffix(handle, ext) {
			r.httpProductJSON(w, req, strings.TrimSuffix(handle, ext), ext)
			return
		}
	}
	r.page("product", r.prepProduct)(w, req)
}

func (r *Renderer) prepProduct(st *state, w http.ResponseWriter) (int, error) {
	handle := chi.URLParam(st.req, "handle")
	if p := chi.URLParam(st.req, "product"); p != "" {
		handle = p
	}
	st.selectedVariant = st.query("variant")
	p, err := st.l.productByHandle(handle)
	if err != nil {
		return 0, err
	}
	if p == nil {
		return r.prep404(st, w)
	}
	// A combined listing's parent isn't sold: show its first child.
	if id, err := uuid.Parse(p.Str("id")); err == nil {
		if to := st.l.familyEntry(id); to != "" {
			http.Redirect(w, st.req, st.rootURL()+to, http.StatusFound)
			return 0, errHandled
		}
	}
	st.globals["product"] = p
	st.templateSuffix = p.Str("template_suffix")
	if v := st.query("view"); v != "" && snippetName.MatchString(v) {
		st.templateSuffix = v
	}
	st.globals["page_title"] = firstNonEmpty(p.Str("seo_title"), p.Str("title"))
	st.globals["page_description"] = firstNonEmpty(p.Str("seo_description"), metaDescription(stripTags(str(p.Get("description")))))
	st.globals["canonical_url"] = st.origin() + p.Str("url")
	st.globals["recommendations"] = st.recommendationsObj(p)
	return 0, nil
}

func (st *state) recommendationsObj(p *Obj) *Obj {
	o := newObj("recommendations", "", map[string]any{"performed": true, "intent": "related"})
	o.lazy = func(k string) (any, bool) {
		switch k {
		case "products":
			id, _ := uuid.Parse(p.Str("id"))
			limit := max(1, min(atoi(st.query("limit")), 10))
			if st.query("limit") == "" {
				limit = 4
			}
			items, err := st.l.recommendations(id, limit)
			if err != nil {
				st.logErr("recommendations", err)
			}
			return nonNil(items), true
		case "products_count":
			ps, _ := o.Get("products").([]any)
			return len(ps), true
		}
		return nil, false
	}
	return o
}

func (r *Renderer) prepRecommendations(st *state, w http.ResponseWriter) (int, error) {
	id, err := uuid.Parse(st.query("product_id"))
	if err != nil {
		return r.prep404(st, w)
	}
	ps, err := st.l.productsByIDs([]uuid.UUID{id})
	if err != nil || len(ps) == 0 {
		return r.prep404(st, w)
	}
	st.globals["product"] = ps[0]
	st.globals["recommendations"] = st.recommendationsObj(ps[0])
	return 0, nil
}

func (r *Renderer) prepCollection(st *state, w http.ResponseWriter) (int, error) {
	handle := chi.URLParam(st.req, "handle")
	var c *Obj
	if handle == "all" {
		c = st.l.allProductsCollection()
	} else {
		var err error
		if c, err = st.l.collectionByHandle(handle); err != nil {
			return 0, err
		}
	}
	if c == nil {
		return r.prep404(st, w)
	}
	st.globals["collection"] = c
	st.templateSuffix = c.Str("template_suffix")
	st.globals["page_title"] = firstNonEmpty(c.Str("seo_title"), c.Str("title"))
	st.globals["page_description"] = firstNonEmpty(c.Str("seo_description"), metaDescription(stripTags(str(c.Get("description")))))
	st.globals["canonical_url"] = st.origin() + c.Str("url")
	return 0, nil
}

func (r *Renderer) prepListCollections(st *state, w http.ResponseWriter) (int, error) {
	st.globals["page_title"] = st.translate("collections.general.title", "Collections")
	return 0, nil
}

func (r *Renderer) prepCart(st *state, w http.ResponseWriter) (int, error) {
	st.globals["page_title"] = st.translate("sections.cart.title", "Your cart")
	return 0, nil
}

func (r *Renderer) prepCustomPage(st *state, w http.ResponseWriter) (int, error) {
	name := chi.URLParam(st.req, "name")
	p := "custom_pages/" + name + ".liquid"
	if !snippetName.MatchString(name) || !st.c.has(p) {
		return r.prep404(st, w)
	}
	schema := st.c.schema(p)
	st.templateName = p
	st.pageType = "custom_page"
	settings := st.l.settingsObj(schema.Settings, nil)
	title := firstNonEmpty(schema.SEO["title"], schema.Name, name)
	st.globals["custom_page"] = newObj("custom_page", title, map[string]any{"name": name, "title": title, "url": st.rootURL() + "/custom/" + name, "settings": settings})
	st.globals["page_title"] = title
	st.globals["page_description"] = schema.SEO["description"]
	return 0, nil
}

func (r *Renderer) prep404(st *state, w http.ResponseWriter) (int, error) {
	if w != nil {
		handled, err := r.notFound(st, w)
		if err != nil {
			return 0, err
		}
		if handled {
			return 0, errHandled
		}
		if st.pageType == "metaobject" {
			return 0, nil
		}
	}
	st.pageType, st.templateName, st.templateSuffix = "404", "404", ""
	st.globals["page_title"] = st.translate("templates.404.title", "Page not found")
	return http.StatusNotFound, nil
}

func (r *Renderer) prepPassword(st *state, w http.ResponseWriter) (int, error) {
	if !st.locked() {
		http.Redirect(w, st.req, st.rootURL()+"/", http.StatusFound)
		return 0, errHandled
	}
	st.globals["page_title"] = st.sc.Name
	if st.query("error") != "" {
		st.globals["form_error"] = st.translate("general.password_page.login_form_error", "Wrong password!")
	}
	return 0, nil
}

func (r *Renderer) httpPassword(w http.ResponseWriter, req *http.Request) {
	sc, ok := tenancy.FromContext(req.Context())
	if !ok {
		http.NotFound(w, req)
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, 4<<10)
	if err := req.ParseForm(); err != nil {
		http.Redirect(w, req, "/password?error=1", http.StatusSeeOther)
		return
	}
	var hash *string
	ctx := req.Context()
	_ = r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT storefront_password_hash FROM store_settings`).Scan(&hash)
	})
	pw := req.PostForm.Get("password")
	if hash == nil || *hash == "" || pw == "" {
		r.hasher.VerifyDummy(pw)
		http.Redirect(w, req, "/password?error=1", http.StatusSeeOther)
		return
	}
	if ok, _, err := r.hasher.Verify(pw, *hash); err != nil || !ok {
		http.Redirect(w, req, "/password?error=1", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: passwordCookie, Value: passwordDigest(sc.ID, *hash), Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode, MaxAge: 30 * 86400})
	http.Redirect(w, req, "/", http.StatusSeeOther)
}

// httpContact handles storefront forms posted to /contact. The newsletter
// ("customer") form subscribes the email; the contact form arrives with
// online store content (module 21).
func (r *Renderer) httpContact(w http.ResponseWriter, req *http.Request) {
	sc, ok := tenancy.FromContext(req.Context())
	if !ok {
		http.NotFound(w, req)
		return
	}
	if r.limiter != nil {
		key := "sf_form:" + sc.ID.String() + ":" + httpx.ClientIP(req, r.cfg.IPSource).String()
		if res, err := r.limiter.Allow(req.Context(), key, ratelimit.PerMinute(5, 5)); err == nil && !res.Allowed {
			http.Error(w, "Too many requests. Try again in a minute.", http.StatusTooManyRequests)
			return
		}
	}
	req.Body = http.MaxBytesReader(w, req.Body, 16<<10)
	if err := req.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	back := "/"
	if ref, err := url.Parse(req.Referer()); err == nil && (ref.Host == "" || ref.Host == req.Host) && strings.HasPrefix(ref.Path, "/") {
		back = ref.Path
	}
	typ := req.PostForm.Get("form_type")
	if typ == "contact" && r.content != nil {
		ctx := req.Context()
		fields := map[string]string{}
		for k, v := range req.PostForm {
			if name, ok := strings.CutPrefix(k, "contact["); ok && len(v) > 0 {
				name = strings.TrimSuffix(name, "]")
				switch name {
				case "name", "email", "phone", "body", "website":
				default:
					fields[name] = v[0]
				}
			}
		}
		err := r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
			return r.content.SubmitContact(ctx, tx, content.ContactInput{Name: req.PostForm.Get("contact[name]"), Email: req.PostForm.Get("contact[email]"),
				Phone: req.PostForm.Get("contact[phone]"), Body: req.PostForm.Get("contact[body]"), Fields: fields, PageURL: back,
				IP: httpx.ClientIP(req, r.cfg.IPSource), Honey: req.PostForm.Get("contact[website]")})
		})
		q := "?form_type=contact&contact_posted=true#contact_form"
		if err != nil {
			q = "?form_type=contact&contact_error=email#contact_form"
		}
		http.Redirect(w, req, back+q, http.StatusSeeOther) //nolint:gosec // same-host path only
		return
	}
	// Newsletter sign-ups: {% form 'customer' %} (Sooquna's) or {% form 'newsletter' %}.
	if (typ != "customer" && typ != "newsletter") || r.customers == nil {
		http.Redirect(w, req, back, http.StatusSeeOther) //nolint:gosec // same-host path only
		return
	}
	var tags []string
	if t := strings.TrimSpace(req.PostForm.Get("contact[tags]")); t != "" {
		for _, x := range strings.Split(t, ",") {
			if x = strings.TrimSpace(x); x != "" && len(x) <= 40 {
				tags = append(tags, x)
			}
		}
	}
	ctx := req.Context()
	err := r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		return r.customers.NewsletterSignup(ctx, tx, req.PostForm.Get("contact[email]"), tags)
	})
	q := "?form_type=" + typ + "&contact_posted=true"
	if err != nil {
		q = "?form_type=" + typ + "&contact_error=email"
	}
	http.Redirect(w, req, back+q, http.StatusSeeOther) //nolint:gosec // same-host path only
}

// ---------- assets ----------

func (r *Renderer) httpAsset(w http.ResponseWriter, req *http.Request) {
	sc, ok := tenancy.FromContext(req.Context())
	themeID, err := uuid.Parse(chi.URLParam(req, "theme"))
	file := chi.URLParam(req, "file")
	p := "assets/" + file
	if !ok || err != nil || !themepkg.ValidPath(p) {
		http.NotFound(w, req)
		return
	}
	var b []byte
	var sha string
	ctx := req.Context()
	err = r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		b, sha, err = r.themes.Asset(ctx, tx, themeID, p)
		return err
	})
	if err != nil {
		http.NotFound(w, req)
		return
	}
	etag := `"` + sha[:16] + `"`
	h := w.Header()
	ctype := mime.TypeByExtension(path.Ext(file))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	if strings.HasSuffix(file, ".svg") {
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	}
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", etag)
	if v := req.URL.Query().Get("v"); v != "" && strings.HasPrefix(sha, v) {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "public, max-age=300")
	}
	if req.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(b)
}

// ---------- JSON endpoints ----------

// withState runs fn with a render state outside a page (JSON endpoints).
func (r *Renderer) withState(w http.ResponseWriter, req *http.Request, fn func(st *state) (any, int)) {
	sc, ok := tenancy.FromContext(req.Context())
	if !ok {
		http.NotFound(w, req)
		return
	}
	var out any
	status := http.StatusOK
	ctx := req.Context()
	err := r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		st, err := r.newState(ctx, tx, req, sc, w)
		if err != nil {
			return err
		}
		defer st.close(ctx)
		if st.locked() {
			status = http.StatusUnauthorized
			out = map[string]any{"status": 401, "message": "Unauthorized"}
			return nil
		}
		st.globals = map[string]any{}
		out, status = fn(st)
		return nil
	})
	if err != nil {
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	b, _ := json.Marshal(out)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// httpProductJSON is Sooquna's /products/{handle}.js.
func (r *Renderer) httpProductJSON(w http.ResponseWriter, req *http.Request, handle, _ string) {
	r.withState(w, req, func(st *state) (any, int) {
		p, err := st.l.productByHandle(handle)
		if err != nil || p == nil {
			return map[string]any{"status": 404, "message": "Not found"}, http.StatusNotFound
		}
		return productJSON(st, p), http.StatusOK
	})
}

func productJSON(st *state, p *Obj) map[string]any {
	imgs := p.Get("images").([]any)
	images := make([]any, 0, len(imgs))
	for _, im := range imgs {
		images = append(images, st.imageURL(im, map[string]any{"width": 1200}))
	}
	vs := p.Get("variants").([]any)
	variants := make([]any, 0, len(vs))
	for _, v := range vs {
		vo := v.(*Obj)
		m := map[string]any{"id": vo.Get("id"), "title": vo.Get("title"), "option1": vo.Get("option1"), "option2": vo.Get("option2"),
			"option3": vo.Get("option3"), "sku": vo.Get("sku"), "requires_shipping": vo.Get("requires_shipping"), "taxable": vo.Get("taxable"),
			"available": vo.Get("available"), "name": p.Str("title") + " - " + vo.Str("title"), "options": vo.Get("options"), "price": vo.Get("price"),
			"weight": vo.Get("weight"), "compare_at_price": vo.Get("compare_at_price"), "inventory_management": vo.Get("inventory_management"),
			"barcode": vo.Get("barcode"), "featured_image": nil}
		if img := vo.Get("featured_image"); img != nil {
			m["featured_image"] = map[string]any{"src": st.imageURL(img, map[string]any{"width": 1200}), "alt": img.(*Obj).Str("alt")}
		}
		variants = append(variants, m)
	}
	ows := p.Get("options_with_values").([]any)
	options := make([]any, 0, len(ows))
	for _, o := range ows {
		oo := o.(*Obj)
		var vals []any
		for _, v := range oo.Get("values").([]any) {
			vals = append(vals, v.(*Obj).Str("name"))
		}
		options = append(options, map[string]any{"name": oo.Str("name"), "position": oo.Get("position"), "values": nonNil(vals)})
	}
	out := map[string]any{"id": p.Get("id"), "title": p.Get("title"), "handle": p.Get("handle"), "description": str(p.Get("description")),
		"vendor": p.Get("vendor"), "type": p.Get("type"), "tags": p.Get("tags"), "price": p.Get("price"), "price_min": p.Get("price_min"),
		"price_max": p.Get("price_max"), "available": p.Get("available"), "price_varies": p.Get("price_varies"),
		"compare_at_price": p.Get("compare_at_price"), "compare_at_price_min": p.Get("compare_at_price_min"),
		"compare_at_price_max": p.Get("compare_at_price_max"), "variants": nonNil(variants), "images": nonNil(images),
		"options": nonNil(options), "url": p.Get("url"), "featured_image": nil, "published_at": p.Get("published_at"), "created_at": p.Get("created_at")}
	if len(images) > 0 {
		out["featured_image"] = images[0]
	}
	return out
}

// httpSuggest is /search/suggest.json (products).
func (r *Renderer) httpRecommendationsJSON(w http.ResponseWriter, req *http.Request) {
	r.withState(w, req, func(st *state) (any, int) {
		id, err := uuid.Parse(st.query("product_id"))
		if err != nil {
			return map[string]any{"status": 404}, http.StatusNotFound
		}
		items, err := st.l.recommendations(id, max(1, min(atoi(firstNonEmpty(st.query("limit"), "4")), 10)))
		if err != nil {
			return map[string]any{"status": 500}, http.StatusInternalServerError
		}
		var out []any
		for _, it := range items {
			out = append(out, productJSON(st, it.(*Obj)))
		}
		return map[string]any{"products": nonNil(out)}, http.StatusOK
	})
}

// limited caps expensive endpoints (search) per visitor and store (specs 17 §8).
func (r *Renderer) limited(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if r.limiter != nil {
			if sc, ok := tenancy.FromContext(req.Context()); ok {
				key := "sf_search:" + sc.ID.String() + ":" + httpx.ClientIP(req, r.cfg.IPSource).String()
				if res, err := r.limiter.Allow(req.Context(), key, ratelimit.PerMinute(60, 30)); err == nil && !res.Allowed {
					w.Header().Set("Retry-After", strconv.Itoa(int(res.RetryAfter.Seconds())+1))
					http.Error(w, "Too many searches. Try again in a moment.", http.StatusTooManyRequests)
					return
				}
			}
		}
		next(w, req)
	}
}

// PrimaryDomain 301s storefront requests on other hosts (old handles, www,
// extra custom domains) to the store's primary domain, keeping the path.
func (r *Renderer) PrimaryDomain(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		sc, ok := tenancy.FromContext(req.Context())
		if !ok || sc.PrimaryHost == "" || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
			next.ServeHTTP(w, req)
			return
		}
		host, err := tenancy.NormalizeHost(req.Host)
		if err != nil || host == sc.PrimaryHost || slices.Contains(sc.NoRedirectHosts, host) {
			next.ServeHTTP(w, req)
			return
		}
		target := "https://" + sc.PrimaryHost
		if r.cfg.PublicPort != "" && r.cfg.PublicPort != "443" {
			target += ":" + r.cfg.PublicPort
		}
		http.Redirect(w, req, target+req.URL.RequestURI(), http.StatusMovedPermanently) //nolint:gosec // host is the store's own primary domain
	})
}

// ---------- locale prefix ----------

type langKey struct{}

// LocaleMiddleware serves /ar/... (and every other language the platform
// offers) as that language's storefront (specs 28): the prefix is stripped
// before routing and remembered; the render checks the store publishes it.
func LocaleMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := req.URL.Path
		for _, lang := range localize.Languages {
			l := lang.Code
			if p == "/"+l || strings.HasPrefix(p, "/"+l+"/") {
				r2 := req.Clone(i18n.WithPathLocale(context.WithValue(req.Context(), langKey{}, l), l))
				r2.URL.Path = strings.TrimPrefix(p, "/"+l)
				if r2.URL.Path == "" {
					r2.URL.Path = "/"
				}
				// Under r.Mount chi routes on its own copy of the path.
				if rctx := chi.RouteContext(req.Context()); rctx != nil && rctx.RoutePath != "" {
					if rp := strings.TrimPrefix(rctx.RoutePath, "/"+l); rp != rctx.RoutePath {
						rctx.RoutePath = cmp.Or(rp, "/")
					}
				}
				next.ServeHTTP(w, r2)
				return
			}
		}
		next.ServeHTTP(w, req)
	})
}

// httpLocalization is the theme's language (and country) form (specs 28
// §7): it remembers the choice and goes to the same page in that language.
func (r *Renderer) httpLocalization(w http.ResponseWriter, req *http.Request) {
	sc, ok := tenancy.FromContext(req.Context())
	if !ok {
		http.NotFound(w, req)
		return
	}
	_ = req.ParseForm()
	want := strings.ToLower(strings.TrimSpace(req.PostForm.Get("locale_code")))
	back := req.PostForm.Get("return_to")
	if back == "" || !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.ContainsAny(back, "\r\n\\") {
		back = "/"
	}
	// The path without any language prefix.
	for _, lang := range localize.Languages {
		if back == "/"+lang.Code || strings.HasPrefix(back, "/"+lang.Code+"/") || strings.HasPrefix(back, "/"+lang.Code+"?") {
			back = cmp.Or(strings.TrimPrefix(back, "/"+lang.Code), "/")
			if strings.HasPrefix(back, "?") {
				back = "/" + back
			}
			break
		}
	}
	primary := strings.ToLower(sc.PrimaryLocale)
	ctx := req.Context()
	var published []string
	_ = r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		published, err = localize.Published(ctx, tx, primary)
		return err
	})
	if !slices.Contains(published, want) {
		want = primary
	}
	// Not HttpOnly: the language suggestion reads it (it only names a language).
	http.SetCookie(w, &http.Cookie{Name: "localization", Value: want, Path: "/", MaxAge: 365 * 86400, Secure: true, SameSite: http.SameSiteLaxMode}) //nolint:gosec // see above
	if want != primary {
		back = "/" + want + strings.TrimSuffix(back, "/")
		if back == "/"+want {
			back += "/"
		}
	}
	http.Redirect(w, req, back, http.StatusSeeOther) //nolint:gosec // back is a same-site path: checked above (leading /, no //, backslash or CR/LF)
}

// ---------- helpers ----------

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// metaDescription cuts text to what search engines show (160 characters).
func metaDescription(s string) string {
	const n = 160
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

func injectBeforeBody(page, bar string) string {
	if i := strings.LastIndex(page, "</body>"); i >= 0 {
		return page[:i] + bar + page[i:]
	}
	return page + bar
}

func previewBar(st *state) string {
	return `<div style="position:fixed;inset-inline:12px;bottom:12px;z-index:2147483647;display:flex;gap:12px;align-items:center;justify-content:space-between;` +
		`padding:10px 14px;border-radius:10px;background:#111;color:#fff;font:13px/1.4 system-ui,sans-serif;box-shadow:0 8px 24px rgba(0,0,0,.25)">` +
		previewLabel(st) + `<a href="/?` + map[bool]string{true: "preview_launch=", false: "preview_theme="}[st.launchName != ""] +
		`" style="color:#fff;text-decoration:underline">Exit preview</a></div>`
}

// prefs loads Online Store > Preferences once per render.
func (st *state) prefs() content.StorefrontPrefs {
	if st.prefsLoaded == nil {
		p := content.LoadStorefrontPrefs(st.ctx, st.tx)
		if t := st.l.one("shop", "shop"); t != nil {
			p.HomeTitle, p.HomeDescription = or(t, "home_title", p.HomeTitle), or(t, "home_description", p.HomeDescription)
			p.PasswordMessage = or(t, "password_message", p.PasswordMessage)
		}
		st.prefsLoaded = &p
	}
	return *st.prefsLoaded
}

func blockedPage(st *state) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` +
		esc(st.sc.Name) + `</title></head><body style="font:16px/1.5 system-ui,sans-serif;display:grid;place-content:center;min-height:100vh;margin:0;text-align:center">` +
		`<h1 style="font-size:1.4rem">` + esc(st.sc.Name) + `</h1><p>This store isn't available in your country.</p></body></html>`
}

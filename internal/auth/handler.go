// Package auth is the accounts.sooquna.com web layer (specs 01 §6): server-rendered
// pages, the same-site JSON API they call, social sign-in, and the glue the
// OAuth server needs (current session, login and consent URLs).
package auth

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

//go:embed locales/*.json
var localesFS embed.FS

// Messages is the accounts pages catalog.
var Messages = i18n.MustLoad(localesFS, "locales")

// Cookies. __Host- cookies are Secure, Path=/, host-only (specs 01 §7).
const (
	cookieSession = "__Host-sooquna_sid"
	cookieDevice  = "__Host-sooquna_device"
	cookieCSRF    = "__Host-sooquna_csrf"
	cookieMFA     = "__Host-sooquna_mfa"
	cookieSocial  = "__Host-sooquna_social"
	cookieLang    = "sooquna_lang"
	headerCSRF    = "X-CSRF-Token"
)

type Config struct {
	BaseURL          string // https://accounts.sooquna.com
	Env              config.Env
	ClientIPSource   httpx.ClientIPSource
	TurnstileSiteKey string
	TurnstileSecret  string
	Google           GoogleConfig
	Apple            AppleConfig
	// AssetVersion is set from a hash of the static files (cache busting).
	AssetVersion string
	// SiteURL is the public website (help, privacy, terms links); derived
	// from BaseURL when empty (accounts.sooquna.com -> sooquna.com).
	SiteURL string
	// AdminURL is the admin (https://admin.sooquna.com): the account page
	// sends the user back there once two-step verification is on.
	AdminURL string
	// SignupPerMinute: sign-ups allowed per minute from one address (5 when
	// 0). End-to-end runs raise it: every test signs up from the runner.
	SignupPerMinute int
}

type Handler struct {
	cfg       Config
	ids       *identity.Service
	oauth     *oauth.Server
	limiter   *ratelimit.Limiter
	keyring   crypto.Keyring
	log       *slog.Logger
	pages     map[string]*template.Template
	social    map[string]*socialProvider
	turnstile *Turnstile
}

func New(cfg Config, ids *identity.Service, oauthSrv *oauth.Server, limiter *ratelimit.Limiter, keyring crypto.Keyring, log *slog.Logger) (*Handler, error) {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	// Static files are cached for a year: their URLs carry a hash of their
	// contents, so any change gets a new URL (the commit alone is "unknown"
	// in development, which kept browsers on stale CSS).
	cfg.AssetVersion = staticVersion()
	if cfg.SiteURL == "" {
		cfg.SiteURL = strings.Replace(cfg.BaseURL, "://accounts.", "://", 1)
	}
	cfg.SiteURL = strings.TrimRight(cfg.SiteURL, "/")
	if cfg.ClientIPSource == "" {
		cfg.ClientIPSource = httpx.IPFromRemoteAddr
	}
	h := &Handler{cfg: cfg, ids: ids, oauth: oauthSrv, limiter: limiter, keyring: keyring, log: log,
		social: map[string]*socialProvider{}}
	if cfg.TurnstileSecret != "" {
		h.turnstile = NewTurnstile(cfg.TurnstileSecret)
	} else if cfg.Env == config.EnvProduction || cfg.Env == config.EnvStaging {
		return nil, errors.New("auth: TURNSTILE_SECRET is required outside local/test")
	}
	if err := h.parseTemplates(); err != nil {
		return nil, err
	}
	if cfg.Google.ClientID != "" {
		h.social["google"] = newGoogle(cfg.Google, cfg.BaseURL)
	}
	if cfg.Apple.ClientID != "" {
		p, err := newApple(cfg.Apple, cfg.BaseURL)
		if err != nil {
			return nil, err
		}
		h.social["apple"] = p
	}
	return h, nil
}

// Routes mounts pages, API and static assets on the accounts host.
func (h *Handler) Routes(r chi.Router) {
	r.Group(func(r chi.Router) { h.routes(r) })
}

// SecurityHeaders is exported so the host router can apply the same headers to
// the OAuth endpoints served on the accounts host.
func SecurityHeaders(next http.Handler) http.Handler { return securityHeaders(next) }

func (h *Handler) routes(r chi.Router) {
	r.Use(securityHeaders, h.locale)
	static, _ := fs.Sub(staticFS, "static")
	r.Handle("/static/*", http.StripPrefix("/static/", cacheForever(http.FileServerFS(static))))

	r.Get("/", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/account", http.StatusFound) })
	r.Get("/login", h.loginPage)
	r.Get("/signup", h.signupPage)
	r.Get("/login/mfa", h.mfaPage)
	r.Get("/forgot", h.forgotPage)
	r.Get("/reset", h.resetPage)
	r.Get("/verify-email", h.verifyPage)
	r.Get("/consent", h.consentPage)
	r.Get("/account", h.accountPage)
	r.Get("/login/{provider}", h.socialStart)
	r.Get("/login/{provider}/callback", h.socialCallback)
	r.Post("/login/{provider}/callback", h.socialCallback) // Apple uses form_post

	r.Route("/api", func(r chi.Router) {
		r.Use(h.csrf)
		h.apiRoutes(r)
	})
}

// ---------- oauth.Accounts ----------

func (h *Handler) Current(r *http.Request) (identity.Session, identity.User, bool) {
	c, err := r.Cookie(cookieSession)
	if err != nil || c.Value == "" {
		return identity.Session{}, identity.User{}, false
	}
	s, u, err := h.ids.SessionByToken(r.Context(), c.Value, h.client(r))
	return s, u, err == nil
}

func (h *Handler) LoginURL(returnTo string) string {
	return "/login?" + url.Values{"return_to": {returnTo}}.Encode()
}

// ReauthURL shows the password (and second factor) form even though a session
// exists; plain LoginURL would bounce a signed-in user straight back.
func (h *Handler) ReauthURL(returnTo string) string {
	return "/login?" + url.Values{"reauth": {"1"}, "return_to": {returnTo}}.Encode()
}

func (h *Handler) SignupURL(returnTo string) string {
	return "/signup?" + url.Values{"return_to": {returnTo}}.Encode()
}

func (h *Handler) ConsentURL(returnTo string) string {
	return "/consent?" + url.Values{"return_to": {returnTo}}.Encode()
}

// ---------- request helpers ----------

func (h *Handler) client(r *http.Request) identity.Client {
	c := identity.Client{IP: httpx.ClientIP(r, h.cfg.ClientIPSource), UserAgent: r.UserAgent()}
	if d, err := r.Cookie(cookieDevice); err == nil {
		c.DeviceID = d.Value
	}
	return c
}

func (h *Handler) currentPtr(r *http.Request) *identity.Session {
	if s, _, ok := h.Current(r); ok {
		return &s
	}
	return nil
}

func setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration, sameSite http.SameSite) {
	// Always Secure+HttpOnly; SameSite is chosen per cookie (None only for the
	// encrypted, state-bound social sign-in cookie, see socialStart).
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: SameSite is a deliberate per-cookie parameter
		Name: name, Value: value, Path: "/", MaxAge: int(maxAge.Seconds()),
		Secure: true, HttpOnly: true, SameSite: sameSite,
	})
}

func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// setSession sets the session cookie. Lax (not Strict): third-party apps send
// the browser here with a cross-site top-level GET to /oauth/authorize, and the
// user must still be recognised. POSTs are CSRF-protected separately.
func (h *Handler) setSession(w http.ResponseWriter, token string) {
	setCookie(w, cookieSession, token, 90*24*time.Hour, http.SameSiteLaxMode)
}

// ensureDevice gives the browser a long-lived random id for new-device alerts.
func ensureDevice(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieDevice); err == nil && len(c.Value) >= 32 {
		return
	}
	setCookie(w, cookieDevice, crypto.NewToken(), 400*24*time.Hour, http.SameSiteLaxMode)
}

// ensureCSRF returns the double-submit token, setting the cookie if needed.
func ensureCSRF(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(cookieCSRF); err == nil && len(c.Value) >= 32 {
		return c.Value
	}
	t := crypto.NewToken()
	setCookie(w, cookieCSRF, t, 12*time.Hour, http.SameSiteStrictMode)
	return t
}

// csrf protects the cookie-authenticated JSON API: the X-CSRF-Token header must
// match the cookie (double submit), and a cross-origin Origin is refused.
func (h *Handler) csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			c, err := r.Cookie(cookieCSRF)
			ok := err == nil && c.Value != "" && crypto.Equal([]byte(c.Value), []byte(r.Header.Get(headerCSRF)))
			if origin := r.Header.Get("Origin"); origin != "" && origin != h.cfg.BaseURL {
				ok = false
			}
			if !ok {
				httpx.WriteError(w, r, errs.Forbidden("csrf_failed", "Your session expired. Reload the page and try again."))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// securityHeaders: strict CSP (no inline script), no framing, HSTS (specs 01 §7).
func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self' https://challenges.cloudflare.com; " +
		"frame-src https://challenges.cloudflare.com; style-src 'self'; img-src 'self' data:; " +
		"connect-src 'self'; font-src 'self'; form-action 'self'; frame-ancestors 'none'; " +
		"base-uri 'none'; object-src 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", csp)
		hd.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		hd.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), publickey-credentials-get=(self), publickey-credentials-create=(self)")
		hd.Set("Cross-Origin-Opener-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			hd.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// staticVersion hashes every embedded static file.
func staticVersion() string {
	h := sha256.New()
	_ = fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := staticFS.ReadFile(p)
		if err != nil {
			return err
		}
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func cacheForever(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		next.ServeHTTP(w, r)
	})
}

// ---------- locale ----------

type localeKey struct{}

// locale picks a platform language: ?lang= (remembered in a cookie) >
// cookie > English. The browser's languages aren't used: another language
// only when someone chooses it.
func (h *Handler) locale(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pref := ""
		if l := r.URL.Query().Get("lang"); i18n.Known(l) {
			pref = l
			setCookie(w, cookieLang, l, 365*24*time.Hour, http.SameSiteLaxMode)
		} else if c, err := r.Cookie(cookieLang); err == nil {
			pref = c.Value
		}
		loc := i18n.Negotiate(pref, "")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), localeKey{}, loc)))
	})
}

func localeOf(r *http.Request) string {
	if l, ok := r.Context().Value(localeKey{}).(string); ok {
		return l
	}
	return i18n.Default
}

// ---------- return_to ----------

// adminContinue is where the account page sends the user back to after
// turning on two-step verification: only the admin's step-up sign-in
// (/bff/login), which signs in again with the new second factor and returns
// to the page the user was on. Anything else is dropped (no open redirect).
func (h *Handler) adminContinue(raw string) string {
	if raw == "" || h.cfg.AdminURL == "" {
		return ""
	}
	u, err := url.Parse(raw)
	admin, aerr := url.Parse(h.cfg.AdminURL)
	if err != nil || aerr != nil || u.Scheme != admin.Scheme || u.Host != admin.Host || u.Path != "/bff/login" || u.User != nil {
		return ""
	}
	return u.String()
}

// Allowed post-login destinations on this host. Anything else falls back to
// /account, so return_to cannot be used as an open redirect.
var returnPrefixes = []string{"/oauth/authorize?", "/account", "/consent?"}

func safeReturnTo(p string) string {
	if p == "" || p[0] != '/' || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n") {
		return "/account"
	}
	for _, pre := range returnPrefixes {
		if strings.HasPrefix(p, pre) {
			return p
		}
	}
	return "/account"
}

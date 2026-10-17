package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
)

// Cookie names. __Host- cookies are Secure, Path=/ and host-only (specs 01 §7).
const (
	bffTxCookie      = "__Host-sooquna_bff_tx"
	bffRefreshCookie = "__Host-sooquna_admin_rt"
	bffCSRFHeader    = "X-Requested-With"
	bffCSRFValue     = "sooquna-admin"
)

// BFF is the thin backend-for-frontend for the admin SPA (specs 01 §3): it
// runs the authorization-code + PKCE flow as the public client "sooquna-admin",
// keeps the refresh token in an httpOnly SameSite=Strict cookie on the admin
// host, and hands the SPA short-lived access tokens to keep in memory only.
type BFF struct {
	ClientID string
	Scopes   []string
	AdminURL string // https://admin.sooquna.com
	Issuer   string // browser-facing authorization server

	token   http.Handler // the authorization server's token endpoint, called in-process
	revoke  http.Handler
	keyring crypto.Keyring
	rc      redis.Cmdable
	log     *slog.Logger
}

func NewBFF(s *Server, adminURL string, keyring crypto.Keyring, rc redis.Cmdable, log *slog.Logger) *BFF {
	return &BFF{
		ClientID: "sooquna-admin", Scopes: []string{"openid", "profile", "email", "offline_access", "admin"},
		AdminURL: strings.TrimRight(adminURL, "/"), Issuer: s.cfg.Issuer,
		token: http.HandlerFunc(s.token), revoke: http.HandlerFunc(s.revoke),
		keyring: keyring, rc: rc, log: log,
	}
}

func (b *BFF) Routes(r chi.Router) {
	r.Get("/bff/login", b.login)
	r.Get("/bff/callback", b.callback)
	r.Post("/bff/token", b.refresh)
	r.Post("/bff/logout", b.logout)
}

func (b *BFF) RedirectURI() string { return b.AdminURL + "/bff/callback" }

type bffTx struct {
	State    string    `json:"s"`
	Verifier string    `json:"v"`
	Nonce    string    `json:"n"`
	ReturnTo string    `json:"r"`
	Expires  time.Time `json:"e"`
}

var bffTxAAD = []byte("bff_tx")

// login starts authorization. ?return_to=/path (same-origin only);
// ?step_up=1 forces re-authentication for sensitive actions; ?signup=1 starts
// at sign-up and ?lang=ar picks the sign-in pages' language (the website's
// "Create your store" links).
func (b *BFF) login(w http.ResponseWriter, r *http.Request) {
	tx := bffTx{
		State: crypto.NewToken(), Verifier: crypto.NewToken(), Nonce: crypto.NewToken(),
		ReturnTo: safeReturnPath(r.URL.Query().Get("return_to")), Expires: time.Now().Add(10 * time.Minute),
	}
	raw, _ := json.Marshal(tx)
	enc, err := b.keyring.Encrypt(raw, bffTxAAD)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: bffTxCookie, Value: base64.RawURLEncoding.EncodeToString(enc), Path: "/",
		MaxAge: 600, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, // returns via top-level redirect
	})
	sum := sha256.Sum256([]byte(tx.Verifier))
	q := url.Values{
		"client_id": {b.ClientID}, "response_type": {"code"}, "redirect_uri": {b.RedirectURI()},
		"scope": {strings.Join(b.Scopes, " ")}, "state": {tx.State}, "nonce": {tx.Nonce},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}
	if r.URL.Query().Get("step_up") == "1" {
		q.Set("prompt", "login")
	} else if r.URL.Query().Get("signup") == "1" {
		q.Set("prompt", "create")
	}
	if l := r.URL.Query().Get("lang"); i18n.Known(l) {
		q.Set("ui_locales", l)
	}
	http.Redirect(w, r, b.Issuer+"/oauth/authorize?"+q.Encode(), http.StatusFound)
}

func (b *BFF) readTx(r *http.Request) (bffTx, bool) {
	var tx bffTx
	c, err := r.Cookie(bffTxCookie)
	if err != nil {
		return tx, false
	}
	enc, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return tx, false
	}
	raw, err := b.keyring.Decrypt(enc, bffTxAAD)
	if err != nil || json.Unmarshal(raw, &tx) != nil || time.Now().After(tx.Expires) {
		return tx, false
	}
	return tx, true
}

func (b *BFF) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tx, ok := b.readTx(r)
	http.SetCookie(w, &http.Cookie{Name: bffTxCookie, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if !ok || !crypto.Equal([]byte(tx.State), []byte(q.Get("state"))) {
		httpx.WriteError(w, r, errs.Invalid("invalid_state", "The sign-in attempt expired. Please try again."))
		return
	}
	if e := q.Get("error"); e != "" {
		http.Redirect(w, r, b.AdminURL+"/?auth_error="+url.QueryEscape(e), http.StatusFound)
		return
	}
	tok, status := b.callToken(r.Context(), url.Values{
		"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {b.RedirectURI()},
		"client_id": {b.ClientID}, "code_verifier": {tx.Verifier},
	})
	if status != http.StatusOK || tok.RefreshToken == "" {
		b.log.WarnContext(r.Context(), "bff code exchange failed", slog.Int("status", status), slog.String("error", tok.Error))
		httpx.WriteError(w, r, errs.Unauthenticated("sign_in_failed", "Sign-in failed. Please try again."))
		return
	}
	b.setRefreshCookie(w, tok.RefreshToken)
	http.Redirect(w, r, b.AdminURL+tx.ReturnTo, http.StatusFound)
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error,omitempty"`
}

// callToken invokes the token endpoint in-process (same binary, no network hop).
func (b *BFF) callToken(ctx context.Context, form url.Values) (tokenResponse, int) {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	b.token.ServeHTTP(rec, req)
	var tok tokenResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &tok)
	return tok, rec.Code
}

func (b *BFF) setRefreshCookie(w http.ResponseWriter, rt string) {
	http.SetCookie(w, &http.Cookie{
		Name: bffRefreshCookie, Value: rt, Path: "/", MaxAge: int((90 * 24 * time.Hour).Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: bffRefreshCookie, Value: "", Path: "/", MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

// checkCSRF: the custom header forces a CORS preflight for cross-origin
// callers, Origin must be the admin origin, and the cookie is SameSite=Strict.
func (b *BFF) checkCSRF(r *http.Request) bool {
	if r.Header.Get(bffCSRFHeader) != bffCSRFValue {
		return false
	}
	origin := r.Header.Get("Origin")
	return origin == "" || origin == b.AdminURL
}

// refresh returns a fresh access token. Concurrent calls with the same refresh
// token (several tabs) are collapsed into one rotation; the others reuse its
// result. Without this, the second call would trip refresh-token reuse
// detection and sign the user out.
func (b *BFF) refresh(w http.ResponseWriter, r *http.Request) {
	if !b.checkCSRF(r) {
		httpx.WriteError(w, r, errs.Forbidden("csrf", "Request rejected."))
		return
	}
	c, err := r.Cookie(bffRefreshCookie)
	if err != nil || c.Value == "" {
		httpx.WriteError(w, r, errs.Unauthenticated("not_signed_in", "Not signed in."))
		return
	}
	tok, status, err := b.rotateOnce(r.Context(), c.Value)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	if status != http.StatusOK {
		clearRefreshCookie(w)
		httpx.WriteError(w, r, errs.Unauthenticated("session_ended", "Your session has ended. Please sign in again."))
		return
	}
	b.setRefreshCookie(w, tok.RefreshToken)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"access_token": tok.AccessToken, "token_type": "Bearer", "expires_in": tok.ExpiresIn, "scope": tok.Scope,
	})
}

type rotation struct {
	Tok    tokenResponse `json:"t"`
	Status int           `json:"s"`
}

func (b *BFF) rotateOnce(ctx context.Context, rt string) (tokenResponse, int, error) {
	h := fmt.Sprintf("%x", crypto.HashToken(rt))
	lockKey, resKey := cache.GlobalKey("bff", "lock", h), cache.GlobalKey("bff", "result", h)
	aad := []byte("bff_rotation:" + h)

	readResult := func() (rotation, bool) {
		enc, err := b.rc.Get(ctx, resKey).Bytes()
		if err != nil {
			return rotation{}, false
		}
		raw, err := b.keyring.Decrypt(enc, aad)
		var res rotation
		if err != nil || json.Unmarshal(raw, &res) != nil {
			return rotation{}, false
		}
		return res, true
	}

	won, err := b.rc.SetNX(ctx, lockKey, 1, 10*time.Second).Result()
	if err != nil {
		return tokenResponse{}, 0, err
	}
	if !won {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if res, ok := readResult(); ok {
				return res.Tok, res.Status, nil
			}
			select {
			case <-ctx.Done():
				return tokenResponse{}, 0, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		return tokenResponse{}, 0, errors.New("bff: timed out waiting for concurrent refresh")
	}

	tok, status := b.callToken(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {b.ClientID}})
	raw, _ := json.Marshal(rotation{Tok: tok, Status: status})
	enc, err := b.keyring.Encrypt(raw, aad)
	if err != nil {
		return tokenResponse{}, 0, err
	}
	// Kept briefly so stragglers holding the old cookie get the same answer.
	if err := b.rc.Set(ctx, resKey, enc, 30*time.Second).Err(); err != nil {
		b.log.WarnContext(ctx, "bff: store rotation result failed", slog.Any("error", err))
	}
	return tok, status, nil
}

// logout revokes the refresh token family, clears the cookie and tells the SPA
// where to send the browser to end the accounts session too.
func (b *BFF) logout(w http.ResponseWriter, r *http.Request) {
	if !b.checkCSRF(r) {
		httpx.WriteError(w, r, errs.Forbidden("csrf", "Request rejected."))
		return
	}
	if c, err := r.Cookie(bffRefreshCookie); err == nil && c.Value != "" {
		form := url.Values{"token": {c.Value}, "token_type_hint": {"refresh_token"}, "client_id": {b.ClientID}}
		req := httptest.NewRequestWithContext(r.Context(), http.MethodPost, "/oauth/revoke", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		b.revoke.ServeHTTP(httptest.NewRecorder(), req)
	}
	clearRefreshCookie(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]string{
		"logout_url": b.Issuer + "/logout?" + url.Values{
			"client_id": {b.ClientID}, "post_logout_redirect_uri": {b.AdminURL + "/"},
		}.Encode(),
	})
}

// safeReturnPath accepts only same-origin absolute paths ("/x", not "//host"
// or "/\host"), defaulting to "/".
func safeReturnPath(p string) string {
	if p == "" || p[0] != '/' || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") || strings.ContainsAny(p, "\r\n") {
		return "/"
	}
	return p
}

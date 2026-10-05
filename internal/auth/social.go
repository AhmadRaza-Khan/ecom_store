package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-chi/chi/v5"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

type GoogleConfig struct {
	ClientID     string `env:"GOOGLE_CLIENT_ID"`
	ClientSecret string `env:"GOOGLE_CLIENT_SECRET"`
}

// AppleConfig: ClientID is the Services ID; the client secret is a short-lived
// ES256 JWT signed with the .p8 key (regenerated automatically).
type AppleConfig struct {
	ClientID   string `env:"APPLE_CLIENT_ID"`
	TeamID     string `env:"APPLE_TEAM_ID"`
	KeyID      string `env:"APPLE_KEY_ID"`
	PrivateKey string `env:"APPLE_PRIVATE_KEY"` // PEM (.p8 contents)
}

// socialProvider is an OIDC relying-party configuration. Discovery runs lazily
// on first use so the api boots without reaching Google/Apple.
type socialProvider struct {
	name     string
	issuer   string
	clientID string
	secret   func() (string, error)
	scopes   []string
	pkce     bool
	formPost bool // Apple returns name/email via form_post

	redirectURL string

	mu       sync.Mutex
	oidcProv *oidc.Provider
}

func newGoogle(c GoogleConfig, base string) *socialProvider {
	return &socialProvider{
		name: "google", issuer: "https://accounts.google.com", clientID: c.ClientID,
		secret: func() (string, error) { return c.ClientSecret, nil },
		scopes: []string{oidc.ScopeOpenID, "email", "profile"}, pkce: true,
		redirectURL: base + "/login/google/callback",
	}
}

func newApple(c AppleConfig, base string) (*socialProvider, error) {
	block, _ := pem.Decode([]byte(c.PrivateKey))
	if block == nil {
		return nil, errors.New("auth: APPLE_PRIVATE_KEY is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("auth: APPLE_PRIVATE_KEY: %w", err)
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("auth: APPLE_PRIVATE_KEY must be an EC key")
	}
	var (
		mu      sync.Mutex
		cached  string
		expires time.Time
	)
	secret := func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if time.Now().Before(expires) {
			return cached, nil
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
			(&jose.SignerOptions{}).WithHeader("kid", c.KeyID))
		if err != nil {
			return "", err
		}
		now := time.Now()
		tok, err := jwt.Signed(signer).Claims(jwt.Claims{
			Issuer: c.TeamID, Subject: c.ClientID, Audience: jwt.Audience{"https://appleid.apple.com"},
			IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(24 * time.Hour)),
		}).Serialize()
		if err != nil {
			return "", err
		}
		cached, expires = tok, now.Add(23*time.Hour)
		return cached, nil
	}
	return &socialProvider{
		name: "apple", issuer: "https://appleid.apple.com", clientID: c.ClientID, secret: secret,
		scopes: []string{oidc.ScopeOpenID, "email", "name"}, formPost: true,
		redirectURL: base + "/login/apple/callback",
	}, nil
}

func (p *socialProvider) provider(ctx context.Context) (*oidc.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.oidcProv != nil {
		return p.oidcProv, nil
	}
	prov, err := oidc.NewProvider(ctx, p.issuer)
	if err != nil {
		return nil, fmt.Errorf("auth: %s discovery: %w", p.name, err)
	}
	p.oidcProv = prov
	return prov, nil
}

func (p *socialProvider) oauth2Config(ctx context.Context) (*oauth2.Config, *oidc.Provider, error) {
	prov, err := p.provider(ctx)
	if err != nil {
		return nil, nil, err
	}
	secret, err := p.secret()
	if err != nil {
		return nil, nil, err
	}
	return &oauth2.Config{ClientID: p.clientID, ClientSecret: secret, Endpoint: prov.Endpoint(),
		RedirectURL: p.redirectURL, Scopes: p.scopes}, prov, nil
}

type socialTx struct {
	Provider string    `json:"p"`
	State    string    `json:"s"`
	Nonce    string    `json:"n"`
	Verifier string    `json:"v,omitempty"`
	ReturnTo string    `json:"r"`
	Link     bool      `json:"l,omitempty"`
	Expires  time.Time `json:"e"`
}

var socialAAD = []byte("social_tx")

func (h *Handler) socialStart(w http.ResponseWriter, r *http.Request) {
	p := h.social[chi.URLParam(r, "provider")]
	if p == nil {
		httpx.WriteError(w, r, errs.NotFound("provider_not_found", "Sign-in provider not available."))
		return
	}
	cfg, _, err := p.oauth2Config(r.Context())
	if err != nil {
		h.log.ErrorContext(r.Context(), "social provider unavailable", "provider", p.name, "error", err)
		http.Redirect(w, r, "/login?error=provider_unavailable", http.StatusFound)
		return
	}
	tx := socialTx{Provider: p.name, State: crypto.NewToken(), Nonce: crypto.NewToken(),
		ReturnTo: safeReturnTo(r.URL.Query().Get("return_to")), Link: r.URL.Query().Get("link") == "1",
		Expires: time.Now().Add(10 * time.Minute)}
	opts := []oauth2.AuthCodeOption{oidc.Nonce(tx.Nonce)}
	if p.pkce {
		tx.Verifier = oauth2.GenerateVerifier()
		opts = append(opts, oauth2.S256ChallengeOption(tx.Verifier))
	}
	if p.formPost {
		opts = append(opts, oauth2.SetAuthURLParam("response_mode", "form_post"))
	}
	raw, _ := json.Marshal(tx)
	enc, err := h.keyring.Encrypt(raw, socialAAD)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	// SameSite=None: Apple returns with a cross-site POST (form_post). The value
	// is encrypted and bound to state, which is checked on return.
	setCookie(w, cookieSocial, base64.RawURLEncoding.EncodeToString(enc), 10*time.Minute, http.SameSiteNoneMode)
	http.Redirect(w, r, cfg.AuthCodeURL(tx.State, opts...), http.StatusFound)
}

func (h *Handler) socialCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := h.social[chi.URLParam(r, "provider")]
	if p == nil {
		httpx.WriteError(w, r, errs.NotFound("provider_not_found", "Sign-in provider not available."))
		return
	}
	if err := r.ParseForm(); err != nil { // query (GET) or form_post body (POST)
		http.Redirect(w, r, "/login?error=social", http.StatusFound)
		return
	}
	tx, okTx := h.readSocialTx(r)
	clearCookie(w, cookieSocial)
	if !okTx || tx.Provider != p.name || !crypto.Equal([]byte(tx.State), []byte(r.Form.Get("state"))) || r.Form.Get("code") == "" {
		http.Redirect(w, r, "/login?error=social", http.StatusFound)
		return
	}
	claims, err := h.exchange(ctx, p, tx, r.Form.Get("code"))
	if err != nil {
		h.log.WarnContext(ctx, "social sign-in failed", "provider", p.name, "error", err)
		http.Redirect(w, r, "/login?error=social", http.StatusFound)
		return
	}
	if p.name == "apple" && claims.Name == "" {
		claims.Name = appleName(r.Form.Get("user")) // only sent on the first authorization
	}

	c := h.client(r)
	if tx.Link {
		sess, _, signed := h.Current(r)
		if !signed {
			http.Redirect(w, r, h.LoginURL("/account"), http.StatusFound)
			return
		}
		if err := h.ids.LinkFederated(ctx, sess, claims, c); err != nil {
			if errs.As(err).Code == "step_up_required" {
				http.Redirect(w, r, "/login?reauth=1&return_to=/account", http.StatusFound)
				return
			}
			http.Redirect(w, r, "/account?error="+url.QueryEscape(errs.As(err).Code), http.StatusFound)
			return
		}
		http.Redirect(w, r, "/account?linked=1", http.StatusFound)
		return
	}

	ensureDevice(w, r)
	res, err := h.ids.LoginFederated(ctx, claims, localeOf(r), c, h.currentPtr(r))
	if err != nil {
		http.Redirect(w, r, "/login?error="+url.QueryEscape(errs.As(err).Code), http.StatusFound)
		return
	}
	if res.MFARequired() {
		setCookie(w, cookieMFA, res.MFAToken, 5*time.Minute, http.SameSiteLaxMode)
		http.Redirect(w, r, "/login/mfa?"+url.Values{"return_to": {tx.ReturnTo}}.Encode(), http.StatusFound)
		return
	}
	if res.Token != "" {
		h.setSession(w, res.Token)
	}
	http.Redirect(w, r, tx.ReturnTo, http.StatusFound)
}

func (h *Handler) readSocialTx(r *http.Request) (socialTx, bool) {
	var tx socialTx
	c, err := r.Cookie(cookieSocial)
	if err != nil {
		return tx, false
	}
	enc, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return tx, false
	}
	raw, err := h.keyring.Decrypt(enc, socialAAD)
	if err != nil || json.Unmarshal(raw, &tx) != nil || time.Now().After(tx.Expires) {
		return tx, false
	}
	return tx, true
}

// exchange redeems the code and verifies the ID token (signature, issuer,
// audience, expiry, nonce).
func (h *Handler) exchange(ctx context.Context, p *socialProvider, tx socialTx, code string) (identity.FederatedClaims, error) {
	cfg, prov, err := p.oauth2Config(ctx)
	if err != nil {
		return identity.FederatedClaims{}, err
	}
	var opts []oauth2.AuthCodeOption
	if tx.Verifier != "" {
		opts = append(opts, oauth2.VerifierOption(tx.Verifier))
	}
	tok, err := cfg.Exchange(ctx, code, opts...)
	if err != nil {
		return identity.FederatedClaims{}, fmt.Errorf("exchange: %w", err)
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		return identity.FederatedClaims{}, errors.New("no id_token")
	}
	idt, err := prov.Verifier(&oidc.Config{ClientID: p.clientID}).Verify(ctx, rawID)
	if err != nil {
		return identity.FederatedClaims{}, fmt.Errorf("verify id_token: %w", err)
	}
	// Apple hashes the nonce it echoes back; Google returns it as sent.
	if idt.Nonce != tx.Nonce && idt.Nonce != sha256Hex(tx.Nonce) {
		return identity.FederatedClaims{}, errors.New("nonce mismatch")
	}
	var c struct {
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"` // Apple sends "true" as a string
		Name          string `json:"name"`
	}
	if err := idt.Claims(&c); err != nil {
		return identity.FederatedClaims{}, err
	}
	verified := c.EmailVerified == true || c.EmailVerified == "true"
	return identity.FederatedClaims{Provider: p.name, Subject: idt.Subject, Email: c.Email, EmailVerified: verified, Name: c.Name}, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum)
}

// appleName reads {"name":{"firstName":..,"lastName":..}} from Apple's user field.
func appleName(raw string) string {
	var u struct {
		Name struct {
			FirstName string `json:"firstName"`
			LastName  string `json:"lastName"`
		} `json:"name"`
	}
	if raw == "" || json.Unmarshal([]byte(raw), &u) != nil {
		return ""
	}
	return strings.TrimSpace(u.Name.FirstName + " " + u.Name.LastName)
}

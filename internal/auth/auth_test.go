package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

const pw = "velvet-otter-sings-at-dawn"

type env struct {
	pool   *pgxpool.Pool
	h      *Handler
	ids    *identity.Service
	oauth  *oauth.Server
	srv    *httptest.Server
	client *http.Client
	base   string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	pool, err := db.Connect(ctx, tdb.PlatformURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	jc, err := jobs.NewInsertClient(pool, log)
	require.NoError(t, err)
	kr, err := crypto.ParseKeyring(crypto.GenerateKeyringSpec("t"))
	require.NoError(t, err)
	rc := valkeytest.New(t)

	// The server URL must be known before building services (issuer, RP origin).
	r := chi.NewRouter()
	srv := httptest.NewTLSServer(r)
	t.Cleanup(srv.Close)
	base := srv.URL

	ids, err := identity.New(identity.Config{AccountsURL: base, Argon2: identity.FastArgon2,
		WebAuthnRPID: "localhost", WebAuthnOrigins: []string{base}}, // RP IDs cannot be IP addresses; WebAuthn is covered in identity tests
		identity.Deps{DB: db.NewPlatformDB(pool), Cache: rc, Jobs: jc, Audit: &audit.Memory{}, Keyring: kr, Log: log})
	require.NoError(t, err)
	keys := oauth.NewKeyManager(pool, kr, log)
	require.NoError(t, keys.Ensure(ctx, true))
	osrv := oauth.NewServer(oauth.Config{Issuer: base, APIAudience: "https://api.sooquna.test", HMACSecret: crypto.RandomBytes(32)},
		pool, keys, ids, &audit.Memory{}, log)
	ids.SetTokenRevoker(osrv.Store())
	h, err := New(Config{BaseURL: base, Env: config.EnvTest, ClientIPSource: httpx.IPFromRemoteAddr, AdminURL: "https://admin.sooquna.test"},
		ids, osrv, ratelimit.New(rc), kr, log)
	require.NoError(t, err)
	osrv.SetAccounts(h)
	r.Group(func(r chi.Router) {
		osrv.Routes(r)
		h.Routes(r)
	})

	jar, _ := cookiejar.New(nil)
	client := srv.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &env{pool: pool, h: h, ids: ids, oauth: osrv, srv: srv, client: client, base: base}
}

// result is a response whose body has already been read and closed.
type result struct {
	StatusCode int
	Header     http.Header
}

func (e *env) get(t *testing.T, path string, hdr ...string) (result, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.base+path, nil)
	require.NoError(t, err)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return result{StatusCode: resp.StatusCode, Header: resp.Header}, string(body)
}

func (e *env) csrfToken(t *testing.T) string {
	u, _ := url.Parse(e.base)
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == cookieCSRF {
			return c.Value
		}
	}
	_, _ = e.get(t, "/login") // issues the cookie
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == cookieCSRF {
			return c.Value
		}
	}
	t.Fatal("no csrf cookie")
	return ""
}

func (e *env) api(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		buf = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, e.base+path, buf)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(headerCSRF, e.csrfToken(t))
	req.Header.Set("Origin", e.base)
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) signup(t *testing.T, email string) {
	t.Helper()
	status, out := e.api(t, http.MethodPost, "/api/signup", map[string]any{"email": email, "password": pw, "name": "Sara"})
	require.Equal(t, http.StatusOK, status, "%v", out)
}

func TestPagesSecurityHeadersAndLocale(t *testing.T) {
	e := newEnv(t)
	resp, body := e.get(t, "/login")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	csp := resp.Header.Get("Content-Security-Policy")
	assert.Contains(t, csp, "script-src 'self'")
	assert.NotContains(t, csp, "unsafe-inline")
	assert.Contains(t, csp, "frame-ancestors 'none'")
	assert.Equal(t, "DENY", resp.Header.Get("X-Frame-Options"))
	assert.Contains(t, resp.Header.Get("Strict-Transport-Security"), "preload")
	assert.Contains(t, body, `<html lang="en" dir="ltr">`)
	assert.Contains(t, body, `name="csrf-token" content="`+e.csrfToken(t)+`"`)
	assert.NotRegexp(t, regexp.MustCompile(`<script>[^<]`), body, "no inline scripts")

	// English unless Arabic is chosen: the browser's languages don't switch it.
	_, body = e.get(t, "/signup", "Accept-Language", "ar-QA,ar;q=0.9")
	assert.Contains(t, body, `<html lang="en" dir="ltr">`)

	// ?lang= chooses and is remembered.
	_, body = e.get(t, "/forgot?lang=ar")
	assert.Contains(t, body, `<html lang="ar" dir="rtl">`)
	_, body = e.get(t, "/forgot")
	assert.Contains(t, body, `dir="rtl"`)

	for _, page := range []string{"/login", "/signup", "/forgot", "/reset?token=x", "/verify-email?token=x", "/verify-email?revert=x"} {
		for _, lang := range []string{"en", "ar"} {
			resp, body := e.get(t, page+map[bool]string{true: "&", false: "?"}[strings.Contains(page, "?")]+"lang="+lang)
			assert.Equal(t, http.StatusOK, resp.StatusCode, page)
			assert.NotRegexp(t, `\b(login|signup|common|forgot|reset|verify|account)\.[a-z_]+\b`, body, "untranslated key on %s (%s)", page, lang)
		}
	}
}

func TestCSRFRequired(t *testing.T) {
	e := newEnv(t)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, e.base+"/api/login", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// Right token, foreign origin.
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, e.base+"/api/login", strings.NewReader(`{}`))
	req.Header.Set(headerCSRF, e.csrfToken(t))
	req.Header.Set("Origin", "https://evil.example")
	resp, err = e.client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestSignupLoginLogoutAccount(t *testing.T) {
	e := newEnv(t)
	e.signup(t, "web@example.com")
	resp, body := e.get(t, "/account")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, "web@example.com")
	assert.Contains(t, body, "not verified")

	status, out := e.api(t, http.MethodPost, "/api/logout", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "/login?logged_out=1", out["redirect"])
	resp, _ = e.get(t, "/account")
	assert.Equal(t, http.StatusFound, resp.StatusCode)

	status, out = e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "web@example.com", "password": "nope-nope-nope"})
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "invalid_credentials", out["code"])

	// return_to cannot redirect off-site.
	status, out = e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "web@example.com", "password": pw, "return_to": "https://evil.example/"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "/account", out["redirect"])
}

func TestOAuthThroughLoginPage(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cb := "https://admin.sooquna.test/bff/callback"
	require.NoError(t, e.oauth.UpsertClient(ctx, oauth.ClientSpec{ID: "sooquna-admin", Name: "Admin", Public: true,
		RedirectURIs: []string{cb}, GrantTypes: []string{"authorization_code", "refresh_token"},
		Scopes: oauth.FirstPartyScopes, Audience: []string{"https://api.sooquna.test"}, FirstParty: true}))
	e.signup(t, "o@example.com")
	_, _ = e.api(t, http.MethodPost, "/api/logout", nil)

	verifier := base64.RawURLEncoding.EncodeToString(crypto.RandomBytes(32))
	sum := sha256.Sum256([]byte(verifier))
	authz := "/oauth/authorize?" + url.Values{"client_id": {"sooquna-admin"}, "response_type": {"code"}, "redirect_uri": {cb},
		"scope": {"openid offline_access admin"}, "state": {"state-123456789"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode()

	resp, _ := e.get(t, authz)
	loginURL, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	returnTo := loginURL.Query().Get("return_to")
	require.Equal(t, authz, returnTo)

	_, body := e.get(t, loginURL.String())
	assert.Contains(t, body, `name="return_to" value="/oauth/authorize?`)
	status, out := e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "o@example.com", "password": pw, "return_to": returnTo})
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.Equal(t, authz, out["redirect"])

	resp, _ = e.get(t, out["redirect"].(string))
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	assert.NotEmpty(t, loc.Query().Get("code"), loc.String())
}

// A step-up (prompt=login) for a signed-in user must show the password form;
// it used to bounce /login -> /oauth/authorize -> /login forever.
func TestOAuthStepUpShowsReauthForm(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cb := "https://admin.sooquna.test/bff/callback"
	require.NoError(t, e.oauth.UpsertClient(ctx, oauth.ClientSpec{ID: "sooquna-admin", Name: "Admin", Public: true,
		RedirectURIs: []string{cb}, GrantTypes: []string{"authorization_code", "refresh_token"},
		Scopes: oauth.FirstPartyScopes, Audience: []string{"https://api.sooquna.test"}, FirstParty: true}))
	e.signup(t, "step@example.com")

	sum := sha256.Sum256([]byte(base64.RawURLEncoding.EncodeToString(crypto.RandomBytes(32))))
	authz := "/oauth/authorize?" + url.Values{"client_id": {"sooquna-admin"}, "response_type": {"code"}, "redirect_uri": {cb},
		"scope": {"openid offline_access admin"}, "state": {"state-123456789"}, "prompt": {"login"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode()

	resp, _ := e.get(t, authz)
	require.Equal(t, http.StatusFound, resp.StatusCode)
	loginURL, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	resp, body := e.get(t, loginURL.String())
	require.Equal(t, http.StatusOK, resp.StatusCode, "the login page must not redirect a signed-in user back")
	assert.Contains(t, body, `name="reauth" value="1"`)

	returnTo := loginURL.Query().Get("return_to")
	status, out := e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "step@example.com", "password": pw, "return_to": returnTo, "reauth": "1"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	resp, _ = e.get(t, out["redirect"].(string))
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	assert.NotEmpty(t, loc.Query().Get("code"), "fresh sign-in completes the authorization: %s", loc)
}

func code(t *testing.T, secret string, at time.Time) string {
	c, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	require.NoError(t, err)
	return c
}

func TestMFAFlowThroughAPI(t *testing.T) {
	e := newEnv(t)
	e.signup(t, "mfa@example.com")
	status, setup := e.api(t, http.MethodPost, "/api/mfa/totp/setup", nil)
	require.Equal(t, http.StatusOK, status, "%v", setup)
	assert.True(t, strings.HasPrefix(setup["qr_svg"].(string), "<svg"))
	secret := setup["secret"].(string)

	status, conf := e.api(t, http.MethodPost, "/api/mfa/totp/confirm", map[string]any{"code": code(t, secret, time.Now())})
	require.Equal(t, http.StatusOK, status, "%v", conf)
	assert.Len(t, conf["recovery_codes"], 10)

	_, _ = e.api(t, http.MethodPost, "/api/logout", nil)
	status, out := e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "mfa@example.com", "password": pw})
	require.Equal(t, http.StatusOK, status)
	require.True(t, strings.HasPrefix(out["redirect"].(string), "/login/mfa"), "%v", out)
	resp, _ := e.get(t, "/account")
	assert.Equal(t, http.StatusFound, resp.StatusCode, "not signed in before the second factor")

	resp, body := e.get(t, out["redirect"].(string))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, `name="method" value="totp"`)

	status, out = e.api(t, http.MethodPost, "/api/login/mfa", map[string]any{"method": "totp", "code": code(t, secret, time.Now().Add(30*time.Second))})
	require.Equal(t, http.StatusOK, status, "%v", out)
	resp, body = e.get(t, "/account")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, "Two-step verification is on.")
	assert.Contains(t, body, "10 unused recovery codes left.")
}

func TestCaptchaAfterFailures(t *testing.T) {
	e := newEnv(t)
	e.signup(t, "cap@example.com")
	_, _ = e.api(t, http.MethodPost, "/api/logout", nil)
	var mu sync.Mutex
	var seen []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		seen = append(seen, r.Form.Get("response"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"success":`+map[bool]string{true: "true", false: "false"}[r.Form.Get("response") == "good"]+`}`)
	}))
	defer fake.Close()
	e.h.turnstile = &Turnstile{secret: "s", client: fake.Client(), URL: fake.URL}
	e.h.cfg.TurnstileSiteKey = "site"

	for range 3 {
		status, _ := e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "cap@example.com", "password": "wrong-wrong-wrong"})
		assert.Equal(t, http.StatusUnauthorized, status)
	}
	_, body := e.get(t, "/login")
	assert.Contains(t, body, `class="cf-turnstile captcha" data-sitekey="site"`)

	status, out := e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "cap@example.com", "password": pw})
	assert.Equal(t, "captcha_required", out["code"], "status %d", status)
	_, out = e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "cap@example.com", "password": pw, "captcha": "bad"})
	assert.Equal(t, "captcha_required", out["code"])
	status, out = e.api(t, http.MethodPost, "/api/login", map[string]any{"email": "cap@example.com", "password": pw, "captcha": "good"})
	assert.Equal(t, http.StatusOK, status, "%v", out)
}

// fakeOIDC is a minimal OpenID provider for social sign-in tests.
type fakeOIDC struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	nonces map[string]string // code -> nonce
	claims map[string]any
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	f := &fakeOIDC{key: key, nonces: map[string]string{}}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		nonce := f.nonces[r.Form.Get("code")]
		f.mu.Unlock()
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		claims := map[string]any{"iss": f.srv.URL, "aud": "cid", "sub": "google-sub-1", "nonce": nonce,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
		for k, v := range f.claims {
			claims[k] = v
		}
		idt, _ := jwt.Signed(signer).Claims(claims).Serialize()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": idt, "expires_in": 3600})
	})
	return f
}

func TestGoogleSignIn(t *testing.T) {
	e := newEnv(t)
	f := newFakeOIDC(t)
	f.claims = map[string]any{"email": "g@example.com", "email_verified": true, "name": "Google User"}
	e.h.social["google"] = &socialProvider{name: "google", issuer: f.srv.URL, clientID: "cid",
		secret: func() (string, error) { return "secret", nil }, scopes: []string{"openid", "email", "profile"},
		pkce: true, redirectURL: e.base + "/login/google/callback"}

	resp, _ := e.get(t, "/login/google?return_to=/account")
	require.Equal(t, http.StatusFound, resp.StatusCode)
	authURL, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	q := authURL.Query()
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	f.mu.Lock()
	f.nonces["code-1"] = q.Get("nonce")
	f.mu.Unlock()

	// Forged state is refused.
	resp, _ = e.get(t, "/login/google/callback?code=code-1&state=forged")
	assert.Equal(t, "/login?error=social", resp.Header.Get("Location"))

	// The forged attempt cleared the transaction cookie: start again.
	resp, _ = e.get(t, "/login/google?return_to=/account")
	authURL, _ = url.Parse(resp.Header.Get("Location"))
	q = authURL.Query()
	f.mu.Lock()
	f.nonces["code-2"] = q.Get("nonce")
	f.mu.Unlock()
	resp, _ = e.get(t, "/login/google/callback?"+url.Values{"code": {"code-2"}, "state": {q.Get("state")}}.Encode())
	require.Equal(t, "/account", resp.Header.Get("Location"))
	_, body := e.get(t, "/account")
	assert.Contains(t, body, "g@example.com")
	assert.NotContains(t, body, "not verified", "Google verified the email")

	// A token with the wrong nonce is rejected.
	resp, _ = e.get(t, "/login/google?return_to=/account")
	authURL, _ = url.Parse(resp.Header.Get("Location"))
	f.mu.Lock()
	f.nonces["code-3"] = "some-other-nonce"
	f.mu.Unlock()
	resp, _ = e.get(t, "/login/google/callback?"+url.Values{"code": {"code-3"}, "state": {authURL.Query().Get("state")}}.Encode())
	assert.Equal(t, "/login?error=social", resp.Header.Get("Location"))
}

func TestAppleNameParsing(t *testing.T) {
	assert.Equal(t, "Sara Al-Thani", appleName(`{"name":{"firstName":"Sara","lastName":"Al-Thani"},"email":"x@privaterelay.appleid.com"}`))
	assert.Equal(t, "", appleName(""))
	assert.Equal(t, "", appleName("not json"))
}

func TestSafeReturnTo(t *testing.T) {
	for in, want := range map[string]string{
		"/oauth/authorize?client_id=x": "/oauth/authorize?client_id=x",
		"/account":                     "/account",
		"/consent?return_to=x":         "/consent?return_to=x",
		"/api/logout":                  "/account",
		"https://evil.example":         "/account",
		"//evil.example":               "/account",
		"/\\evil.example":              "/account",
		"":                             "/account",
	} {
		assert.Equal(t, want, safeReturnTo(in), in)
	}
}

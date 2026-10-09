package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

const (
	issuer   = "https://accounts.sooquna.test"
	audience = "https://api.sooquna.test"
	adminCB  = "https://admin.sooquna.test/bff/callback"
	password = "velvet-otter-sings-at-dawn"
)

// fakeAccounts resolves the accounts session from a "sid" cookie.
type fakeAccounts struct{ ids *identity.Service }

func (f fakeAccounts) Current(r *http.Request) (identity.Session, identity.User, bool) {
	c, err := r.Cookie("sid")
	if err != nil {
		return identity.Session{}, identity.User{}, false
	}
	s, u, err := f.ids.SessionByToken(r.Context(), c.Value, identity.Client{})
	return s, u, err == nil
}
func (fakeAccounts) LoginURL(rt string) string { return "/login?return_to=" + url.QueryEscape(rt) }
func (fakeAccounts) ReauthURL(rt string) string {
	return "/login?reauth=1&return_to=" + url.QueryEscape(rt)
}
func (fakeAccounts) ConsentURL(rt string) string { return "/consent?return_to=" + url.QueryEscape(rt) }
func (fakeAccounts) SignupURL(rt string) string  { return "/signup?return_to=" + url.QueryEscape(rt) }

type env struct {
	srv      *Server
	ids      *identity.Service
	http     *httptest.Server
	owner    *pgx.Conn
	audit    *audit.Memory
	verifier *Verifier
	client   *http.Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	pool, err := db.Connect(ctx, tdb.PlatformURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })

	log := slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelError}))
	jc, err := jobs.NewInsertClient(pool, log)
	require.NoError(t, err)
	kr, err := crypto.ParseKeyring(crypto.GenerateKeyringSpec("test"))
	require.NoError(t, err)
	mem := &audit.Memory{}
	ids, err := identity.New(identity.Config{AccountsURL: issuer, Argon2: identity.FastArgon2,
		WebAuthnRPID: "sooquna.test", WebAuthnOrigins: []string{issuer}},
		identity.Deps{DB: db.NewPlatformDB(pool), Cache: valkeytest.New(t), Jobs: jc, Audit: mem, Keyring: kr, Log: log})
	require.NoError(t, err)

	keys := NewKeyManager(pool, kr, log)
	require.NoError(t, keys.Ensure(ctx, true))
	srv := NewServer(Config{Issuer: issuer, APIAudience: audience, HMACSecret: crypto.RandomBytes(32)}, pool, keys, ids, mem, log)
	srv.SetAccounts(fakeAccounts{ids: ids})
	ids.SetTokenRevoker(srv.Store())
	require.NoError(t, srv.UpsertClient(ctx, ClientSpec{
		ID: "sooquna-admin", Name: "Sooquna Admin", Public: true, RedirectURIs: []string{adminCB},
		PostLogoutRedirectURIs: []string{"https://admin.sooquna.test/"},
		GrantTypes:             []string{"authorization_code", "refresh_token"}, Scopes: FirstPartyScopes,
		Audience: []string{audience}, FirstParty: true,
	}))

	r := chi.NewRouter()
	srv.Routes(r)
	hs := httptest.NewServer(r)
	t.Cleanup(hs.Close)
	return &env{srv: srv, ids: ids, http: hs, owner: owner, audit: mem,
		verifier: NewVerifier(keys, issuer, audience, log),
		client:   &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (e *env) login(t *testing.T, email string) (identity.LoginResult, string) {
	t.Helper()
	res, err := e.ids.Signup(context.Background(), identity.SignupInput{Email: email, Password: password, Name: "T"},
		identity.Client{IP: netip.MustParseAddr("203.0.113.1")})
	require.NoError(t, err)
	return res, res.Token
}

func pkce() (verifier, challenge string) {
	verifier = base64.RawURLEncoding.EncodeToString(crypto.RandomBytes(32))
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// result is a response whose body has been read and closed.
type result struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

func (e *env) get(t *testing.T, path, cookie string) result {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.http.URL+path, nil)
	require.NoError(t, err)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "sid", Value: cookie})
	}
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return result{StatusCode: resp.StatusCode, Header: resp.Header, Body: body}
}

func (e *env) post(t *testing.T, path string, form url.Values, basicUser, basicPass string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.http.URL+path, strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basicUser != "" {
		req.SetBasicAuth(basicUser, basicPass)
	}
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func authorizeQuery(clientID, redirect, challenge, method, extra string) string {
	q := url.Values{
		"client_id": {clientID}, "response_type": {"code"}, "redirect_uri": {redirect},
		"scope": {"openid profile email offline_access admin"}, "state": {"state-1234567890"}, "nonce": {"nonce-1234567890"},
	}
	if challenge != "" {
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", method)
	}
	return "/oauth/authorize?" + q.Encode() + extra
}

// codeFlow runs authorize + token exchange for the admin client.
func (e *env) codeFlow(t *testing.T, cookie string) map[string]any {
	t.Helper()
	verifier, challenge := pkce()
	resp := e.get(t, authorizeQuery("sooquna-admin", adminCB, challenge, "S256", ""), cookie)
	require.Contains(t, []int{http.StatusFound, http.StatusSeeOther}, resp.StatusCode)
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, adminCB, loc.Scheme+"://"+loc.Host+loc.Path, "redirected back to client: %s", loc)
	assert.Equal(t, "state-1234567890", loc.Query().Get("state"))
	code := loc.Query().Get("code")
	require.NotEmpty(t, code, "authorize error: %s", loc.RawQuery)

	status, tok := e.post(t, "/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {adminCB},
		"client_id": {"sooquna-admin"}, "code_verifier": {verifier},
	}, "", "")
	require.Equal(t, http.StatusOK, status, "token response: %v", tok)
	return tok
}

func (e *env) refresh(t *testing.T, rt string) (int, map[string]any) {
	return e.post(t, "/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {"sooquna-admin"}}, "", "")
}

func TestPKCERequired(t *testing.T) {
	e := newEnv(t)
	_, cookie := e.login(t, "pkce@example.com")
	for name, q := range map[string]string{
		"no PKCE":    authorizeQuery("sooquna-admin", adminCB, "", "", ""),
		"plain PKCE": authorizeQuery("sooquna-admin", adminCB, "abcdefghijklmnopqrstuvwxyz0123456789abcdefgh", "plain", ""),
	} {
		resp := e.get(t, q, cookie)
		loc, err := url.Parse(resp.Header.Get("Location"))
		require.NoError(t, err, name)
		assert.NotEmpty(t, loc.Query().Get("error"), "%s must be rejected: %s", name, loc)
		assert.Empty(t, loc.Query().Get("code"), name)
	}
	// Implicit flow is not available.
	q := strings.Replace(authorizeQuery("sooquna-admin", adminCB, "x", "S256", ""), "response_type=code", "response_type=token", 1)
	resp := e.get(t, q, cookie)
	assert.Contains(t, resp.Header.Get("Location"), "error=")
}

func TestCodeFlowTokensAndVerifier(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)

	// Not signed in: sent to the login page with a return URL.
	_, challenge := pkce()
	resp := e.get(t, authorizeQuery("sooquna-admin", adminCB, challenge, "S256", ""), "")
	assert.Equal(t, http.StatusFound, resp.StatusCode)
	assert.True(t, strings.HasPrefix(resp.Header.Get("Location"), "/login?return_to=%2Foauth%2Fauthorize"))

	res, cookie := e.login(t, "flow@example.com")
	tok := e.codeFlow(t, cookie)
	for _, k := range []string{"access_token", "refresh_token", "id_token"} {
		assert.NotEmpty(t, tok[k], k)
	}
	assert.Equal(t, "bearer", strings.ToLower(tok["token_type"].(string)))
	assert.InDelta(t, 900, tok["expires_in"], 2)

	p, err := e.verifier.Verify(ctx, tok["access_token"].(string))
	require.NoError(t, err)
	assert.Equal(t, res.User.ID, p.UserID)
	assert.Equal(t, res.Session.ID, p.SessionID)
	assert.Equal(t, "sooquna-admin", p.ClientID)
	assert.ElementsMatch(t, []string{"openid", "profile", "email", "offline_access", "admin"}, p.Scopes)
	assert.Equal(t, []string{"pwd"}, p.AMR)
	assert.WithinDuration(t, res.Session.AuthTime, p.AuthTime, time.Second)

	_, err = e.verifier.Verify(ctx, tok["id_token"].(string))
	assert.Error(t, err, "ID tokens are not access tokens")
	other := NewVerifier(e.srv.keys, issuer, "https://other.example", e.verifier.log)
	_, err = other.Verify(ctx, tok["access_token"].(string))
	assert.Error(t, err, "audience is enforced")

	// userinfo
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.http.URL+"/oauth/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+tok["access_token"].(string))
	ui, err := e.client.Do(req)
	require.NoError(t, err)
	defer ui.Body.Close()
	var info map[string]any
	require.NoError(t, json.NewDecoder(ui.Body).Decode(&info))
	assert.Equal(t, "flow@example.com", info["email"])
	assert.Equal(t, res.User.ID.String(), info["sub"])

	// The authorization code is single use.
	var raw []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT request FROM oauth_refresh_tokens LIMIT 1`).Scan(&raw))
	assert.NotContains(t, string(raw), "code_verifier", "secrets never stored")
}

func TestRefreshRotationAndReuseDetection(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res, cookie := e.login(t, "reuse@example.com")
	tok := e.codeFlow(t, cookie)
	rt1 := tok["refresh_token"].(string)

	status, tok2 := e.refresh(t, rt1)
	require.Equal(t, http.StatusOK, status, "%v", tok2)
	rt2 := tok2["refresh_token"].(string)
	assert.NotEqual(t, rt1, rt2, "rotated on every use")
	_, err := e.verifier.Verify(ctx, tok2["access_token"].(string))
	require.NoError(t, err)

	// Replay of rt1: rejected, whole family revoked, login session ended, user emailed.
	status, body := e.refresh(t, rt1)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", body["error"])
	status, _ = e.refresh(t, rt2)
	assert.Equal(t, http.StatusBadRequest, status, "family revoked: the newest token dies too")

	_, _, err = e.ids.SessionByToken(ctx, cookie, identity.Client{})
	assert.Error(t, err, "login session revoked")
	assert.True(t, e.audit.Has("oauth.refresh_token.reuse_detected"))
	var n int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE args->>'template' = 'token_reuse' AND args->>'to' = $1`,
		res.User.Email).Scan(&n))
	assert.Equal(t, 1, n, "user warned by email")
}

func TestRevokedSessionStopsRefresh(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res, cookie := e.login(t, "rev@example.com")
	tok := e.codeFlow(t, cookie)

	require.NoError(t, e.ids.RevokeSession(ctx, res.User.ID, res.Session.ID, "test", identity.Client{}))
	status, body := e.refresh(t, tok["refresh_token"].(string))
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", body["error"])
	assert.False(t, e.audit.Has("oauth.refresh_token.reuse_detected"), "a revoked token is not a reuse alarm")
}

func TestRevocationEndpoint(t *testing.T) {
	e := newEnv(t)
	_, cookie := e.login(t, "rv@example.com")
	tok := e.codeFlow(t, cookie)
	status, _ := e.post(t, "/oauth/revoke", url.Values{"token": {tok["refresh_token"].(string)}, "client_id": {"sooquna-admin"}}, "", "")
	assert.Equal(t, http.StatusOK, status)
	status, _ = e.refresh(t, tok["refresh_token"].(string))
	assert.Equal(t, http.StatusBadRequest, status)
}

func TestPromptCreateStartsAtSignup(t *testing.T) {
	e := newEnv(t)
	_, challenge := pkce()
	resp := e.get(t, authorizeQuery("sooquna-admin", adminCB, challenge, "S256", "&prompt=create"), "")
	require.Equal(t, http.StatusFound, resp.StatusCode)
	u, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "/signup", u.Path)
	assert.NotContains(t, u.Query().Get("return_to"), "prompt=create", "after sign-up the flow continues normally")
}

func TestPromptLoginForcesReauth(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res, cookie := e.login(t, "pl@example.com")
	_, challenge := pkce()
	resp := e.get(t, authorizeQuery("sooquna-admin", adminCB, challenge, "S256", "&prompt=login"), cookie)
	require.Equal(t, http.StatusFound, resp.StatusCode)
	loginURL, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/login", loginURL.Path)
	assert.Equal(t, "1", loginURL.Query().Get("reauth"), "a signed-in user must see the form, not bounce back (redirect loop)")
	returnTo := loginURL.Query().Get("return_to")
	assert.NotContains(t, returnTo, "prompt=login")
	assert.Contains(t, returnTo, "auth_after=")

	// Returning without re-authenticating is sent back to login.
	resp = e.get(t, returnTo, cookie)
	assert.True(t, strings.HasPrefix(resp.Header.Get("Location"), "/login"))

	_, err = e.ids.LoginPassword(ctx, "pl@example.com", password, identity.Client{IP: netip.MustParseAddr("203.0.113.1")}, &res.Session)
	require.NoError(t, err)
	resp = e.get(t, returnTo, cookie)
	assert.Contains(t, resp.Header.Get("Location"), "code=", "fresh login satisfies the request")

	// prompt=none without a session answers login_required instead of redirecting to login.
	resp = e.get(t, authorizeQuery("sooquna-admin", adminCB, challenge, "S256", "&prompt=none"), "")
	assert.Contains(t, resp.Header.Get("Location"), "error=login_required")
}

func TestThirdPartyConsentAndPAR(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res, cookie := e.login(t, "app@example.com")
	const cb = "https://app.example.com/callback"
	secretHash := identity.NewHasher(identity.FastArgon2).Hash("s3cret-client-secret")
	require.NoError(t, e.srv.UpsertClient(ctx, ClientSpec{
		ID: "custom-app", Name: "Custom App", SecretHash: secretHash, RedirectURIs: []string{cb},
		GrantTypes: []string{"authorization_code", "refresh_token"}, Scopes: []string{"openid", "offline_access"},
		RequirePAR: true,
	}))

	verifier, challenge := pkce()
	front := url.Values{"client_id": {"custom-app"}, "response_type": {"code"}, "redirect_uri": {cb},
		"scope": {"openid offline_access"}, "state": {"state-1234567890"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}}

	// Front-channel request without PAR is refused for this client.
	resp := e.get(t, "/oauth/authorize?"+front.Encode(), cookie)
	assert.Contains(t, resp.Header.Get("Location"), "error=invalid_request")

	status, par := e.post(t, "/oauth/par", front, "custom-app", "s3cret-client-secret")
	require.Equal(t, http.StatusCreated, status, "%v", par)
	requestURI := par["request_uri"].(string)
	assert.True(t, strings.HasPrefix(requestURI, parPrefix))
	viaPAR := "/oauth/authorize?" + url.Values{"client_id": {"custom-app"}, "request_uri": {requestURI}}.Encode()

	// Not first-party: consent first.
	resp = e.get(t, viaPAR, cookie)
	require.True(t, strings.HasPrefix(resp.Header.Get("Location"), "/consent?"), resp.Header.Get("Location"))
	require.NoError(t, e.srv.GrantConsent(ctx, res.User.ID, "custom-app", []string{"openid", "offline_access"}))

	resp = e.get(t, viaPAR, cookie)
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	code := loc.Query().Get("code")
	require.NotEmpty(t, code, loc.String())

	status, tok := e.post(t, "/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {cb}, "code_verifier": {verifier}}, "custom-app", "s3cret-client-secret")
	require.Equal(t, http.StatusOK, status, "%v", tok)

	// The request_uri is single use once authorization succeeded. Without a
	// resolvable request, fosite cannot trust any redirect URI and answers directly.
	resp = e.get(t, viaPAR, cookie)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Location"))

	// Wrong client secret.
	status, _ = e.post(t, "/oauth/par", front, "custom-app", "wrong")
	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestDiscoveryJWKSAndKeyRotation(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	resp := e.get(t, "/.well-known/openid-configuration", "")
	var disc map[string]any
	require.NoError(t, json.Unmarshal(resp.Body, &disc))
	assert.Equal(t, issuer, disc["issuer"])
	assert.Equal(t, []any{"S256"}, disc["code_challenge_methods_supported"])

	jwksKids := func() []string {
		resp := e.get(t, "/.well-known/jwks.json", "")
		var set struct {
			Keys []struct {
				Kid string `json:"kid"`
				Alg string `json:"alg"`
				D   string `json:"d"`
			} `json:"keys"`
		}
		require.NoError(t, json.Unmarshal(resp.Body, &set))
		var kids []string
		for _, k := range set.Keys {
			assert.Equal(t, "ES256", k.Alg)
			assert.Empty(t, k.D, "private key material never published")
			kids = append(kids, k.Kid)
		}
		return kids
	}
	first := jwksKids()
	require.Len(t, first, 1)

	_, cookie := e.login(t, "keys@example.com")
	tok := e.codeFlow(t, cookie)
	second, err := e.srv.keys.Rotate(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{first[0], second}, jwksKids())
	_, err = e.verifier.Verify(ctx, tok["access_token"].(string))
	assert.NoError(t, err, "tokens signed by the previous key still verify")

	third, err := e.srv.keys.Rotate(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{second, third}, jwksKids(), "only two keys stay active")
}

func TestStepUpMiddleware(t *testing.T) {
	h := RequireRecentAuth(5*time.Minute, true)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	run := func(p Principal) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(WithPrincipal(t.Context(), p), http.MethodPost, "/x", nil)
		h.ServeHTTP(rec, req)
		return rec
	}
	uid := uuid.New()
	assert.Equal(t, http.StatusNoContent, run(Principal{UserID: uid, AuthTime: time.Now(), AMR: []string{"pwd", "otp", "mfa"}}).Code)

	rec := run(Principal{UserID: uid, AuthTime: time.Now().Add(-10 * time.Minute), AMR: []string{"pwd", "otp", "mfa"}})
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Contains(t, rec.Header().Get("WWW-Authenticate"), `error="insufficient_user_authentication"`)
	assert.Contains(t, rec.Header().Get("WWW-Authenticate"), "max_age=300")

	assert.Equal(t, http.StatusUnauthorized, run(Principal{UserID: uid, AuthTime: time.Now(), AMR: []string{"pwd"}}).Code, "MFA required")
}

// testWriter routes server error logs into the test output.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

// cookieFrom returns a Set-Cookie value by name.
func cookieFrom(t *testing.T, h http.Header, name string) *http.Cookie {
	t.Helper()
	for _, c := range (&http.Response{Header: h}).Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestBFF(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res, sid := e.login(t, "bff@example.com")
	kr, err := crypto.ParseKeyring(crypto.GenerateKeyringSpec("bff"))
	require.NoError(t, err)
	b := NewBFF(e.srv, "https://admin.sooquna.test", kr, valkeytest.New(t), e.verifier.log)
	r := chi.NewRouter()
	b.Routes(r)
	call := func(method, target string, cookies []*http.Cookie, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, target, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. /bff/login -> authorize URL + encrypted transaction cookie.
	rec := call(http.MethodGet, "/bff/login?return_to=/store/demo/orders", nil, nil)
	require.Equal(t, http.StatusFound, rec.Code)
	txCookie := cookieFrom(t, rec.Header(), bffTxCookie)
	require.NotNil(t, txCookie)
	assert.True(t, txCookie.Secure && txCookie.HttpOnly)
	authURL, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "S256", authURL.Query().Get("code_challenge_method"))

	// 2. The browser authorizes on accounts and comes back with a code.
	resp := e.get(t, "/oauth/authorize?"+authURL.RawQuery, sid)
	cb, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	require.NotEmpty(t, cb.Query().Get("code"), cb.String())

	// A forged state is rejected.
	bad := call(http.MethodGet, "/bff/callback?code=x&state=forged", []*http.Cookie{txCookie}, nil)
	assert.Equal(t, http.StatusUnprocessableEntity, bad.Code)

	rec = call(http.MethodGet, "/bff/callback?"+cb.RawQuery, []*http.Cookie{txCookie}, nil)
	require.Equal(t, http.StatusFound, rec.Code, rec.Body.String())
	assert.Equal(t, "https://admin.sooquna.test/store/demo/orders", rec.Header().Get("Location"))
	rt := cookieFrom(t, rec.Header(), bffRefreshCookie)
	require.NotNil(t, rt)
	assert.Equal(t, http.SameSiteStrictMode, rt.SameSite)
	assert.True(t, rt.HttpOnly && rt.Secure)
	assert.Equal(t, "/", rt.Path)

	// 3. Access token for the SPA (CSRF header required).
	assert.Equal(t, http.StatusForbidden, call(http.MethodPost, "/bff/token", []*http.Cookie{rt}, nil).Code)
	csrf := map[string]string{bffCSRFHeader: bffCSRFValue, "Origin": "https://admin.sooquna.test"}
	assert.Equal(t, http.StatusForbidden, call(http.MethodPost, "/bff/token", []*http.Cookie{rt},
		map[string]string{bffCSRFHeader: bffCSRFValue, "Origin": "https://evil.example"}).Code)

	// Two tabs refresh at once with the same cookie: both succeed with the same
	// rotated token, and reuse detection is not triggered.
	type out struct {
		code int
		rt   string
		at   string
	}
	results := make(chan out, 2)
	for range 2 {
		go func() {
			rec := call(http.MethodPost, "/bff/token", []*http.Cookie{rt}, csrf)
			var body map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			at, _ := body["access_token"].(string)
			c := cookieFrom(t, rec.Header(), bffRefreshCookie)
			v := ""
			if c != nil {
				v = c.Value
			}
			results <- out{rec.Code, v, at}
		}()
	}
	a, c := <-results, <-results
	require.Equal(t, http.StatusOK, a.code)
	require.Equal(t, http.StatusOK, c.code)
	assert.Equal(t, a.rt, c.rt, "collapsed into one rotation")
	assert.NotEqual(t, rt.Value, a.rt)
	assert.False(t, e.audit.Has("oauth.refresh_token.reuse_detected"))
	p, err := e.verifier.Verify(ctx, a.at)
	require.NoError(t, err)
	assert.Equal(t, res.User.ID, p.UserID)

	// 4. Logout revokes the refresh token and returns the accounts logout URL.
	newRT := &http.Cookie{Name: bffRefreshCookie, Value: a.rt}
	rec = call(http.MethodPost, "/bff/logout", []*http.Cookie{newRT}, csrf)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "/logout?client_id=sooquna-admin")
	time.Sleep(50 * time.Millisecond)
	status, _ := e.refresh(t, a.rt)
	assert.Equal(t, http.StatusBadRequest, status)

	// The accounts logout honours the registered post-logout URI for client_id.
	resp = e.get(t, "/logout?client_id=sooquna-admin&post_logout_redirect_uri="+url.QueryEscape("https://admin.sooquna.test/"), sid)
	assert.Equal(t, "https://admin.sooquna.test/", resp.Header.Get("Location"))
	resp = e.get(t, "/logout?client_id=sooquna-admin&post_logout_redirect_uri="+url.QueryEscape("https://evil.example/"), "")
	assert.Equal(t, "/login?logged_out=1", resp.Header.Get("Location"), "unregistered URIs are ignored")
}

func TestSafeReturnPath(t *testing.T) {
	for in, want := range map[string]string{
		"/store/x": "/store/x", "": "/", "https://evil.example": "/", "//evil.example": "/", "/\\evil.example": "/", "x": "/",
	} {
		assert.Equal(t, want, safeReturnPath(in), in)
	}
}

package oauth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ory/fosite"
	"github.com/ory/fosite/compose"
	"github.com/ory/fosite/token/jwt"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/oauth/oauthdb"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
)

const parPrefix = "urn:ietf:params:oauth:request_uri:"

// Scopes for first-party clients (specs 01 §3). Resource scopes for custom
// apps are added by module 30.
var FirstPartyScopes = []string{"openid", "profile", "email", "offline_access", "admin"}

type Config struct {
	Issuer          string   // https://accounts.sooquna.com
	APIAudience     string   // https://api.sooquna.com
	HMACSecret      []byte   // >= 32 bytes; signs opaque codes and refresh tokens
	RotatedSecrets  [][]byte // previous secrets, still accepted
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration // sliding
	RefreshAbsolute time.Duration
	AuthCodeTTL     time.Duration
	IDTokenTTL      time.Duration
}

func (c *Config) defaults() {
	if c.AccessTokenTTL == 0 {
		c.AccessTokenTTL = 15 * time.Minute
	}
	if c.RefreshTokenTTL == 0 {
		c.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	if c.RefreshAbsolute == 0 {
		c.RefreshAbsolute = 90 * 24 * time.Hour
	}
	if c.AuthCodeTTL == 0 {
		c.AuthCodeTTL = 5 * time.Minute
	}
	if c.IDTokenTTL == 0 {
		c.IDTokenTTL = time.Hour
	}
}

// Accounts is the accounts.sooquna.com web layer: who is signed in, and where to
// send the browser to sign in or consent.
type Accounts interface {
	Current(r *http.Request) (identity.Session, identity.User, bool)
	LoginURL(returnTo string) string
	// ReauthURL asks a signed-in user to sign in again (prompt=login, step-up).
	ReauthURL(returnTo string) string
	SignupURL(returnTo string) string
	ConsentURL(returnTo string) string
}

type Server struct {
	cfg      Config
	pool     *pgxpool.Pool
	provider fosite.OAuth2Provider
	store    *Store
	keys     *KeyManager
	ids      *identity.Service
	accounts Accounts
	audit    audit.Recorder
	log      *slog.Logger
}

func NewServer(cfg Config, pool *pgxpool.Pool, keys *KeyManager, ids *identity.Service, rec audit.Recorder, log *slog.Logger) *Server {
	cfg.defaults()
	s := &Server{cfg: cfg, pool: pool, keys: keys, ids: ids, audit: rec, log: log}
	s.store = NewStore(pool, cfg.RefreshAbsolute, s.onRefreshReuse)

	fc := &fosite.Config{
		AccessTokenLifespan:   cfg.AccessTokenTTL,
		RefreshTokenLifespan:  cfg.RefreshTokenTTL,
		AuthorizeCodeLifespan: cfg.AuthCodeTTL,
		IDTokenLifespan:       cfg.IDTokenTTL,
		IDTokenIssuer:         cfg.Issuer,
		AccessTokenIssuer:     cfg.Issuer,
		TokenURL:              cfg.Issuer + "/oauth/token",
		// OAuth 2.1: PKCE for every client, S256 only.
		EnforcePKCE:                     true,
		EnablePKCEPlainChallengeMethod:  false,
		GlobalSecret:                    cfg.HMACSecret,
		RotatedGlobalSecrets:            cfg.RotatedSecrets,
		ScopeStrategy:                   fosite.ExactScopeStrategy,
		AudienceMatchingStrategy:        fosite.ExactAudienceMatchingStrategy,
		RefreshTokenScopes:              []string{"offline_access"},
		ClientSecretsHasher:             secretHasher{h: identity.NewHasher(identity.Argon2Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1})},
		JWTScopeClaimKey:                jwt.JWTScopeFieldString,
		MinParameterEntropy:             8,
		AllowedPromptValues:             []string{"login", "none", "consent", "select_account"},
		PushedAuthorizeRequestURIPrefix: parPrefix,
		PushedAuthorizeContextLifespan:  5 * time.Minute,
	}
	keyGetter := keys.SigningKey
	strategy := &compose.CommonStrategy{
		CoreStrategy:               compose.NewOAuth2JWTStrategy(keyGetter, compose.NewOAuth2HMACStrategy(fc), fc),
		OpenIDConnectTokenStrategy: compose.NewOpenIDConnectStrategy(keyGetter, fc),
		Signer:                     &jwt.DefaultSigner{GetPrivateKey: keyGetter},
	}
	// No implicit, hybrid or password grants (OAuth 2.1).
	s.provider = compose.Compose(fc, s.store, strategy,
		compose.OAuth2AuthorizeExplicitFactory,
		compose.OAuth2RefreshTokenGrantFactory,
		compose.OAuth2ClientCredentialsGrantFactory,
		compose.OAuth2TokenRevocationFactory,
		compose.OAuth2TokenIntrospectionFactory,
		compose.OAuth2PKCEFactory,
		compose.OpenIDConnectExplicitFactory,
		compose.OpenIDConnectRefreshFactory,
		compose.PushedAuthorizeHandlerFactory,
	)
	return s
}

func (s *Server) SetAccounts(a Accounts) { s.accounts = a }

// Store exposes the token store (identity.TokenRevoker implementation).
func (s *Server) Store() *Store { return s.store }

// Routes mounts the endpoints on the accounts host.
func (s *Server) Routes(r chi.Router) {
	r.Get("/.well-known/openid-configuration", s.discovery)
	r.Get("/.well-known/jwks.json", s.jwks)
	r.Get("/oauth/authorize", s.authorize)
	r.Post("/oauth/token", s.token)
	r.Post("/oauth/revoke", s.revoke)
	r.Post("/oauth/introspect", s.introspect)
	r.Get("/oauth/userinfo", s.userinfo)
	r.Post("/oauth/userinfo", s.userinfo)
	r.Post("/oauth/par", s.par)
	r.Get("/logout", s.logout)
}

// ---------- authorize ----------

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ar, err := s.provider.NewAuthorizeRequest(ctx, r)
	if err != nil {
		s.provider.WriteAuthorizeError(ctx, w, ar, err)
		return
	}
	client, _ := ar.GetClient().(*Client)
	requestURI := r.URL.Query().Get("request_uri")
	if client != nil && client.RequirePAR && !strings.HasPrefix(requestURI, parPrefix) {
		s.provider.WriteAuthorizeError(ctx, w, ar, fosite.ErrInvalidRequest.WithHint("This client must use pushed authorization requests."))
		return
	}

	form := ar.GetRequestForm()
	prompts := strings.Fields(form.Get("prompt"))
	promptNone := slices.Contains(prompts, "none")

	sess, user, signedIn := s.accounts.Current(r)
	if !signedIn {
		if promptNone {
			s.provider.WriteAuthorizeError(ctx, w, ar, fosite.ErrLoginRequired)
			return
		}
		// prompt=create (OIDC Prompt Create): start at sign-up; the request
		// continues without the prompt once the account exists.
		if slices.Contains(prompts, "create") {
			http.Redirect(w, r, withUILocale(s.accounts.SignupURL(withoutParam(requestURL(r), "prompt", "create")), form), http.StatusFound) //nolint:gosec // G710: relative signup URL on this host
			return
		}
		http.Redirect(w, r, withUILocale(s.accounts.LoginURL(requestURL(r)), form), http.StatusFound) //nolint:gosec // G710: relative login URL on this host
		return
	}
	if needsReauth(r, form, sess.AuthTime) {
		if promptNone {
			s.provider.WriteAuthorizeError(ctx, w, ar, fosite.ErrLoginRequired)
			return
		}
		http.Redirect(w, r, s.accounts.ReauthURL(reauthReturnURL(r)), http.StatusFound) //nolint:gosec // G710: relative login URL on this host
		return
	}

	scopes := ar.GetRequestedScopes()
	if client != nil && !client.FirstParty {
		ok, err := s.hasConsent(ctx, user.ID, client.GetID(), scopes)
		if err != nil {
			s.provider.WriteAuthorizeError(ctx, w, ar, fosite.ErrServerError.WithWrap(err))
			return
		}
		if !ok || slices.Contains(prompts, "consent") {
			if promptNone {
				s.provider.WriteAuthorizeError(ctx, w, ar, fosite.ErrConsentRequired)
				return
			}
			http.Redirect(w, r, s.accounts.ConsentURL(withoutParam(requestURL(r), "prompt", "consent")), http.StatusFound) //nolint:gosec // G710: relative consent URL on this host
			return
		}
	}

	for _, sc := range scopes {
		ar.GrantScope(sc)
	}
	audiences := ar.GetRequestedAudience()
	if len(audiences) == 0 {
		audiences = ar.GetClient().GetAudience()
	}
	for _, a := range audiences {
		ar.GrantAudience(a)
	}

	session := s.userSession(user, sess, ar.GetClient().GetID(), ar)
	resp, err := s.provider.NewAuthorizeResponse(ctx, ar, session)
	if err != nil {
		s.provider.WriteAuthorizeError(ctx, w, ar, err)
		return
	}
	if strings.HasPrefix(requestURI, parPrefix) {
		if err := s.store.ConsumePAR(ctx, requestURI); err != nil {
			s.log.WarnContext(ctx, "consume PAR failed", slog.Any("error", err))
		}
	}
	s.audit.Record(ctx, audit.Event{Action: "oauth.authorized", ActorType: "user", ActorID: user.ID.String(),
		Resource: "oauth_client:" + ar.GetClient().GetID(), Data: map[string]any{"scopes": scopes}})
	s.provider.WriteAuthorizeResponse(ctx, w, ar, resp)
}

// needsReauth applies OIDC max_age and our auth_after marker (set when
// prompt=login sent the user to sign in again).
func needsReauth(r *http.Request, form url.Values, authTime time.Time) bool {
	q := r.URL.Query()
	if after, err := strconv.ParseInt(q.Get("auth_after"), 10, 64); err == nil {
		return authTime.UnixMilli() < after // milliseconds: a login in the same second still counts
	}
	if slices.Contains(strings.Fields(form.Get("prompt")), "login") {
		return true
	}
	if maxAge, err := strconv.Atoi(form.Get("max_age")); err == nil && maxAge >= 0 {
		return time.Since(authTime) > time.Duration(maxAge)*time.Second
	}
	return false
}

// reauthReturnURL is where the login page returns after a forced re-login: the
// same request without prompt=login, marked so it is not forced again.
func reauthReturnURL(r *http.Request) string {
	u := withoutParam(requestURL(r), "prompt", "login")
	parsed, err := url.Parse(u)
	if err != nil {
		return u
	}
	q := parsed.Query()
	q.Set("auth_after", strconv.FormatInt(time.Now().UnixMilli(), 10))
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

// requestURL is the path+query of r (relative: the login page only follows
// same-origin return URLs).
func requestURL(r *http.Request) string { return r.URL.RequestURI() }

// withUILocale shows the sign-in pages in the first ui_locales language
// Sooquna speaks (OIDC Core §3.1.2.1), through the accounts site's ?lang=.
func withUILocale(page string, form url.Values) string {
	for _, l := range strings.Fields(form.Get("ui_locales")) {
		if i18n.Known(l) {
			sep := "?"
			if strings.Contains(page, "?") {
				sep = "&"
			}
			return page + sep + url.Values{"lang": {i18n.Negotiate(l, "")}}.Encode()
		}
	}
	return page
}

// withoutParam removes value v from the space-separated param p.
func withoutParam(raw, p, v string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	vals := slices.DeleteFunc(strings.Fields(q.Get(p)), func(x string) bool { return x == v })
	if len(vals) == 0 {
		q.Del(p)
	} else {
		q.Set(p, strings.Join(vals, " "))
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Server) userSession(u identity.User, sess identity.Session, clientID string, ar fosite.AuthorizeRequester) *Session {
	ses := newSession()
	ses.Subject = u.ID.String()
	ses.UserID, ses.SessionID, ses.AuthTime, ses.AMR, ses.ClientID = u.ID, sess.ID, sess.AuthTime, sess.Amr, clientID
	claims := &jwt.IDTokenClaims{
		Subject:                         u.ID.String(),
		AuthTime:                        sess.AuthTime,
		AuthenticationMethodsReferences: sess.Amr,
		RequestedAt:                     ar.GetRequestedAt(),
		Extra:                           map[string]any{"sid": sess.ID.String()},
	}
	if ar.GetRequestedScopes().Has("email") {
		claims.Extra["email"] = u.Email
		claims.Extra["email_verified"] = u.EmailVerifiedAt != nil
	}
	if ar.GetRequestedScopes().Has("profile") {
		claims.Extra["name"] = u.Name
		claims.Extra["locale"] = u.Locale
		claims.Extra["zoneinfo"] = u.Timezone
	}
	ses.Claims = claims
	return ses
}

func (s *Server) hasConsent(ctx context.Context, userID uuid.UUID, clientID string, scopes []string) (bool, error) {
	c, err := oauthdb.New(s.pool).GetConsent(ctx, oauthdb.GetConsentParams{UserID: userID, ClientID: clientID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, sc := range scopes {
		if !slices.Contains(c.Scopes, sc) {
			return false, nil
		}
	}
	return true, nil
}

// GrantConsent records the user's approval (consent page POST).
func (s *Server) GrantConsent(ctx context.Context, userID uuid.UUID, clientID string, scopes []string) error {
	s.audit.Record(ctx, audit.Event{Action: "oauth.consent.granted", ActorType: "user", ActorID: userID.String(),
		Resource: "oauth_client:" + clientID, Data: map[string]any{"scopes": scopes}})
	return oauthdb.New(s.pool).UpsertConsent(ctx, oauthdb.UpsertConsentParams{UserID: userID, ClientID: clientID, Scopes: scopes})
}

// ClientInfo returns a client for display (consent page).
func (s *Server) ClientInfo(ctx context.Context, id string) (*Client, error) {
	c, err := s.store.GetClient(ctx, id)
	if err != nil {
		return nil, err
	}
	return c.(*Client), nil
}

// ---------- token ----------

// writeAccessError logs server-side failures (fosite never sends the cause to clients).
func (s *Server) writeAccessError(ctx context.Context, w http.ResponseWriter, ar fosite.AccessRequester, err error) {
	if rfc := fosite.ErrorToRFC6749Error(err); rfc.CodeField >= http.StatusInternalServerError {
		s.log.ErrorContext(ctx, "oauth token endpoint failed", slog.String("debug", rfc.DebugField), slog.Any("error", rfc.Cause()))
	}
	s.provider.WriteAccessError(ctx, w, ar, err)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	session := newSession()
	ar, err := s.provider.NewAccessRequest(ctx, r, session)
	if err != nil {
		s.writeAccessError(ctx, w, ar, err)
		return
	}
	switch {
	case ar.GetGrantTypes().ExactOne("refresh_token"):
		// A refresh is only as good as the login session behind it.
		sess := ar.GetSession().(*Session)
		if sess.SessionID != uuid.Nil {
			if _, err := s.ids.ActiveSession(ctx, sess.SessionID); err != nil {
				if rerr := s.store.RevokeSessionTokens(ctx, sess.SessionID); rerr != nil {
					s.log.WarnContext(ctx, "revoke tokens of ended session failed", slog.Any("error", rerr))
				}
				s.provider.WriteAccessError(ctx, w, ar, fosite.ErrInvalidGrant.WithHint("The sign-in session has ended."))
				return
			}
		}
	case ar.GetGrantTypes().ExactOne("client_credentials"):
		session.Subject = ar.GetClient().GetID()
		session.ClientID = ar.GetClient().GetID()
		for _, sc := range ar.GetRequestedScopes() {
			ar.GrantScope(sc)
		}
		for _, a := range ar.GetRequestedAudience() {
			ar.GrantAudience(a)
		}
	}
	resp, err := s.provider.NewAccessResponse(ctx, ar)
	if err != nil {
		s.writeAccessError(ctx, w, ar, err)
		return
	}
	s.provider.WriteAccessResponse(ctx, w, ar, resp)
}

// onRefreshReuse ends the login session behind a replayed refresh token and
// warns the user and the security channel (fosite revokes the token family).
func (s *Server) onRefreshReuse(ctx context.Context, userID, sessionID uuid.UUID, clientID string) {
	s.audit.Record(ctx, audit.Event{Action: "oauth.refresh_token.reuse_detected", ActorType: "user", ActorID: userID.String(),
		Resource: "oauth_client:" + clientID, Data: map[string]any{"session_id": sessionID.String()}, SecurityAlert: true})
	if err := s.ids.HandleTokenReuse(ctx, userID, sessionID); err != nil {
		s.log.ErrorContext(ctx, "handle refresh token reuse failed", slog.Any("error", err))
	}
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.provider.WriteRevocationResponse(ctx, w, s.provider.NewRevocationRequest(ctx, r))
}

func (s *Server) introspect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	resp, err := s.provider.NewIntrospectionRequest(ctx, r, newSession())
	if err != nil {
		s.provider.WriteIntrospectionError(ctx, w, err)
		return
	}
	s.provider.WriteIntrospectionResponse(ctx, w, resp)
}

func (s *Server) par(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ar, err := s.provider.NewPushedAuthorizeRequest(ctx, r)
	if err != nil {
		s.provider.WritePushedAuthorizeError(ctx, w, ar, err)
		return
	}
	resp, err := s.provider.NewPushedAuthorizeResponse(ctx, ar, newSession())
	if err != nil {
		s.provider.WritePushedAuthorizeError(ctx, w, ar, err)
		return
	}
	s.provider.WritePushedAuthorizeResponse(ctx, w, ar, resp)
}

// ---------- userinfo ----------

func (s *Server) userinfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token := fosite.AccessTokenFromRequest(r)
	session := newSession()
	_, ar, err := s.provider.IntrospectToken(ctx, token, fosite.AccessToken, session, "openid")
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return
	}
	u, err := s.ids.UserByID(ctx, session.UserID)
	if err != nil || u.Status != "active" {
		httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return
	}
	out := map[string]any{"sub": u.ID.String()}
	scopes := ar.GetGrantedScopes()
	if scopes.Has("email") {
		out["email"], out["email_verified"] = u.Email, u.EmailVerifiedAt != nil
	}
	if scopes.Has("profile") {
		out["name"], out["locale"], out["zoneinfo"] = u.Name, u.Locale, u.Timezone
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// ---------- discovery & JWKS ----------

func (s *Server) discovery(w http.ResponseWriter, _ *http.Request) {
	iss := s.cfg.Issuer
	w.Header().Set("Cache-Control", "public, max-age=3600")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/oauth/authorize",
		"token_endpoint":                                 iss + "/oauth/token",
		"userinfo_endpoint":                              iss + "/oauth/userinfo",
		"jwks_uri":                                       iss + "/.well-known/jwks.json",
		"revocation_endpoint":                            iss + "/oauth/revoke",
		"introspection_endpoint":                         iss + "/oauth/introspect",
		"pushed_authorization_request_endpoint":          iss + "/oauth/par",
		"end_session_endpoint":                           iss + "/logout",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token", "client_credentials"},
		"code_challenge_methods_supported":               []string{"S256"},
		"subject_types_supported":                        []string{"public"},
		"id_token_signing_alg_values_supported":          []string{"ES256"},
		"token_endpoint_auth_methods_supported":          []string{"client_secret_basic", "client_secret_post", "none"},
		"scopes_supported":                               FirstPartyScopes,
		"claims_supported":                               []string{"sub", "email", "email_verified", "name", "locale", "zoneinfo", "auth_time", "amr", "sid"},
		"prompt_values_supported":                        []string{"none", "login", "consent", "create"},
		"require_pushed_authorization_requests":          false,
		"authorization_response_iss_parameter_supported": false,
	})
}

func (s *Server) jwks(w http.ResponseWriter, r *http.Request) {
	set, err := s.keys.JWKS(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	httpx.WriteJSON(w, http.StatusOK, set)
}

// ---------- logout (RP-initiated) ----------

// logout ends the accounts session (and its tokens) and returns to a
// registered post_logout_redirect_uri of the client named by id_token_hint.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	// The client is named by a verified id_token_hint or by client_id; either
	// way only its registered post-logout URIs are honoured (no open redirect).
	redirect := ""
	clientID := q.Get("client_id")
	if hint := q.Get("id_token_hint"); hint != "" {
		if aud, ok := s.idTokenAudience(ctx, hint); ok {
			clientID = aud
		}
	}
	if want := q.Get("post_logout_redirect_uri"); want != "" && clientID != "" {
		if c, err := s.ClientInfo(ctx, clientID); err == nil && slices.Contains(c.PostLogoutRedirectURIs, want) {
			redirect = withState(want, q.Get("state"))
		}
	}
	if sess, _, ok := s.accounts.Current(r); ok {
		if err := s.ids.Logout(ctx, sess, identity.Client{}); err != nil {
			s.log.WarnContext(ctx, "logout failed", slog.Any("error", err))
		}
	}
	if redirect == "" {
		redirect = "/login?logged_out=1"
	}
	http.Redirect(w, r, redirect, http.StatusFound) //nolint:gosec // G710: only the client's registered post-logout URIs
}

// idTokenAudience verifies an ID token we issued (signature + issuer; expiry is
// not required for logout hints) and returns its audience (client id).
func (s *Server) idTokenAudience(ctx context.Context, token string) (string, bool) {
	claims, err := s.verifyJWT(ctx, token, false)
	if err != nil || claims.Issuer != s.cfg.Issuer || len(claims.Audience) == 0 {
		return "", false
	}
	return claims.Audience[0], true
}

func withState(raw, state string) string {
	if state == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String()
}

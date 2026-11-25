package auth

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// Rate limits (per IP unless noted). Login lockout per account+IP lives in identity.
var (
	limitLogin    = ratelimit.PerMinute(30, 10)
	limitSignup   = ratelimit.PerMinute(5, 5)
	limitForgot   = ratelimit.PerMinute(5, 5)
	limitForgotID = ratelimit.Limit{Rate: 3.0 / 3600, Burst: 3} // per email: 3 per hour
	limitMFA      = ratelimit.PerMinute(30, 10)
	limitToken    = ratelimit.PerMinute(20, 10)                // reset / verify links
	limitResend   = ratelimit.Limit{Rate: 3.0 / 600, Burst: 3} // per user: 3 per 10 min
)

func (h *Handler) apiRoutes(r chi.Router) {
	r.Post("/signup", h.apiSignup)
	r.Post("/login", h.apiLogin)
	r.Post("/login/mfa", h.apiLoginMFA)
	r.Post("/login/mfa/webauthn/begin", h.apiMFAWebAuthnBegin)
	r.Post("/login/mfa/webauthn/finish", h.apiMFAWebAuthnFinish)
	r.Post("/webauthn/login/begin", h.apiPasskeyBegin)
	r.Post("/webauthn/login/finish", h.apiPasskeyFinish)
	r.Post("/logout", h.apiLogout)
	r.Post("/password/forgot", h.apiForgot)
	r.Post("/password/reset", h.apiReset)
	r.Post("/email/verify", h.apiVerifyEmail)
	r.Post("/email/confirm", h.apiConfirmEmail)
	r.Post("/email/revert", h.apiRevertEmail)
	r.Post("/consent", h.apiConsent)

	// Signed-in only.
	r.Group(func(r chi.Router) {
		r.Use(h.requireSession)
		r.Post("/password/change", h.apiChangePassword)
		r.Post("/email/resend", h.apiResendVerification)
		r.Post("/email/change", h.apiChangeEmail)
		r.Post("/profile", h.apiProfile)
		r.Post("/mfa/totp/setup", h.apiTOTPSetup)
		r.Post("/mfa/totp/confirm", h.apiTOTPConfirm)
		r.Delete("/mfa/totp", h.apiTOTPDisable)
		r.Post("/webauthn/register/begin", h.apiRegisterBegin)
		r.Post("/webauthn/register/finish", h.apiRegisterFinish)
		r.Delete("/webauthn/credentials/{id}", h.apiDeleteCredential)
		r.Post("/recovery-codes/regenerate", h.apiRegenerateCodes)
		r.Get("/sessions", h.apiListSessions)
		r.Delete("/sessions/{id}", h.apiRevokeSession)
		r.Delete("/sessions", h.apiRevokeOtherSessions)
		r.Post("/account/delete", h.apiDeleteAccount)
	})
}

// ---------- plumbing ----------

type sessionKey struct{}

type authed struct {
	sess identity.Session
	user identity.User
}

func (h *Handler) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, u, ok := h.Current(r)
		if !ok {
			httpx.WriteError(w, r, errs.Unauthenticated("not_signed_in", "Please sign in again."))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, authed{s, u})))
	})
}

func signedIn(r *http.Request) authed { return r.Context().Value(sessionKey{}).(authed) }

func ok(w http.ResponseWriter, v any) {
	if v == nil {
		v = map[string]any{}
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

// allow applies a rate limit, failing open (with a log) if Valkey is down:
// login lockout still protects accounts, and an outage must not lock everyone out.
func (h *Handler) allow(w http.ResponseWriter, r *http.Request, name, id string, lim ratelimit.Limit) bool {
	res, err := h.limiter.Allow(r.Context(), cache.GlobalKey("rl", name, id), lim)
	if err != nil {
		h.log.WarnContext(r.Context(), "rate limiter unavailable", slog.Any("error", err))
		return true
	}
	if !res.Allowed {
		httpx.WriteError(w, r, errs.RateLimited("rate_limited", "Too many requests. Please wait and try again.", res.RetryAfter))
		return false
	}
	return true
}

// signupLimit is the per-address sign-up limit (limitSignup unless configured).
func (h *Handler) signupLimit() ratelimit.Limit {
	if n := h.cfg.SignupPerMinute; n > 0 {
		return ratelimit.PerMinute(n, n)
	}
	return limitSignup
}

func (h *Handler) ip(r *http.Request) string { return h.client(r).IP.String() }

// checkCaptcha verifies a Turnstile token when required (and configured).
func (h *Handler) checkCaptcha(w http.ResponseWriter, r *http.Request, token string, required bool) bool {
	if !required || h.turnstile == nil {
		return true
	}
	if token == "" {
		httpx.WriteError(w, r, errs.Invalid("captcha_required", Messages.T(localeOf(r), "common.captcha_required")))
		return false
	}
	pass, err := h.turnstile.Verify(r.Context(), token, h.ip(r))
	if err != nil {
		h.log.WarnContext(r.Context(), "turnstile unavailable; allowing", slog.Any("error", err))
		return true
	}
	if !pass {
		httpx.WriteError(w, r, errs.Invalid("captcha_required", Messages.T(localeOf(r), "common.captcha_required")))
		return false
	}
	return true
}

// finishLogin turns a LoginResult into cookies and the next URL.
func (h *Handler) finishLogin(w http.ResponseWriter, res identity.LoginResult, returnTo string) {
	returnTo = safeReturnTo(returnTo)
	if res.MFARequired() {
		setCookie(w, cookieMFA, res.MFAToken, 5*time.Minute, http.SameSiteStrictMode)
		ok(w, map[string]string{"redirect": "/login/mfa?" + url.Values{"return_to": {returnTo}}.Encode()})
		return
	}
	clearCookie(w, cookieMFA)
	if res.Token != "" {
		h.setSession(w, res.Token)
	}
	ok(w, map[string]string{"redirect": returnTo})
}

// ---------- sign up / sign in ----------

func (h *Handler) apiSignup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email, Password, Name, Locale, Captcha string
		ReturnTo                               string `json:"return_to"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.allow(w, r, "signup", h.ip(r), h.signupLimit()) || !h.checkCaptcha(w, r, in.Captcha, true) {
		return
	}
	ensureDevice(w, r)
	if in.Locale == "" {
		in.Locale = localeOf(r)
	}
	res, err := h.ids.Signup(r.Context(), identity.SignupInput{Email: in.Email, Password: in.Password, Name: in.Name, Locale: in.Locale}, h.client(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.finishLogin(w, res, in.ReturnTo)
}

func (h *Handler) apiLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email, Password, Captcha string
		ReturnTo                 string `json:"return_to"`
		Reauth                   string
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	c := h.client(r)
	if !h.allow(w, r, "login", c.IP.String(), limitLogin) {
		return
	}
	if !h.checkCaptcha(w, r, in.Captcha, h.ids.CaptchaRequired(r.Context(), c.IP)) {
		return
	}
	ensureDevice(w, r)
	res, err := h.ids.LoginPassword(r.Context(), in.Email, in.Password, c, h.currentPtr(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.finishLogin(w, res, in.ReturnTo)
}

func (h *Handler) mfaToken(r *http.Request) string {
	if c, err := r.Cookie(cookieMFA); err == nil {
		return c.Value
	}
	return ""
}

func (h *Handler) apiLoginMFA(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Method, Code string
		ReturnTo     string `json:"return_to"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.allow(w, r, "mfa", h.ip(r), limitMFA) {
		return
	}
	res, err := h.ids.CompleteMFA(r.Context(), h.mfaToken(r), in.Method, in.Code, h.client(r), h.currentPtr(r))
	if err != nil {
		if errs.As(err).Code == "mfa_challenge_expired" {
			clearCookie(w, cookieMFA)
		}
		httpx.WriteError(w, r, err)
		return
	}
	h.finishLogin(w, res, returnFromReferer(r, in.ReturnTo))
}

func (h *Handler) apiMFAWebAuthnBegin(w http.ResponseWriter, r *http.Request) {
	opts, err := h.ids.BeginMFAWebAuthn(r.Context(), h.mfaToken(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, map[string]any{"options": opts})
}

func (h *Handler) apiMFAWebAuthnFinish(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, "mfa", h.ip(r), limitMFA) {
		return
	}
	res, err := h.ids.FinishMFAWebAuthn(r.Context(), h.mfaToken(r), http.MaxBytesReader(w, r.Body, 64<<10), h.client(r), h.currentPtr(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.finishLogin(w, res, returnFromReferer(r, ""))
}

func (h *Handler) apiPasskeyBegin(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, "login", h.ip(r), limitLogin) {
		return
	}
	opts, ceremony, err := h.ids.BeginPasskeyLogin(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, map[string]any{"options": opts, "ceremony": ceremony})
}

func (h *Handler) apiPasskeyFinish(w http.ResponseWriter, r *http.Request) {
	ensureDevice(w, r)
	q := r.URL.Query()
	res, err := h.ids.FinishPasskeyLogin(r.Context(), q.Get("ceremony"), http.MaxBytesReader(w, r.Body, 64<<10), h.client(r), h.currentPtr(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.finishLogin(w, res, q.Get("return_to"))
}

// returnFromReferer recovers return_to from the MFA page URL when the form did
// not carry it.
func returnFromReferer(r *http.Request, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if ref, err := url.Parse(r.Referer()); err == nil {
		return ref.Query().Get("return_to")
	}
	return ""
}

func (h *Handler) apiLogout(w http.ResponseWriter, r *http.Request) {
	if s, _, ok := h.Current(r); ok {
		if err := h.ids.Logout(r.Context(), s, h.client(r)); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	clearCookie(w, cookieSession)
	ok(w, map[string]string{"redirect": "/login?logged_out=1"})
}

// ---------- passwords & email ----------

func (h *Handler) apiForgot(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email, Captcha string }
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.allow(w, r, "forgot", h.ip(r), limitForgot) || !h.checkCaptcha(w, r, in.Captcha, true) {
		return
	}
	// Per-address limit; on overflow, answer as if sent (no enumeration).
	if res, err := h.limiter.Allow(r.Context(), cache.GlobalKey("rl", "forgot_email", strings.ToLower(strings.TrimSpace(in.Email))), limitForgotID); err == nil && !res.Allowed {
		ok(w, nil)
		return
	}
	if err := h.ids.RequestPasswordReset(r.Context(), in.Email, h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, nil)
}

func (h *Handler) apiReset(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token, Password string }
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.allow(w, r, "token", h.ip(r), limitToken) {
		return
	}
	if err := h.ids.ResetPassword(r.Context(), in.Token, in.Password, h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	clearCookie(w, cookieSession)
	ok(w, nil)
}

func (h *Handler) tokenAction(fn func(ctx context.Context, token string, c identity.Client) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Token string }
		if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if !h.allow(w, r, "token", h.ip(r), limitToken) {
			return
		}
		if err := fn(r.Context(), in.Token, h.client(r)); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ok(w, nil)
	}
}

func (h *Handler) apiVerifyEmail(w http.ResponseWriter, r *http.Request) {
	h.tokenAction(func(ctx context.Context, t string, c identity.Client) error {
		_, err := h.ids.VerifyEmail(ctx, t, c)
		return err
	})(w, r)
}

func (h *Handler) apiConfirmEmail(w http.ResponseWriter, r *http.Request) {
	h.tokenAction(h.ids.ConfirmEmailChange)(w, r)
}

func (h *Handler) apiRevertEmail(w http.ResponseWriter, r *http.Request) {
	h.tokenAction(h.ids.RevertEmailChange)(w, r)
}

func (h *Handler) apiChangePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CurrentPassword string `json:"current_password"`
		Password        string
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	a := signedIn(r)
	if err := h.ids.ChangePassword(r.Context(), a.sess, in.CurrentPassword, in.Password, h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, nil)
}

func (h *Handler) apiResendVerification(w http.ResponseWriter, r *http.Request) {
	a := signedIn(r)
	if !h.allow(w, r, "resend", a.user.ID.String(), limitResend) {
		return
	}
	if err := h.ids.ResendVerification(r.Context(), a.user); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, nil)
}

func (h *Handler) apiChangeEmail(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email string }
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.ids.RequestEmailChange(r.Context(), signedIn(r).sess, in.Email, h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, nil)
}

func (h *Handler) apiProfile(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name, Locale, Timezone string
		Version                int32
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u, err := h.ids.UpdateProfile(r.Context(), signedIn(r).user.ID, identity.ProfileInput{
		Name: in.Name, Locale: in.Locale, Timezone: in.Timezone, Version: in.Version})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setCookie(w, cookieLang, u.Locale, 365*24*time.Hour, http.SameSiteLaxMode)
	ok(w, nil)
}

// ---------- MFA management ----------

func (h *Handler) apiTOTPSetup(w http.ResponseWriter, r *http.Request) {
	setup, err := h.ids.BeginTOTP(r.Context(), signedIn(r).sess)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, map[string]string{"otpauth_uri": setup.OTPAuthURI, "qr_svg": setup.QRSVG, "secret": setup.Secret})
}

func (h *Handler) apiTOTPConfirm(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code string }
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	codes, err := h.ids.ConfirmTOTP(r.Context(), signedIn(r).sess, in.Code, h.client(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, map[string]any{"recovery_codes": codes})
}

func (h *Handler) apiTOTPDisable(w http.ResponseWriter, r *http.Request) {
	if err := h.ids.DisableTOTP(r.Context(), signedIn(r).sess, h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, nil)
}

func (h *Handler) apiRegisterBegin(w http.ResponseWriter, r *http.Request) {
	var in struct{ Passkey bool }
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	opts, ceremony, err := h.ids.BeginWebAuthnRegistration(r.Context(), signedIn(r).sess, in.Passkey)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, map[string]any{"options": opts, "ceremony": ceremony})
}

func (h *Handler) apiRegisterFinish(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	codes, err := h.ids.FinishWebAuthnRegistration(r.Context(), signedIn(r).sess, q.Get("ceremony"), q.Get("nickname"),
		io.LimitReader(r.Body, 64<<10), h.client(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, map[string]any{"recovery_codes": codes})
}

func (h *Handler) apiDeleteCredential(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("credential_not_found", "Security key not found."))
		return
	}
	if err := h.ids.DeleteWebAuthnCredential(r.Context(), signedIn(r).sess, id, h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, nil)
}

func (h *Handler) apiRegenerateCodes(w http.ResponseWriter, r *http.Request) {
	codes, err := h.ids.RegenerateRecoveryCodes(r.Context(), signedIn(r).sess, h.client(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, map[string]any{"recovery_codes": codes})
}

// ---------- sessions & account ----------

type sessionView struct {
	ID       uuid.UUID `json:"id"`
	Device   string    `json:"device"`
	IP       string    `json:"ip"`
	LastSeen string    `json:"last_seen"`
	Current  bool      `json:"current"`
	Created  time.Time `json:"created_at"`
}

func (h *Handler) sessionViews(ctx context.Context, a authed) ([]sessionView, error) {
	list, err := h.ids.ListSessions(ctx, a.user.ID)
	if err != nil {
		return nil, err
	}
	out := make([]sessionView, 0, len(list))
	for _, s := range list {
		v := sessionView{ID: s.ID, Device: identity.SummarizeUserAgent(s.UserAgent), Current: s.ID == a.sess.ID,
			LastSeen: s.LastSeenAt.UTC().Format("2006-01-02 15:04 UTC"), Created: s.CreatedAt}
		if s.Ip != nil {
			v.IP = s.Ip.String()
		}
		out = append(out, v)
	}
	return out, nil
}

func (h *Handler) apiListSessions(w http.ResponseWriter, r *http.Request) {
	views, err := h.sessionViews(r.Context(), signedIn(r))
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	ok(w, map[string]any{"data": views})
}

func (h *Handler) apiRevokeSession(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, identity.ErrSessionNotFound)
		return
	}
	a := signedIn(r)
	if err := h.ids.RevokeSession(r.Context(), a.user.ID, id, "user", h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if id == a.sess.ID {
		clearCookie(w, cookieSession)
	}
	ok(w, nil)
}

func (h *Handler) apiRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	a := signedIn(r)
	if err := h.ids.RevokeOtherSessions(r.Context(), a.user.ID, a.sess.ID, "user", h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, nil)
}

func (h *Handler) apiDeleteAccount(w http.ResponseWriter, r *http.Request) {
	if err := h.ids.DeleteAccount(r.Context(), signedIn(r).sess, h.client(r)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	clearCookie(w, cookieSession)
	ok(w, map[string]string{"redirect": "/login?deleted=1"})
}

// ---------- consent ----------

func (h *Handler) apiConsent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ReturnTo string `json:"return_to"`
		Approve  bool
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	_, u, signed := h.Current(r)
	if !signed {
		httpx.WriteError(w, r, errs.Unauthenticated("not_signed_in", "Please sign in again."))
		return
	}
	req, err := parseAuthorizeReturn(in.ReturnTo)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	client, err := h.oauth.ClientInfo(r.Context(), req.clientID)
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("client_not_found", "Unknown application."))
		return
	}
	if !in.Approve {
		// Deny: back to the client's registered redirect URI with access_denied.
		if !contains(client.GetRedirectURIs(), req.redirectURI) {
			ok(w, map[string]string{"redirect": "/account"})
			return
		}
		q := url.Values{"error": {"access_denied"}}
		if req.state != "" {
			q.Set("state", req.state)
		}
		sep := "?"
		if strings.Contains(req.redirectURI, "?") {
			sep = "&"
		}
		ok(w, map[string]string{"redirect": req.redirectURI + sep + q.Encode()})
		return
	}
	scopes := req.scopes
	if len(scopes) == 0 { // PAR: the request lives server-side; consent to the client's registered scopes
		scopes = client.GetScopes()
	}
	if err := h.oauth.GrantConsent(r.Context(), u.ID, req.clientID, scopes); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	ok(w, map[string]string{"redirect": safeReturnTo(in.ReturnTo)})
}

type authorizeReturn struct {
	clientID, redirectURI, state string
	scopes                       []string
}

// parseAuthorizeReturn reads the pending /oauth/authorize request. For PAR
// requests the scopes live server-side; the consent then covers what the
// client is registered for.
func parseAuthorizeReturn(rt string) (authorizeReturn, error) {
	if !strings.HasPrefix(rt, "/oauth/authorize?") {
		return authorizeReturn{}, errs.Invalid("invalid_return_to", "Invalid request.")
	}
	u, err := url.Parse(rt)
	if err != nil {
		return authorizeReturn{}, errs.Invalid("invalid_return_to", "Invalid request.")
	}
	q := u.Query()
	return authorizeReturn{clientID: q.Get("client_id"), redirectURI: q.Get("redirect_uri"), state: q.Get("state"),
		scopes: strings.Fields(q.Get("scope"))}, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

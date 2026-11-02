package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/identity"
)

// emailLink returns a query parameter of the link in the latest queued
// account email of a template to an address.
func (e *env) emailLink(t *testing.T, template, to, param string) string {
	t.Helper()
	var raw []byte
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT args FROM river_job WHERE kind = 'identity.send_email'
		AND args->>'template' = $1 AND args->>'to' = $2 ORDER BY id DESC LIMIT 1`, template, to).Scan(&raw), "no %s email to %s", template, to)
	var a identity.SendEmailArgs
	require.NoError(t, json.Unmarshal(raw, &a))
	u, err := url.Parse(a.Vars["link"])
	require.NoError(t, err)
	v := u.Query().Get(param)
	require.NotEmpty(t, v, "the %s link has no %s: %s", template, param, a.Vars["link"])
	return v
}

// another is a second browser for the same user.
func (e *env) another(t *testing.T) *env {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := *e.client
	c.Jar = jar
	o := *e
	o.client = &c
	return &o
}

func (e *env) login(t *testing.T, email, password string) (int, map[string]any) {
	t.Helper()
	return e.api(t, http.MethodPost, "/api/login", map[string]any{"email": email, "password": password})
}

func (e *env) signedIn(t *testing.T) bool {
	t.Helper()
	resp, _ := e.get(t, "/account")
	return resp.StatusCode == http.StatusOK
}

// The account API end to end over HTTP (specs 01): email verification,
// forgotten and changed passwords, profile, email change and its revert,
// sessions on other devices, two-step verification and deleting the account.
func TestAccountLifecycleThroughAPI(t *testing.T) {
	e := newEnv(t)
	const email = "life@example.com"
	e.signup(t, email)

	// Verify the address with the emailed link (a token works once).
	tok := e.emailLink(t, identity.EmailVerify, email, "token")
	status, out := e.api(t, http.MethodPost, "/api/email/verify", map[string]any{"token": tok})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = e.api(t, http.MethodPost, "/api/email/verify", map[string]any{"token": tok})
	assert.NotEqual(t, http.StatusOK, status, "a used token is refused")

	// Profile (optimistic locking: the current version).
	var version int32
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT version FROM users WHERE email = $1`, email).Scan(&version))
	status, _ = e.api(t, http.MethodPost, "/api/profile", map[string]any{"name": "Old", "locale": "ar", "timezone": "Asia/Qatar", "version": version + 7})
	assert.Equal(t, http.StatusConflict, status, "a stale version is refused")
	status, out = e.api(t, http.MethodPost, "/api/profile", map[string]any{"name": "Sara Ali", "locale": "ar", "timezone": "Asia/Qatar", "version": version})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Change the password while signed in (the current one is required).
	status, _ = e.api(t, http.MethodPost, "/api/password/change", map[string]any{"current_password": "wrong-password", "password": "amber-river-flows-north"})
	assert.NotEqual(t, http.StatusOK, status, "the current password is checked")
	status, out = e.api(t, http.MethodPost, "/api/password/change", map[string]any{"current_password": pw, "password": "amber-river-flows-north"})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Forgotten password: an unknown address answers the same (no enumeration).
	status, _ = e.api(t, http.MethodPost, "/api/password/forgot", map[string]any{"email": "nobody@example.com"})
	assert.Equal(t, http.StatusOK, status)
	status, _ = e.api(t, http.MethodPost, "/api/password/forgot", map[string]any{"email": email})
	require.Equal(t, http.StatusOK, status)
	reset := e.emailLink(t, identity.EmailResetPassword, email, "token")
	status, out = e.api(t, http.MethodPost, "/api/password/reset", map[string]any{"token": reset, "password": "copper-lantern-at-noon"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.False(t, e.signedIn(t), "a reset signs this browser out")
	status, _ = e.login(t, email, "amber-river-flows-north")
	assert.NotEqual(t, http.StatusOK, status, "the old password no longer works")
	status, out = e.login(t, email, "copper-lantern-at-noon")
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Sessions: a second device, listed, then signed out from here.
	phone := e.another(t)
	status, _ = phone.login(t, email, "copper-lantern-at-noon")
	require.Equal(t, http.StatusOK, status)
	require.True(t, phone.signedIn(t))
	status, out = e.api(t, http.MethodGet, "/api/sessions", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.GreaterOrEqual(t, len(out["data"].([]any)), 2, "both devices are listed")
	status, _ = e.api(t, http.MethodDelete, "/api/sessions", nil)
	require.Equal(t, http.StatusOK, status)
	assert.False(t, phone.signedIn(t), "the other device is signed out")
	assert.True(t, e.signedIn(t), "this one stays signed in")

	// Email change: confirmed from the new address; the old one can revert it.
	status, out = e.api(t, http.MethodPost, "/api/email/change", map[string]any{"email": "new-life@example.com"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	confirm := e.emailLink(t, identity.EmailChangeConfirm, "new-life@example.com", "change")
	status, out = e.api(t, http.MethodPost, "/api/email/confirm", map[string]any{"token": confirm})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = phone.login(t, "new-life@example.com", "copper-lantern-at-noon")
	assert.Equal(t, http.StatusOK, status, "the new address signs in")
	revert := e.emailLink(t, identity.EmailChangeNotice, email, "revert")
	status, out = e.api(t, http.MethodPost, "/api/email/revert", map[string]any{"token": revert})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.login(t, email, "copper-lantern-at-noon")
	require.Equal(t, http.StatusOK, status, "reverted to the old address: %v", out)

	// Two-step verification: on, new recovery codes (needs a recent second
	// factor), off.
	status, setup := e.api(t, http.MethodPost, "/api/mfa/totp/setup", nil)
	require.Equal(t, http.StatusOK, status, "%v", setup)
	secret := setup["secret"].(string)
	status, out = e.api(t, http.MethodPost, "/api/mfa/totp/confirm", map[string]any{"code": code(t, secret, time.Now())})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, _ = e.api(t, http.MethodPost, "/api/logout", nil)
	status, out = e.login(t, email, "copper-lantern-at-noon")
	require.Equal(t, http.StatusOK, status)
	require.True(t, strings.HasPrefix(out["redirect"].(string), "/login/mfa"), "%v", out)
	status, out = e.api(t, http.MethodPost, "/api/login/mfa", map[string]any{"method": "totp", "code": code(t, secret, time.Now().Add(30*time.Second))})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.api(t, http.MethodPost, "/api/recovery-codes/regenerate", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["recovery_codes"], 10)
	status, out = e.api(t, http.MethodDelete, "/api/mfa/totp", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Deleting the account signs out everywhere; the address can't sign in.
	status, out = e.api(t, http.MethodPost, "/api/account/delete", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.False(t, e.signedIn(t))
	status, _ = e.login(t, email, "copper-lantern-at-noon")
	assert.NotEqual(t, http.StatusOK, status, "a deleted account can't sign in")
}

// Sign-in-only routes refuse anonymous callers, and token routes refuse
// garbage (no account is touched).
func TestAccountAPIGuards(t *testing.T) {
	e := newEnv(t)
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/api/password/change"}, {http.MethodPost, "/api/email/change"}, {http.MethodPost, "/api/profile"},
		{http.MethodGet, "/api/sessions"}, {http.MethodDelete, "/api/sessions"}, {http.MethodPost, "/api/account/delete"},
		{http.MethodPost, "/api/mfa/totp/setup"}, {http.MethodDelete, "/api/mfa/totp"}, {http.MethodPost, "/api/recovery-codes/regenerate"},
	} {
		status, _ := e.api(t, r.method, r.path, map[string]any{})
		assert.Equal(t, http.StatusUnauthorized, status, "%s %s needs a session", r.method, r.path)
	}
	for _, p := range []string{"/api/email/verify", "/api/email/confirm", "/api/email/revert", "/api/password/reset"} {
		status, _ := e.api(t, http.MethodPost, p, map[string]any{"token": "not-a-real-token", "password": "copper-lantern-at-noon"})
		assert.GreaterOrEqual(t, status, 400, "%s refuses a bad token", p)
	}
}

package oauth

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cliFlow signs the CLI in through a loopback redirect on the given port.
func (e *env) cliFlow(t *testing.T, cookie, redirect string) (int, map[string]any) {
	t.Helper()
	verifier, challenge := pkce()
	resp := e.get(t, authorizeQuery(CLIClientID, redirect, challenge, "S256", ""), cookie)
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	code := loc.Query().Get("code")
	if code == "" {
		return resp.StatusCode, map[string]any{"location": loc.String()}
	}
	require.Equal(t, redirect, loc.Scheme+"://"+loc.Host+loc.Path)
	return e.post(t, "/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect},
		"client_id": {CLIClientID}, "code_verifier": {verifier}}, "", "")
}

func TestCLISignInAndDevices(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	require.NoError(t, e.srv.UpsertClient(ctx, CLIClient(audience)))
	_, cookie := e.login(t, "dev@example.com")

	// Any loopback port; nothing but the loopback callback.
	status, tok := e.cliFlow(t, cookie, "http://127.0.0.1:53127/callback")
	require.Equal(t, http.StatusOK, status, "%v", tok)
	require.NotEmpty(t, tok["refresh_token"])
	for _, bad := range []string{"http://127.0.0.1:53127/other", "http://evil.example/callback"} {
		_, out := e.cliFlow(t, cookie, bad)
		assert.NotContains(t, out["location"], "code=", bad)
	}

	p, err := e.verifier.Verify(ctx, tok["access_token"].(string))
	require.NoError(t, err)
	assert.Equal(t, CLIClientID, p.ClientID)
	cli := WithPrincipal(ctx, p)

	// The admin, signed in through the same browser session.
	admin := e.codeFlow(t, cookie)
	ap, err := e.verifier.Verify(ctx, admin["access_token"].(string))
	require.NoError(t, err)
	_, err = e.srv.RegisterCLIDevice(WithPrincipal(ctx, ap), "laptop")
	assert.Error(t, err, "only the CLI registers devices")

	d, err := e.srv.RegisterCLIDevice(cli, "laptop")
	require.NoError(t, err)
	again, err := e.srv.RegisterCLIDevice(cli, "laptop 2")
	require.NoError(t, err)
	assert.Equal(t, d.ID, again.ID, "one device per sign-in")
	_, err = e.srv.RegisterCLIDevice(cli, "")
	assert.Error(t, err)
	require.NoError(t, e.srv.TouchCLIDevice(cli, d.ID))
	assert.True(t, e.audit.Has("cli.device_registered"))

	list, err := e.srv.CLIDevices(WithPrincipal(ctx, ap))
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "laptop 2", list[0].Name)

	// Signing the computer out (from the admin) ends the CLI's tokens only.
	require.NoError(t, e.srv.SignOutCLIDevice(WithPrincipal(ctx, ap), d.ID))
	status, body := e.post(t, "/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)},
		"client_id": {CLIClientID}}, "", "")
	assert.Equal(t, http.StatusBadRequest, status, "%v", body)
	status, body = e.refresh(t, admin["refresh_token"].(string))
	assert.Equal(t, http.StatusOK, status, "the admin stays signed in: %v", body)
	assert.Error(t, e.srv.SignOutCLIDevice(cli, d.ID), "already signed out")
	list, err = e.srv.CLIDevices(cli)
	require.NoError(t, err)
	assert.Empty(t, list)
}

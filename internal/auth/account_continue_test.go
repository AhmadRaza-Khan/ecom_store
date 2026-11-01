package auth

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only the admin's step-up sign-in is a place to continue to.
func TestAdminContinueAllowsOnlyTheAdminSignIn(t *testing.T) {
	h := &Handler{cfg: Config{AdminURL: "https://admin.sooquna.test"}}
	ok := "https://admin.sooquna.test/bff/login?return_to=%2Fstore%2Fdemo%2Fsettings%2Fpayments&step_up=1"
	assert.Equal(t, ok, h.adminContinue(ok))
	for _, bad := range []string{
		"", "/bff/login?step_up=1", "https://evil.example/bff/login", "http://admin.sooquna.test/bff/login",
		"https://admin.sooquna.test/store/demo", "https://admin.sooquna.test.evil.example/bff/login",
		"https://user@admin.sooquna.test/bff/login", "javascript:alert(1)",
	} {
		assert.Empty(t, h.adminContinue(bad), bad)
	}
}

// Sent from the admin to turn on two-step verification, the account page
// says why and, once it's on, links back to the admin's step-up sign-in
// (which returns to the page the user was on).
func TestAccountPageContinuesToAdminAfterMFA(t *testing.T) {
	e := newEnv(t)
	const email = "stepup@example.com"
	back := "https://admin.sooquna.test/bff/login?return_to=%2Fstore%2Fdemo%2Fsettings%2Fpayments&step_up=1"
	page := "/account?" + url.Values{"continue": {back}}.Encode()

	// Signed out: the sign-in keeps the way back.
	noFollow := *e.client
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.base+page, nil)
	require.NoError(t, err)
	resp, err := noFollow.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusFound, resp.StatusCode)
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, page, loc.Query().Get("return_to"))

	banner := regexp.MustCompile(`(?s)<div[^>]*data-continue-banner>.*?</div>`)
	e.signup(t, email)
	_, body := e.get(t, page)
	assert.Contains(t, banner.FindString(body), "Turn on two-step verification below to continue")
	assert.NotContains(t, banner.FindString(body), "href=", "no way back until it's on (the codes panel shows it once it is)")

	status, setup := e.api(t, http.MethodPost, "/api/mfa/totp/setup", nil)
	require.Equal(t, http.StatusOK, status, "%v", setup)
	status, out := e.api(t, http.MethodPost, "/api/mfa/totp/confirm", map[string]any{"code": code(t, setup["secret"].(string), time.Now())})
	require.Equal(t, http.StatusOK, status, "%v", out)

	_, body = e.get(t, page)
	assert.Contains(t, banner.FindString(body), `href="`+html.EscapeString(back)+`"`, "back to the admin")
	assert.Contains(t, banner.FindString(body), "Two-step verification is on")

	_, body = e.get(t, "/account?continue="+url.QueryEscape("https://evil.example/bff/login"))
	assert.Empty(t, banner.FindString(body), "anywhere else is dropped")
	assert.NotContains(t, body, `href="https://evil.example`)
}

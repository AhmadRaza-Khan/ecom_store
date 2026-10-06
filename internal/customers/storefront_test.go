package customers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/tenancy"
)

func TestStorefrontAccountHTTP(t *testing.T) {
	e := newEnv(t)
	sc, _ := tenancy.FromContext(e.ctx)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(tenancy.NewContext(req.Context(), sc)))
		})
	})
	e.s.StorefrontRoutes(r, nil)

	send := func(method, path string, body any, headers map[string]string, cookie *http.Cookie) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequestWithContext(t.Context(), method, "https://acme.myecom.test"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	ok := map[string]string{csrfHeader: "1", "Origin": "https://acme.myecom.test"}

	assert.Equal(t, http.StatusForbidden, send(http.MethodPost, "/account/api/code", map[string]string{"email": "a@example.com"}, nil, nil).Code,
		"no CSRF header")
	assert.Equal(t, http.StatusForbidden, send(http.MethodPost, "/account/api/code", map[string]string{"email": "a@example.com"},
		map[string]string{csrfHeader: "1", "Origin": "https://evil.example"}, nil).Code, "foreign origin")
	require.Equal(t, http.StatusAccepted, send(http.MethodPost, "/account/api/code", map[string]string{"email": "a@example.com"}, ok, nil).Code)

	vars, _ := e.lastEmail("customer_login_code")
	rec := send(http.MethodPost, "/account/api/code/verify", map[string]string{"email": "a@example.com", "code": vars["code"]}, ok, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie {
			cookie = c
		}
	}
	require.NotNil(t, cookie)
	assert.True(t, cookie.HttpOnly && cookie.Secure)
	assert.Equal(t, http.SameSiteLaxMode, cookie.SameSite)

	rec = send(http.MethodGet, "/account/api/me", nil, nil, cookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"email":"a@example.com"`)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	assert.Equal(t, http.StatusUnauthorized, send(http.MethodGet, "/account/api/me", nil, nil, nil).Code)
	require.Equal(t, http.StatusNoContent, send(http.MethodPost, "/account/api/logout", nil, ok, cookie).Code)
	assert.Equal(t, http.StatusUnauthorized, send(http.MethodGet, "/account/api/me", nil, nil, cookie).Code, "signed out")
}

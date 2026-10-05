package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/otel"
)

func newTestRouter(t *testing.T, logs *bytes.Buffer) (*Health, http.Handler) {
	t.Helper()
	log := otel.NewLogger(logs, otel.LogOptions{Service: "test", Level: slog.LevelDebug})
	h := NewHealth()
	r := NewRouter("test", log, h)
	r.Get("/boom", func(http.ResponseWriter, *http.Request) { panic("kaboom") })
	r.Get("/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, r, errs.Invalid("invalid_item", "Item is invalid.",
			errs.FieldError{Field: "title", Code: "required", Message: "Title is required."}))
	})
	return h, r
}

func TestReadiness(t *testing.T) {
	var logs bytes.Buffer
	h, r := newTestRouter(t, &logs)
	ok := true
	h.Add("db", func(context.Context) error {
		if ok {
			return nil
		}
		return errors.New("down")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok","checks":{"db":"ok"}}`, rec.Body.String())

	ok = false
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"fail","checks":{"db":"fail"}}`, rec.Body.String())

	ok = true
	h.SetDraining()
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestProblemResponseAndRequestID(t *testing.T) {
	var logs bytes.Buffer
	_, r := newTestRouter(t, &logs)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/items/42", nil)
	req.Header.Set(HeaderRequestID, "abc-123")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "abc-123", rec.Header().Get(HeaderRequestID))
	var p Problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	assert.Equal(t, "invalid_item", p.Code)
	assert.Equal(t, ProblemTypeBase+"invalid_item", p.Type)
	assert.Equal(t, "abc-123", p.RequestID)
	require.Len(t, p.Errors, 1)
	assert.Equal(t, "title", p.Errors[0].Field)

	// access log line uses the route pattern, not the raw path
	assert.Contains(t, logs.String(), `"route":"/items/{id}"`)
	assert.Contains(t, logs.String(), `"request_id":"abc-123"`)
}

func TestInvalidIncomingRequestIDIsReplaced(t *testing.T) {
	var logs bytes.Buffer
	_, r := newTestRouter(t, &logs)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
	req.Header.Set(HeaderRequestID, "bad id with spaces <script>")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	got := rec.Header().Get(HeaderRequestID)
	assert.Len(t, got, 36)
}

func TestPanicBecomes500(t *testing.T) {
	var logs bytes.Buffer
	_, r := newTestRouter(t, &logs)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/boom", nil))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "kaboom")
	assert.Contains(t, logs.String(), "panic recovered")
}

func TestNotFoundIsProblem(t *testing.T) {
	var logs bytes.Buffer
	_, r := newTestRouter(t, &logs)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/nope", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
}

func TestDecodeJSON(t *testing.T) {
	type in struct {
		Title string `json:"title"`
		Count int    `json:"count"`
	}
	tests := []struct {
		body string
		code string
	}{
		{`{"title":"a","count":1}`, ""},
		{`{"title":"a","extra":1}`, "invalid_json"},
		{`{"title":"a"} {"title":"b"}`, "invalid_json"},
		{`{"count":"x"}`, "invalid_json"},
		{`{bad`, "invalid_json"},
		{``, "empty_body"},
		{`{"title":"` + strings.Repeat("a", 200) + `"}`, "body_too_large"},
	}
	for _, tt := range tests {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tt.body))
		var dst in
		err := DecodeJSON(httptest.NewRecorder(), req, &dst, 100)
		if tt.code == "" {
			assert.NoError(t, err, tt.body)
			continue
		}
		require.Error(t, err, tt.body)
		assert.Equal(t, tt.code, errs.As(err).Code, tt.body)
	}
}

package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/leads"
)

// The website's contact form (specs 04 §6): POST /public/v1/leads queues
// one email to the sales inbox; bots and floods get nothing through.
func TestLeads(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	post := func(ip string, body map[string]any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/public/v1/leads", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":5555"
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	form := func(over map[string]any) map[string]any {
		f := map[string]any{"name": "Noora", "email": "Noora@Example.com", "phone": "+974 5555 1234", "topic": "sales",
			"business_type": "fashion", "message": "We sell abayas and want to move from Instagram.", "lang": "ar",
			"page": "/contact", "utm": map[string]string{"utm_source": "instagram", "other": "dropped"}, "elapsed_ms": 9000}
		for k, v := range over {
			f[k] = v
		}
		return f
	}
	queued := func() []leads.NotifyArgs {
		rows, err := e.owner.Query(ctx, `SELECT args FROM river_job WHERE kind = 'leads.notify' ORDER BY id`)
		require.NoError(t, err)
		defer rows.Close()
		var out []leads.NotifyArgs
		for rows.Next() {
			var raw []byte
			require.NoError(t, rows.Scan(&raw))
			var a leads.NotifyArgs
			require.NoError(t, json.Unmarshal(raw, &a))
			out = append(out, a)
		}
		return out
	}

	status, out := post("198.51.100.1", form(nil))
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	jobs := queued()
	require.Len(t, jobs, 1)
	l := jobs[0].Lead
	assert.Equal(t, "sales@sooquna.test", jobs[0].To)
	assert.Equal(t, "noora@example.com", l.Email)
	assert.Equal(t, "ar", l.Lang)
	assert.Equal(t, map[string]string{"utm_source": "instagram"}, l.UTM, "only utm_* tags are kept")
	assert.Equal(t, "198.51.100.1", l.IP)

	// The email answers the sender and carries the whole message.
	m := leads.Message(jobs[0].To, l)
	assert.Equal(t, "noora@example.com", m.ReplyTo)
	assert.Contains(t, m.Subject, "Noora")
	assert.Contains(t, m.Text, "move from Instagram")
	assert.Contains(t, m.Text, "utm_source")

	// Bots: a filled honeypot or a form sent in under three seconds is
	// accepted (nothing to learn) but never emailed.
	status, _ = post("198.51.100.2", form(map[string]any{"website": "http://spam.example"}))
	assert.Equal(t, http.StatusAccepted, status)
	status, _ = post("198.51.100.2", form(map[string]any{"elapsed_ms": 400}))
	assert.Equal(t, http.StatusAccepted, status)
	assert.Len(t, queued(), 1)

	// Field errors name the field.
	status, out = post("198.51.100.3", form(map[string]any{"email": "not-an-email"}))
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Equal(t, "email", out["errors"].([]any)[0].(map[string]any)["field"])
	status, out = post("198.51.100.3", form(map[string]any{"message": "hi"}))
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Equal(t, "message", out["errors"].([]any)[0].(map[string]any)["field"])
	status, _ = post("198.51.100.3", form(map[string]any{"topic": "lottery"}))
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// Five an hour from one address.
	for range 5 {
		status, _ = post("198.51.100.4", form(map[string]any{"email": "x@example.org", "elapsed_ms": 1}))
		assert.Equal(t, http.StatusAccepted, status)
	}
	status, _ = post("198.51.100.4", form(nil))
	assert.Equal(t, http.StatusTooManyRequests, status)
}

// A store starts its trial only on a plan that's on sale (the website's
// pricing links pass ?plan=).
func TestStorePlanFromSignup(t *testing.T) {
	e := newEnv(t)
	m := e.user("planned@example.com", true)
	status, out := e.do(plain(m), http.MethodPost, "/admin/v1/stores", map[string]any{"name": "Oud House", "country": "QA", "plan": "development"})
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Equal(t, "invalid_plan", out["code"])
	status, out = e.do(plain(m), http.MethodPost, "/admin/v1/stores", map[string]any{"name": "Oud House", "country": "QA", "plan": "no-such-plan"})
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	status, out = e.do(plain(m), http.MethodPost, "/admin/v1/stores", map[string]any{"name": "Oud House", "country": "QA", "plan": "advanced"})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	sid := out["store_id"].(string)
	e.provision(uuid.MustParse(sid))
	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/billing/subscription"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	sub := out["subscription"].(map[string]any)
	assert.Equal(t, "advanced", sub["plan"].(map[string]any)["key"])
	assert.Equal(t, "trialing", sub["status"])
}

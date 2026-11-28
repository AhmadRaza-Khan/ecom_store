package adminapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/notify"
)

// fakeGraph is Meta's Graph API for one WhatsApp number.
type fakeGraph struct {
	mu        sync.Mutex
	templates []map[string]any
	sent      []map[string]any
	calls     []graphCall // the catalog's calls (specs-v2/58 e)
	quality   string      // the number's quality rating and limit
	limit     string
}

type graphCall struct {
	Method, Path, Query string
	Body                map[string]any
}

func newFakeGraph(t *testing.T) (*fakeGraph, *httptest.Server) {
	f := &fakeGraph{quality: "GREEN", limit: "TIER_1K"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer EAAG-good" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid OAuth access token.","code":190}}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/1100223344":
			_, _ = w.Write([]byte(`{"display_phone_number":"+974 5000 0000","verified_name":"Sahil Store","id":"1100223344","quality_rating":"` + f.quality +
				`","messaging_limit_tier":"` + f.limit + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/9988776655/message_templates":
			for _, t := range f.templates {
				if t["name"] == body["name"] && t["language"] == body["language"] {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"Message template already exists","code":100,"error_subcode":2388024}}`))
					return
				}
			}
			f.templates = append(f.templates, body)
			_, _ = w.Write([]byte(`{"id":"123","status":"PENDING","category":"UTILITY"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/9988776655/message_templates":
			var data []map[string]any
			for _, t := range f.templates {
				data = append(data, map[string]any{"name": t["name"], "language": t["language"], "status": "APPROVED"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case r.Method == http.MethodPost && r.URL.Path == "/1100223344/messages":
			f.sent = append(f.sent, body)
			_, _ = w.Write([]byte(`{"messaging_product":"whatsapp","messages":[{"id":"wamid.HBgM` + string(rune('A'+len(f.sent))) + `"}]}`))
		case r.URL.Path == "/9988776655/product_catalogs" || r.URL.Path == "/1100223344/whatsapp_commerce_settings":
			f.calls = append(f.calls, graphCall{r.Method, r.URL.Path, r.URL.RawQuery, body})
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/555000111":
			_, _ = w.Write([]byte(`{"id":"555000111","name":"Sahil catalog"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/555000111/items_batch":
			f.calls = append(f.calls, graphCall{r.Method, r.URL.Path, r.URL.RawQuery, body})
			_, _ = w.Write([]byte(`{"handles":["AcxH1"]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

// runWhatsAppJobs delivers queued WhatsApp messages (the worker's job).
func (e *env) runWhatsAppJobs() int {
	e.t.Helper()
	rows, err := e.owner.Query(context.Background(), `SELECT id, args FROM river_job WHERE kind = 'notify.whatsapp' AND state = 'available' ORDER BY id`)
	require.NoError(e.t, err)
	type job struct {
		id   int64
		args notify.WhatsAppArgs
	}
	var jobs []job
	for rows.Next() {
		var j job
		var raw []byte
		require.NoError(e.t, rows.Scan(&j.id, &raw))
		require.NoError(e.t, json.Unmarshal(raw, &j.args))
		jobs = append(jobs, j)
	}
	rows.Close()
	w := &notify.WhatsAppWorker{Notify: e.svc.Notify}
	for _, j := range jobs {
		require.NoError(e.t, w.Work(context.Background(), &river.Job[notify.WhatsAppArgs]{JobRow: &rivertype.JobRow{ID: j.id}, Args: j.args}))
		_, err := e.owner.Exec(context.Background(), `UPDATE river_job SET state = 'completed', finalized_at = now() WHERE id = $1`, j.id)
		require.NoError(e.t, err)
	}
	return len(jobs)
}

func TestWhatsAppNotifications(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	f, srv := newFakeGraph(t)
	e.svc.Notify.SetGraphBase(srv.URL)
	owner := plain(e.ownerID)

	// Connecting checks the number with Meta.
	status, wa := e.do(owner, http.MethodGet, e.store("/whatsapp"), nil)
	require.Equal(t, http.StatusOK, status, "%v", wa)
	assert.Equal(t, "disconnected", wa["status"])
	status, out := e.do(owner, http.MethodPut, e.store("/whatsapp"), map[string]any{"phone_number_id": "1100223344", "waba_id": "9988776655",
		"access_token": "EAAG-bad", "app_secret": "s3cret", "version": 0})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, wa = e.do(owner, http.MethodPut, e.store("/whatsapp"), map[string]any{"phone_number_id": "1100223344", "waba_id": "9988776655",
		"access_token": "EAAG-good", "app_secret": "s3cret", "version": 0})
	require.Equal(t, http.StatusOK, status, "%v", wa)
	assert.Equal(t, "connected", wa["status"])
	assert.Equal(t, "+974 5000 0000", wa["display_phone"])
	assert.Equal(t, true, wa["has_token"])
	assert.NotContains(t, wa, "access_token", "secrets never come back")
	var creds []byte
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT credentials FROM whatsapp_settings WHERE store_id = $1`, e.storeID).Scan(&creds))
	assert.NotContains(t, string(creds), "EAAG-good", "encrypted at rest")

	// Templates go to Meta in English and Arabic, then sync as approved.
	status, wa = e.do(owner, http.MethodPost, e.store("/whatsapp/templates/submit"), nil)
	require.Equal(t, http.StatusOK, status, "%v", wa)
	assert.Len(t, f.templates, 40)
	status, _ = e.do(owner, http.MethodPost, e.store("/whatsapp/templates/submit"), nil)
	require.Equal(t, http.StatusOK, status, "pending ones aren't sent again")
	assert.Len(t, f.templates, 40)
	status, wa = e.do(owner, http.MethodPost, e.store("/whatsapp/templates/sync"), nil)
	require.Equal(t, http.StatusOK, status, "%v", wa)
	first := wa["templates"].([]any)[0].(map[string]any)
	assert.Equal(t, "APPROVED", first["status"].(map[string]any)["ar"])
	var submitted map[string]any
	for _, tpl := range f.templates {
		if tpl["name"] == "sooquna_order_confirmation_v1" && tpl["language"] == "ar" {
			submitted = tpl
		}
	}
	require.NotNil(t, submitted)
	assert.Contains(t, submitted["components"].([]any)[0].(map[string]any)["text"], "شكراً لطلبك")

	// An order with a phone gets its confirmation on WhatsApp.
	variant := e.storeWithStock()
	e.codOrder(variant, 1) // +97455123456, COD
	e.drainEvents()
	sent := e.runWhatsAppJobs()
	assert.Equal(t, 1, sent)
	require.Len(t, f.sent, 1)
	msg := f.sent[0]
	assert.Equal(t, "97455123456", msg["to"])
	tpl := msg["template"].(map[string]any)
	// COD confirmation is on by default: the customer is asked to confirm instead.
	assert.Equal(t, "sooquna_cod_confirmation_v2", tpl["name"], "the version with tap buttons, once approved")
	comps := tpl["components"].([]any)
	assert.Equal(t, "QAR 65.00", comps[0].(map[string]any)["parameters"].([]any)[2].(map[string]any)["text"], "the total")
	require.Len(t, comps, 4, "the body and three quick replies")
	assert.Equal(t, "quick_reply", comps[1].(map[string]any)["sub_type"])
	assert.Contains(t, comps[1].(map[string]any)["parameters"].([]any)[0].(map[string]any)["payload"], "cod_confirmation:confirm:")

	// Delivery updates arrive signed.
	var wamid string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT provider_id FROM messages WHERE channel = 'whatsapp' AND store_id = $1 LIMIT 1`, e.storeID).Scan(&wamid))
	hook := `{"object":"whatsapp_business_account","entry":[{"changes":[{"value":{"statuses":[{"id":"` + wamid + `","status":"read"}]}}]}]}`
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte(hook))
	hooks := e.hookRouter()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/whatsapp/"+e.storeID.String(), strings.NewReader(hook))
	req.Header.Set("X-Hub-Signature-256", "sha256=bad")
	rec := httptest.NewRecorder()
	hooks.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/whatsapp/"+e.storeID.String(), strings.NewReader(hook))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec = httptest.NewRecorder()
	hooks.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var st string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status::text FROM messages WHERE provider_id = $1`, wamid).Scan(&st))
	assert.Equal(t, "read", st)
	var verify string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT verify_token FROM whatsapp_settings WHERE store_id = $1`, e.storeID).Scan(&verify))
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hooks/whatsapp/"+e.storeID.String()+"?hub.mode=subscribe&hub.verify_token="+verify+"&hub.challenge=42", nil)
	rec = httptest.NewRecorder()
	hooks.ServeHTTP(rec, req)
	assert.Equal(t, "42", rec.Body.String())

	// Turning order updates off stops them; disconnecting forgets the token.
	e.setFeature("order_notifications", ptrBool(false), nil)
	e.setFeature("cod_confirmation", ptrBool(false), nil)
	e.codOrder(variant, 1)
	e.drainEvents()
	assert.Equal(t, 0, e.runWhatsAppJobs())
	status, _ = e.do(owner, http.MethodDelete, e.store("/whatsapp"), nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, wa = e.do(owner, http.MethodGet, e.store("/whatsapp"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, wa["has_token"])
}

// hookRouter is the API host's webhook routes.
func (e *env) hookRouter() http.Handler {
	r := chi.NewRouter()
	e.svc.Notify.WhatsAppWebhookRoutes(r)
	return r
}

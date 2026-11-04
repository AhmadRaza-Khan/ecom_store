package adminapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/store"
)

type fakeMailer struct {
	mu   sync.Mutex
	sent []mailer.Message
}

func (f *fakeMailer) Send(_ context.Context, m mailer.Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return "prov-" + uuid.NewString(), nil
}

// provision runs the store.provision job (twice: it must be idempotent).
func (e *env) provision(id uuid.UUID) {
	e.t.Helper()
	w := &store.ProvisionWorker{Store: e.svc.Stores}
	for range 2 {
		require.NoError(e.t, w.Work(context.Background(), &river.Job[store.ProvisionArgs]{
			JobRow: &rivertype.JobRow{Attempt: 1}, Args: store.ProvisionArgs{Store: jobs.Store{ID: id}}}))
	}
}

// deliver runs every queued notify.send job through a fake mailer.
func (e *env) deliver() *fakeMailer {
	e.t.Helper()
	ctx := context.Background()
	rows, err := e.owner.Query(ctx, `SELECT args FROM river_job WHERE kind = 'notify.send' ORDER BY id`)
	require.NoError(e.t, err)
	var args []notify.SendArgs
	for rows.Next() {
		var raw []byte
		require.NoError(e.t, rows.Scan(&raw))
		var a notify.SendArgs
		require.NoError(e.t, json.Unmarshal(raw, &a))
		args = append(args, a)
	}
	require.NoError(e.t, rows.Err())
	m := &fakeMailer{}
	w := &notify.SendWorker{Notify: e.svc.Notify, Mailer: m, Provider: "test"}
	for _, a := range args {
		require.NoError(e.t, w.Work(ctx, &river.Job[notify.SendArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: a}))
	}
	return m
}

func (e *env) notifyLink(typ string) string {
	var link string
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT args->>'link' FROM river_job
		WHERE kind = 'notify.send' AND args->>'type' = $1 ORDER BY id DESC LIMIT 1`, typ).Scan(&link))
	return link
}

func storeURL(id any, path string) string { return "/admin/v1/stores/" + id.(string) + path }

func TestMerchantStoreCreation(t *testing.T) {
	e := newEnv(t)
	m := e.user("merchant@example.com", true)

	status, out := e.do(plain(m), http.MethodPost, "/admin/v1/onboarding/profile", map[string]any{
		"type": "merchant", "name": "Mariam", "country": "QA", "phone": "+97450000000",
		"merchant":    map[string]any{"selling_now": false, "industry": "fashion"},
		"attribution": map[string]any{"utm": map[string]string{"utm_source": "ads"}, "landing_url": "https://sooquna.test/"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "create_store", out["next"])

	status, out = e.do(plain(m), http.MethodPost, "/admin/v1/stores", map[string]any{"name": "Desert Rose", "country": "QA"})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	sid := out["store_id"].(string)
	handle := out["handle"].(string)
	assert.Equal(t, "desert-rose", handle, "the address comes from the name when it's free")

	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/provisioning"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, false, out["finished"])

	e.provision(uuid.MustParse(sid))
	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/provisioning"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, out["finished"])

	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/summary"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "trial", out["status"])
	assert.Equal(t, "QAR", out["currency"])
	assert.Equal(t, "https://"+handle+".sooquna.test", out["storefront_url"])
	assert.Equal(t, "Desert Rose", out["name"])
	assert.Equal(t, "trialing", out["subscription"].(map[string]any)["status"])

	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/setup-guide"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["items"], 8)
	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/launch"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, out["ready"])
	assert.Contains(t, out["blockers"], "plan_required")

	status, out = e.do(plain(m), http.MethodGet, "/admin/v1/me/stores", nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, out["stores"], 1)
	assert.Equal(t, "owner", out["stores"].([]any)[0].(map[string]any)["role"])

	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/billing/subscription"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Welcome email: queued once (provisioning ran twice), delivered with the store's name.
	mail := e.deliver()
	require.Len(t, mail.sent, 1)
	assert.Contains(t, mail.sent[0].Subject, "Desert Rose")
	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/messages"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	msgs := out["data"].([]any)
	require.Len(t, msgs, 1)
	assert.Equal(t, "sent", msgs[0].(map[string]any)["status"])

	// Strangers can't see it.
	other := e.user("other@example.com", true)
	status, _ = e.do(plain(other), http.MethodGet, storeURL(sid, "/summary"), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

func TestPublicPlans(t *testing.T) {
	e := newEnv(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/public/v1/plans", nil)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var out struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	// The plans on sale, in Qatari riyals (Enterprise is by quote, not a plan).
	var sale []string
	for _, p := range out.Data {
		assert.Equal(t, "QAR", p["currency"], "%v", p["key"])
		sale = append(sale, fmt.Sprintf("%s %v", p["key"], p["price_minor"]))
	}
	assert.Equal(t, []string{"basic 6500", "grow 17000", "advanced 95000"}, sale)
}

func TestPartnerDevStoreTransfer(t *testing.T) {
	e := newEnv(t)
	p := e.user("dev@agency.example", true)
	status, out := e.do(plain(p), http.MethodPost, "/admin/v1/onboarding/profile", map[string]any{
		"type": "partner", "name": "Dana", "country": "QA",
		"partner": map[string]any{"company": "Agency", "website": "https://agency.example", "services": []string{"store_setup"}}})
	assert.Equal(t, "agreement_required", out["code"], "status %d", status)
	status, out = e.do(plain(p), http.MethodPost, "/admin/v1/onboarding/profile", map[string]any{
		"type": "partner", "name": "Dana", "country": "QA",
		"partner": map[string]any{"company": "Agency", "services": []string{"store_setup"}, "accept_agreement": true}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	org := out["org_id"].(string)

	status, out = e.do(plain(p), http.MethodPost, "/admin/v1/partners/"+org+"/development-stores", map[string]any{"name": "Client Shop", "country": "QA"})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	sid := out["store_id"].(string)
	e.provision(uuid.MustParse(sid))
	status, out = e.do(plain(p), http.MethodGet, storeURL(sid, "/summary"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, out["is_development"])
	assert.Equal(t, "active", out["status"])
	status, out = e.do(plain(p), http.MethodGet, storeURL(sid, "/launch"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, out["blockers"], "development_store")

	// Merchant orgs have no partner dashboard.
	mm := e.user("m2@example.com", true)
	_, _ = e.do(plain(mm), http.MethodPost, "/admin/v1/onboarding/profile", map[string]any{"type": "merchant", "name": "M", "country": "QA"})
	status, _ = e.do(plain(mm), http.MethodGet, "/admin/v1/partners/"+org+"/stores", nil)
	assert.Equal(t, http.StatusNotFound, status, "non-members can't probe organizations")

	status, out = e.do(stepped(p), http.MethodPost, storeURL(sid, "/transfers"), map[string]any{"email": "Client@Example.com", "keep_collaborator": true})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	link := e.notifyLink("transfer_request")
	token := link[strings.Index(link, "token=")+len("token="):]

	client := e.user("client@example.com", true)
	status, out = e.do(plain(mm), http.MethodPost, "/admin/v1/transfers/accept", map[string]any{"token": token})
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	status, out = e.do(plain(client), http.MethodPost, "/admin/v1/transfers/accept", map[string]any{"token": token})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = e.do(plain(client), http.MethodPost, "/admin/v1/transfers/accept", map[string]any{"token": token})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "single use")

	status, out = e.do(plain(client), http.MethodGet, storeURL(sid, "/summary"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, false, out["is_development"])
	assert.Equal(t, "trial", out["status"])
	assert.Equal(t, true, out["me"].(map[string]any)["owner"])
	assert.Equal(t, "trialing", out["subscription"].(map[string]any)["status"])
	status, out = e.do(plain(client), http.MethodGet, storeURL(sid, "/billing/subscription"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "basic", out["subscription"].(map[string]any)["plan"].(map[string]any)["key"], "the client's trial is of Basic")

	status, out = e.do(plain(p), http.MethodGet, storeURL(sid, "/me/permissions"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "collaborator", out["kind"], "partner kept collaborator access")
	assert.NotContains(t, out["permissions"], "billing.manage")

	var refs int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM partner_referrals WHERE store_id = $1`, sid).Scan(&refs))
	assert.Equal(t, 1, refs)
	status, out = e.do(plain(p), http.MethodGet, "/admin/v1/partners/"+org+"/transfers", nil)
	require.Equal(t, http.StatusOK, status)
	tr := out["transfers"].([]any)[0].(map[string]any)
	assert.Equal(t, "accepted", tr["status"])
	assert.NotContains(t, tr, "token_hash")
}

func TestCollaboratorRequest(t *testing.T) {
	e := newEnv(t)
	p := e.user("dev@agency.example", true)
	_, out := e.do(plain(p), http.MethodPost, "/admin/v1/onboarding/profile", map[string]any{
		"type": "partner", "name": "Dana", "country": "QA", "partner": map[string]any{"company": "Agency", "accept_agreement": true}})
	org := out["org_id"].(string)

	status, out := e.do(plain(p), http.MethodPost, "/admin/v1/partners/"+org+"/collaborator-requests",
		map[string]any{"store_domain": "shop", "permissions": []string{"products.view", "billing.manage"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "collaborators may never hold billing: %v", out)
	status, out = e.do(plain(p), http.MethodPost, "/admin/v1/partners/"+org+"/collaborator-requests",
		map[string]any{"store_domain": "https://shop/", "permissions": []string{"products.view", "products.edit"}, "message": "Theme work"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	reqID := out["id"].(string)
	status, _ = e.do(plain(p), http.MethodPost, "/admin/v1/partners/"+org+"/collaborator-requests",
		map[string]any{"store_domain": "shop", "permissions": []string{"products.view"}})
	assert.Equal(t, http.StatusConflict, status)

	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/notifications"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["data"], "owner is told in-app")

	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/collaborator-requests"), nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, out["requests"], 1)
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/collaborator-requests/"+reqID+"/approve"), nil)
	assert.Equal(t, http.StatusForbidden, status, "staff.manage needs step-up")
	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/collaborator-requests/"+reqID+"/approve"), nil)
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	assert.Equal(t, 1, e.auditCount("collaborator.request_approved"))

	status, out = e.do(plain(p), http.MethodGet, e.store("/me/permissions"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "collaborator", out["kind"])
	assert.ElementsMatch(t, []any{"products.view", "products.edit"}, out["permissions"])
}

func TestEventStream(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(e.router)
	t.Cleanup(srv.Close)
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/events/ticket"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	ticket := out["ticket"].(string)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	open := func(tk string) *http.Response {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+e.store("/events/stream?ticket="+tk), nil)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		return res
	}
	res := open(ticket)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "text/event-stream", res.Header.Get("Content-Type"))
	again := open(ticket)
	again.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, again.StatusCode, "tickets are single use")

	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = events.Publish(context.Background(), e.rc, e.storeID, "notification.created", map[string]string{"id": "n1"})
	}()
	sc := bufio.NewScanner(res.Body)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if strings.HasPrefix(sc.Text(), "data: {\"id\"") {
			break
		}
	}
	assert.Contains(t, lines, "event: notification.created")
}

func TestSavedViews(t *testing.T) {
	e := newEnv(t)
	staff := e.addStaff("alice@example.com", map[string]any{"role_key": "support"})
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/views"),
		map[string]any{"resource": "orders", "name": "Unpaid", "filters": map[string]any{"financial_status": "pending"}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	id := out["id"].(string)

	status, out = e.do(plain(staff), http.MethodGet, e.store("/views?resource=orders"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, out["views"], "private views are private")

	status, out = e.do(plain(e.ownerID), http.MethodPatch, e.store("/views/"+id),
		map[string]any{"name": "Unpaid", "is_shared": true, "filters": map[string]any{}, "version": 1})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = e.do(plain(e.ownerID), http.MethodPatch, e.store("/views/"+id), map[string]any{"name": "X", "version": 1})
	assert.Equal(t, http.StatusConflict, status, "stale version")

	status, out = e.do(plain(staff), http.MethodGet, e.store("/views?resource=orders"), nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, out["views"], 1)
	status, _ = e.do(plain(staff), http.MethodPatch, e.store("/views/"+id), map[string]any{"name": "Mine", "version": 2})
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = e.do(plain(staff), http.MethodDelete, e.store("/views/"+id), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

// newMerchantStore runs onboarding + creation + provisioning; returns owner and store id.
func (e *env) newMerchantStore(email, name string) (uuid.UUID, string) {
	e.t.Helper()
	m := e.user(email, true)
	status, out := e.do(plain(m), http.MethodPost, "/admin/v1/stores", map[string]any{"name": name, "country": "QA"})
	require.Equal(e.t, http.StatusAccepted, status, "%v", out)
	sid := out["store_id"].(string)
	e.provision(uuid.MustParse(sid))
	return m, sid
}

func (e *env) messageCount(storeID, typ string) int {
	var n int
	require.NoError(e.t, e.owner.QueryRow(context.Background(),
		`SELECT count(*) FROM messages WHERE store_id = $1 AND type = $2`, storeID, typ).Scan(&n))
	return n
}

func TestTrialReminders(t *testing.T) {
	e := newEnv(t)
	_, sid := e.newMerchantStore("m@example.com", "Trial Shop")
	w := &billing.TrialRemindersWorker{Billing: e.svc.Billing}
	run := func(endsIn string) {
		_, err := e.owner.Exec(context.Background(), `UPDATE subscriptions SET trial_ends_at = now() + $2::interval WHERE store_id = $1`, sid, endsIn)
		require.NoError(t, err)
		require.NoError(t, w.Work(context.Background(), &river.Job[billing.TrialRemindersArgs]{JobRow: &rivertype.JobRow{Attempt: 1}}))
	}
	run("10 days")
	assert.Equal(t, 0, e.messageCount(sid, "trial_ending"))
	run("2 days")
	run("2 days") // re-run: no duplicate
	assert.Equal(t, 1, e.messageCount(sid, "trial_ending"))
	run("12 hours")
	assert.Equal(t, 2, e.messageCount(sid, "trial_ending"), "the 1-day reminder is a separate email")
	run("-1 hour")
	run("-1 hour")
	assert.Equal(t, 1, e.messageCount(sid, "trial_ended"))
}

func TestBounceWebhookSuppresses(t *testing.T) {
	e := newEnv(t)
	_, sid := e.newMerchantStore("m@example.com", "Bounce Shop")
	e.deliver()
	var providerID string
	require.NoError(t, e.owner.QueryRow(context.Background(),
		`SELECT provider_id FROM messages WHERE store_id = $1 AND type = 'store_welcome'`, sid).Scan(&providerID))

	r := chi.NewRouter()
	(&notify.WebhookHandler{Notify: e.svc.Notify, Token: "s3cret", Log: slog.Default()}).Routes(r)
	post := func(token, body string) int {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/smtp2go/"+token, strings.NewReader(body)))
		return rec.Code
	}
	assert.Equal(t, http.StatusNotFound, post("wrong", `{}`))
	assert.Equal(t, http.StatusOK, post("s3cret", `[{"event":"bounce","bounce":"hard","email_id":"`+providerID+`","rcpt":"m@example.com"}]`))

	var status string
	var suppressed int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM messages WHERE provider_id = $1`, providerID).Scan(&status))
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM suppressions WHERE address = 'm@example.com' AND store_id = $1`, sid).Scan(&suppressed))
	assert.Equal(t, "bounced", status)
	assert.Equal(t, 1, suppressed)

	// Later emails to the address are not sent.
	_, err := e.owner.Exec(context.Background(), `UPDATE subscriptions SET trial_ends_at = now() + interval '2 days' WHERE store_id = $1`, sid)
	require.NoError(t, err)
	require.NoError(t, (&billing.TrialRemindersWorker{Billing: e.svc.Billing}).Work(context.Background(),
		&river.Job[billing.TrialRemindersArgs]{JobRow: &rivertype.JobRow{Attempt: 1}}))
	mail := e.deliver()
	assert.Empty(t, mail.sent)
	require.NoError(t, e.owner.QueryRow(context.Background(),
		`SELECT status FROM messages WHERE store_id = $1 AND type = 'trial_ending'`, sid).Scan(&status))
	assert.Equal(t, "suppressed", status)
}

// The 3-trial cap holds even while earlier stores are still provisioning.
func TestTrialCapCountsProvisioningStores(t *testing.T) {
	e := newEnv(t)
	m := e.user("cap@example.com", true)
	handles := map[string]bool{}
	for i := range 4 {
		// The same name every time: the first store gets "same-name", the
		// rest a random address instead of an error.
		status, out := e.do(plain(m), http.MethodPost, "/admin/v1/stores",
			map[string]any{"name": "Same Name", "country": "QA", "currency": "QAR", "locales": []string{"ar", "en"}, "color": "#1c1917"})
		if i < 3 {
			require.Equal(t, http.StatusAccepted, status, "%v", out)
			h := out["handle"].(string)
			assert.False(t, handles[h])
			if i == 0 {
				assert.Equal(t, "same-name", h)
				// Arabic listed first still makes English the primary storefront language.
				var primary string
				var enabled []string
				require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT primary_locale, enabled_locales FROM stores WHERE handle = $1`, h).Scan(&primary, &enabled))
				assert.Equal(t, "en", primary)
				assert.Equal(t, []string{"en", "ar"}, enabled)
			} else {
				assert.Regexp(t, `^[a-z][a-z2-9]{7}$`, h, "taken address: random fallback")
			}
			handles[h] = true
			continue
		}
		assert.Equal(t, http.StatusForbidden, status)
		assert.Equal(t, "trial_limit", out["code"])
	}
}

// Empty lists are [] in JSON, never null (the admin UI reads .length).
func TestEmptyListsAreArrays(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/staff", "/staff/invitations", "/roles", "/collaborator-requests", "/notifications", "/messages", "/views?resource=orders", "/jobs", "/files", "/audit-events"} {
		status, out := e.do(plain(e.ownerID), http.MethodGet, e.store(path), nil)
		require.Equal(t, http.StatusOK, status, "%s %v", path, out)
		for k, v := range out {
			assert.NotNil(t, v, "%s: %q is null", path, k)
		}
	}
}

// Every setup-guide step and launch check is backed by its module: none shows
// "coming soon" and launch never waits on a check nobody registered.
func TestSetupGuideChecks(t *testing.T) {
	e := newEnv(t)
	m := e.user("guide@example.com", true)
	status, out := e.do(plain(m), http.MethodPost, "/admin/v1/stores", map[string]any{"name": "Guide Store", "country": "QA"})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	sid := out["store_id"].(string)
	e.provision(uuid.MustParse(sid))

	guide := func() map[string]string {
		status, out := e.do(plain(m), http.MethodGet, storeURL(sid, "/setup-guide"), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		st := map[string]string{}
		for _, it := range out["items"].([]any) {
			i := it.(map[string]any)
			st[i["key"].(string)] = i["status"].(string)
		}
		return st
	}
	st := guide()
	for k, v := range st {
		assert.NotEqual(t, "coming_soon", v, "%s has no completion check", k)
	}
	for _, k := range []string{"customize_theme", "add_domain", "review_policies", "test_order"} {
		assert.Equal(t, "todo", st[k], "%s on a new store", k)
	}

	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/launch"), nil)
	require.Equal(t, http.StatusOK, status)
	for _, b := range out["blockers"].([]any) {
		assert.NotContains(t, b.(string), "_unavailable")
		assert.NotEqual(t, "policies", b, "the default policies have text")
	}

	// Saving a policy is reviewing it.
	status, out = e.do(plain(m), http.MethodGet, storeURL(sid, "/policies"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	var refund map[string]any
	for _, p := range out["data"].([]any) {
		if p.(map[string]any)["kind"] == "refund" {
			refund = p.(map[string]any)
		}
	}
	require.NotNil(t, refund, "%v", out)
	status, out = e.do(plain(m), http.MethodPut, storeURL(sid, "/policies/refund"), map[string]any{
		"version": refund["version"], "title": refund["title"], "body_html": "<p>Returns within 14 days.</p>"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "done", guide()["review_policies"])
}

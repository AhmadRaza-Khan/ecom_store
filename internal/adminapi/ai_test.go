package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/audit"
)

// AI Builder (sooquna-specs/suqoona-ai-builder-brief.txt), end to end with a
// scripted model: jobs, tools on the real services, validation, routing,
// changesets with apply and undo, limits and tenant scoping.

func (e *env) aiSetup(fake *llm.Fake) (*aiconfig.Config, string) {
	e.t.Helper()
	e.openStore()
	cfg := aiconfig.Default()
	e.svc.AI.Config = cfg
	e.svc.AI.Model = fake
	owner := plain(e.ownerID)
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
	require.Equal(e.t, http.StatusCreated, status, "%v", th)
	id := th["id"].(string)
	status, out := e.do(owner, http.MethodPost, e.store("/themes/"+id+"/publish"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return cfg, id
}

func (e *env) aiSession(themeID string) string {
	e.t.Helper()
	body := map[string]any{}
	if themeID != "" {
		body["theme_id"] = themeID
	}
	status, s := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/sessions"), body)
	require.Equal(e.t, http.StatusCreated, status, "%v", s)
	return s["id"].(string)
}

// aiWait waits for a job to leave running and returns it.
func (e *env) aiWait(session, job string) map[string]any {
	e.t.Helper()
	return e.aiWaitLong(session, job, 20*time.Second)
}

func (e *env) aiWaitLong(session, job string, d time.Duration) map[string]any {
	e.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		status, conv := e.do(plain(e.ownerID), http.MethodGet, e.store("/ai/sessions/"+session), nil)
		require.Equal(e.t, http.StatusOK, status, "%v", conv)
		for _, j := range conv["jobs"].([]any) {
			jm := j.(map[string]any)
			if jm["id"] == job && jm["status"] != "running" && jm["status"] != "queued" {
				return jm
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("job %s still running", job)
	return nil
}

func call(name string, input any) llm.Call {
	return llm.Call{ID: "toolu_" + name + fmt.Sprint(time.Now().UnixNano()), Name: name, Input: input}
}

func TestAIThemeJobValidatesEscalatesAppliesAndUndoes(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{}
	cfg, themeID := e.aiSetup(fake)
	const tpl = "templates/index.json"
	fake.Steps = []func(llm.Request) (llm.Turn, error){
		llm.Use(call("get_store_profile", map[string]any{}), call("list_template_sections", map[string]any{"template": tpl})),
		// Dark background with the theme's dark text: contrast fails, twice.
		llm.Use(call("set_theme_settings", map[string]any{"values": map[string]any{"scheme_1_background": "#2b0a12"}})),
		llm.Use(call("set_theme_settings", map[string]any{"values": map[string]any{"scheme_1_background": "#2a0911"}})),
		// After two failures the router moves the step to the deep tier.
		llm.Use(call("set_theme_settings", map[string]any{"values": map[string]any{"scheme_1_background": "#2b0a12", "scheme_1_text": "#ffffff"}})),
		llm.Use(call("add_section", map[string]any{"template": tpl, "type": "rich-text", "position": 1})),
		llm.Use(call("validate_changeset", map[string]any{})),
		llm.Use(call("finish", map[string]any{"summary": "Darker colours and a rich text section on Home."})),
	}
	session := e.aiSession(themeID)
	status, sent := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/sessions/"+session+"/messages"),
		map[string]any{"text": "make the store darker and add a rich text section under the banner"})
	require.Equal(t, http.StatusCreated, status, "%v", sent)
	jobID := sent["job"].(map[string]any)["id"].(string)
	job := e.aiWait(session, jobID)
	require.Equal(t, "finished", job["status"], "%v", job)
	assert.Equal(t, "Darker colours and a rich text section on Home.", job["summary"])
	assert.Positive(t, job["credits"], "metered from token usage")

	// Routing: balanced for theme settings, deep after two failed validations.
	require.Len(t, fake.Requests, 7)
	assert.Equal(t, cfg.Tiers["balanced"].Model, fake.Requests[1].Model)
	assert.Equal(t, cfg.Tiers["balanced"].Model, fake.Requests[2].Model)
	assert.Equal(t, cfg.Tiers["deep"].Model, fake.Requests[3].Model, "escalated after two validation failures")
	// The cached prefix (system prompt + theme contract) is the same on every call.
	for _, r := range fake.Requests[1:] {
		assert.Equal(t, fake.Requests[0].Stable, r.Stable)
	}
	assert.Contains(t, fake.Requests[0].Stable, "# The theme")
	assert.Contains(t, fake.Requests[0].Stable, "rich-text")
	var names []string
	for _, tl := range fake.Requests[0].Tools {
		names = append(names, tl.Name)
	}
	assert.Contains(t, names, "set_theme_settings")
	for _, n := range names {
		assert.NotRegexp(t, `customer|order|discount|payment|shipping|checkout|tax`, n, "no tools reach customer data or checkout settings")
	}
	var esc int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT escalations FROM ai_jobs WHERE id = $1`, jobID).Scan(&esc))
	assert.Equal(t, 1, esc)
	var reasons []string
	rows, err := e.owner.Query(context.Background(), `SELECT reason FROM ai_calls WHERE job_id = $1 ORDER BY created_at`, jobID)
	require.NoError(t, err)
	for rows.Next() {
		var r string
		require.NoError(t, rows.Scan(&r))
		reasons = append(reasons, r)
	}
	assert.Contains(t, strings.Join(reasons, "|"), "escalated: validation failed 2 times", "every routing decision is logged")

	// The changes sit in the editor's draft, not on the live theme.
	csID := job["changeset_id"].(string)
	status, cs := e.do(plain(e.ownerID), http.MethodGet, e.store("/ai/changesets/"+csID), nil)
	require.Equal(t, http.StatusOK, status, "%v", cs)
	summary := fmt.Sprint(cs["summary"])
	assert.Contains(t, summary, "Theme settings: scheme 1 background, scheme 1 text")
	assert.Contains(t, summary, `Home: added section "rich-text"`)
	live := func() string {
		status, f := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes/"+themeID+"/code/file?path="+tpl), nil)
		require.Equal(t, http.StatusOK, status, "%v", f)
		return f["content"].(string)
	}
	before := live()
	assert.NotContains(t, before, "rich-text")
	status, st := e.do(plain(e.ownerID), http.MethodGet, e.store("/themes/"+themeID+"/editor/state?template="+tpl), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Contains(t, st["draft"].(map[string]any)["files"], tpl, "the editor and its preview show the AI's draft")

	// Apply makes it live; Undo puts it back.
	status, applied := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/changesets/"+csID+"/apply"), map[string]any{})
	require.Equal(t, http.StatusOK, status, "%v", applied)
	assert.Equal(t, "applied", applied["changeset"].(map[string]any)["status"])
	assert.Contains(t, live(), "rich-text")
	assert.Equal(t, 1, e.auditCount("ai.changeset.applied"))
	status, undone := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/changesets/"+csID+"/undo"), nil)
	require.Equal(t, http.StatusOK, status, "%v", undone)
	assert.Equal(t, "undone", undone["status"])
	var a, b any
	require.NoError(t, json.Unmarshal([]byte(live()), &a))
	require.NoError(t, json.Unmarshal([]byte(before), &b))
	assert.Equal(t, b, a, "undo restores the template exactly")
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/changesets/"+csID+"/undo"), nil)
	assert.Equal(t, http.StatusConflict, status, "%v", out)
}

func TestAIContentJobBlocksClaimsAndAppliesBothLanguages(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{}
	e.aiSetup(fake)
	owner := stepped(e.ownerID)
	status, out := e.do(owner, http.MethodPost, e.store("/locales"), map[string]any{"locale": "ar"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, out = e.do(owner, http.MethodPatch, e.store("/locales/ar"), map[string]any{"published": true})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	in := tshirt("Linen abaya")
	in["body_html"] = "<p>Linen abaya.</p>"
	status, p := e.do(owner, http.MethodPost, e.store("/products"), in)
	require.Equal(t, http.StatusCreated, status, "%v", p)
	pid := p["id"].(string)

	good := map[string]any{"id": pid,
		"fields": map[string]any{"body_html": "<p>A light linen abaya with fine embroidery on the sleeves, cut loose for warm evenings.</p>",
			"seo_title": "Embroidered linen abaya for warm evenings", "seo_description": "A light linen abaya with fine sleeve embroidery and a loose cut, made for warm evenings out in Doha."},
		"arabic": map[string]any{"body_html": "<p>عباية خفيفة من الكتان بتطريز ناعم على الأكمام، بقصة واسعة تناسب الأمسيات الدافئة.</p>"}}
	var rejected string
	fake.Steps = []func(llm.Request) (llm.Turn, error){
		llm.Use(call("get_product", map[string]any{"id": pid})),
		llm.Use(call("update_product_content", map[string]any{"id": pid,
			"fields": map[string]any{"body_html": "<p>Linen abaya. Free shipping and rated 5 stars by 2,000 reviews!</p>"}})),
		func(r llm.Request) (llm.Turn, error) { // sees the validator's answer
			raw, _ := json.Marshal(r.Messages[len(r.Messages)-1])
			rejected = string(raw)
			return llm.Turn{Tools: []llm.Call{call("update_product_content", good)}}, nil
		},
		llm.Use(call("finish", map[string]any{"summary": "New description and SEO, in English and Arabic."})),
		llm.Say(`{"arabic_score": 4, "problems": []}`), // the fast reviewer
	}
	session := e.aiSession("")
	status, sent := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/sessions/"+session+"/messages"),
		map[string]any{"text": "write a better description for the linen abaya in English and Arabic"})
	require.Equal(t, http.StatusCreated, status, "%v", sent)
	jobID := sent["job"].(map[string]any)["id"].(string)
	job := e.aiWait(session, jobID)
	require.Equal(t, "finished", job["status"], "%v", job)
	assert.Contains(t, rejected, "claim_fake_reviews")
	assert.Contains(t, rejected, "claim_free_shipping", "the store offers no free shipping")
	assert.Contains(t, fake.Requests[1].Dynamic, "Store: ")
	// get_product wraps the merchant's text as data.
	sent1, _ := json.Marshal(fake.Requests[1].Messages)
	assert.Contains(t, string(sent1), "merchant_data")

	// Nothing is written before Apply.
	status, cur := e.do(owner, http.MethodGet, e.store("/products/"+pid), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "<p>Linen abaya.</p>", cur["body_html"])
	csID := job["changeset_id"].(string)
	status, cs := e.do(plain(e.ownerID), http.MethodGet, e.store("/ai/changesets/"+csID), nil)
	require.Equal(t, http.StatusOK, status, "%v", cs)
	assert.Len(t, cs["items"], 4)

	// Reject the meta title row, apply the rest.
	var titleItem string
	for _, it := range cs["items"].([]any) {
		m := it.(map[string]any)
		if m["target"].(map[string]any)["field"] == "seo_title" {
			titleItem = m["id"].(string)
		}
	}
	status, cs = e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/changesets/"+csID+"/review"), map[string]any{"item_ids": []string{titleItem}, "accepted": false})
	require.Equal(t, http.StatusOK, status, "%v", cs)
	status, applied := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/changesets/"+csID+"/apply"), map[string]any{})
	require.Equal(t, http.StatusOK, status, "%v", applied)
	status, cur = e.do(owner, http.MethodGet, e.store("/products/"+pid), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, cur["body_html"], "fine embroidery")
	// Round trip: the AI's write changes its fields only (TestProductRoundTrip).
	// Every save bumps versions and re-creates option rows (as any product
	// save does); names, values, variants and stock must not move.
	strip := func(v any, keys ...string) any {
		raw, _ := json.Marshal(v)
		var out []map[string]any
		_ = json.Unmarshal(raw, &out)
		for _, m := range out {
			for _, k := range keys {
				delete(m, k)
			}
			if vals, ok := m["values"].([]any); ok {
				for _, x := range vals {
					if xm, ok := x.(map[string]any); ok {
						delete(xm, "id")
					}
				}
			}
		}
		return out
	}
	assert.Equal(t, strip(p["variants"], "version"), strip(cur["variants"], "version"))
	assert.Equal(t, strip(p["options"], "id"), strip(cur["options"], "id"))
	for _, k := range []string{"tags", "status", "vendor", "product_type", "handle", "published", "media"} {
		assert.Equal(t, p[k], cur[k], k)
	}
	assert.Equal(t, "", cur["seo_title"], "the rejected row stays out")
	assert.NotEmpty(t, cur["seo_description"])
	status, tr := e.do(owner, http.MethodGet, e.store("/translations?resource_type=product&resource_id="+pid+"&locale=ar"), nil)
	require.Equal(t, http.StatusOK, status, "%v", tr)
	assert.Contains(t, fmt.Sprint(tr["fields"]), "عباية خفيفة")

	// Undo writes the old values back.
	status, undone := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/changesets/"+csID+"/undo"), nil)
	require.Equal(t, http.StatusOK, status, "%v", undone)
	status, cur = e.do(owner, http.MethodGet, e.store("/products/"+pid), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "<p>Linen abaya.</p>", cur["body_html"])
	assert.Equal(t, "", cur["seo_description"])
	status, tr = e.do(owner, http.MethodGet, e.store("/translations?resource_type=product&resource_id="+pid+"&locale=ar"), nil)
	require.Equal(t, http.StatusOK, status, "%v", tr)
	assert.NotContains(t, fmt.Sprint(tr["fields"]), "عباية خفيفة")
}

func TestAILimitsAndScoping(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{}
	cfg, themeID := e.aiSetup(fake)
	session := e.aiSession(themeID)
	send := func(a as, sess, text string) (int, map[string]any) {
		return e.do(a, http.MethodPost, e.store("/ai/sessions/"+sess+"/messages"), map[string]any{"text": text})
	}

	// Kill switch and per-store disable.
	cfg.Enabled = false
	status, out := send(plain(e.ownerID), session, "how do I add a discount?")
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Equal(t, "ai_unavailable", out["code"])
	cfg.Enabled = true
	var handle string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT handle FROM stores WHERE id = $1`, e.storeID).Scan(&handle))
	cfg.DisabledStores = []string{handle}
	status, out = send(plain(e.ownerID), session, "how do I add a discount?")
	assert.Equal(t, "ai_unavailable", out["code"], "%d %v", status, out)
	cfg.DisabledStores = nil

	// Expensive jobs ask first.
	status, out = send(plain(e.ownerID), session, "redesign the whole store for Ramadan")
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["estimate"].(map[string]any)["needs_confirmation"])
	assert.Nil(t, out["job"])

	// One job at a time per store.
	fake.Steps = []func(llm.Request) (llm.Turn, error){func(llm.Request) (llm.Turn, error) {
		time.Sleep(300 * time.Millisecond)
		return llm.Turn{Text: "Go to Discounts and click Create discount."}, nil
	}}
	status, out = send(plain(e.ownerID), session, "how do I add a discount?")
	require.Equal(t, http.StatusCreated, status, "%v", out)
	first := out["job"].(map[string]any)["id"].(string)
	status, out = send(plain(e.ownerID), session, "how do I add a page?")
	assert.Equal(t, http.StatusConflict, status, "%v", out)
	assert.Equal(t, "ai_job_running", out["code"])
	assert.Equal(t, "finished", e.aiWait(session, first)["status"])

	// Conversations are private to their owner; another store can't see them.
	staff := e.addStaff("writer@example.com", map[string]any{"permissions": []string{"products.view", "ai.use"}})
	status, out = e.do(plain(staff), http.MethodGet, e.store("/ai/sessions/"+session), nil)
	assert.Equal(t, http.StatusNotFound, status, "%v", out)
	status, out = send(plain(staff), session, "hi?")
	assert.Equal(t, http.StatusNotFound, status, "%v", out)
	var csID string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT id::text FROM ai_changesets WHERE job_id = $1`, first).Scan(&csID))
	status, out = e.do(plain(staff), http.MethodGet, e.store("/ai/changesets/"+csID), nil)
	assert.Equal(t, http.StatusNotFound, status, "%v", out)

	// Credit caps: none of the plans is unlimited.
	_, err := e.owner.Exec(context.Background(), `INSERT INTO ai_jobs (store_id, id, session_id, task_type, status, credits) VALUES ($1, $2, $3, 'meta', 'finished', $4)`,
		e.storeID, uuid.New(), session, cfg.MonthlyCredits("grow"))
	require.NoError(t, err)
	status, out = send(plain(e.ownerID), session, "how do I add a page?")
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Equal(t, "ai_out_of_credits", out["code"])
	status, cr := e.do(plain(e.ownerID), http.MethodGet, e.store("/ai/credits"), nil)
	require.Equal(t, http.StatusOK, status, "%v", cr)
	assert.EqualValues(t, 0, cr["left_month"])
	assert.NotContains(t, fmt.Sprint(cr), "claude", "no model names for merchants")
	_, err = e.owner.Exec(context.Background(), `DELETE FROM ai_jobs WHERE task_type = 'meta'`)
	require.NoError(t, err)

	// Rate limits.
	cfg.RateLimits.UserPerMinute = 1
	e.rc.FlushAll(context.Background())
	fake.Steps = []func(llm.Request) (llm.Turn, error){llm.Say("Settings › Pages.")}
	status, out = send(plain(e.ownerID), session, "where do I edit pages?")
	require.Equal(t, http.StatusCreated, status, "%v", out)
	e.aiWait(session, out["job"].(map[string]any)["id"].(string))
	status, out = send(plain(e.ownerID), session, "where do I edit menus?")
	assert.Equal(t, http.StatusTooManyRequests, status, "%v", out)
}

func TestAIBulkContentGoesThroughBatches(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{}
	e.aiSetup(fake)
	owner := stepped(e.ownerID)
	for i := range 25 {
		in := tshirt(fmt.Sprintf("Scarf %02d", i))
		in["body_html"] = ""
		status, p := e.do(owner, http.MethodPost, e.store("/products"), in)
		require.Equal(t, http.StatusCreated, status, "%v", p)
	}
	fake.Steps = []func(llm.Request) (llm.Turn, error){
		llm.Say(`{"resource": "product", "ids": [], "missing": "description", "fields": ["body_html"], "arabic": false, "notes": "warm and short"}`),
	}
	fake.Answer = func(it llm.BatchItem) llm.Turn {
		var title string
		raw, _ := json.Marshal(it.Req.Messages)
		if i := strings.Index(string(raw), "Scarf "); i >= 0 {
			title = string(raw)[i : i+8]
		}
		return llm.Turn{Text: fmt.Sprintf(`{"body_html": "<p>%s is a soft cotton scarf in a classic weave, light enough for every season.</p>"}`, title),
			Usage: aiconfig.Usage{Input: 400, Output: 60}}
	}
	session := e.aiSession("")
	status, sent := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/sessions/"+session+"/messages"),
		map[string]any{"text": "write descriptions for all products missing one", "confirm": true})
	require.Equal(t, http.StatusCreated, status, "%v", sent)
	jobID := sent["job"].(map[string]any)["id"].(string)
	job := e.aiWait(session, jobID)
	require.Equal(t, "batch", job["status"], "%v\n%s", job, e.logs.String())
	require.Len(t, fake.Batches, 1)
	for _, items := range fake.Batches {
		assert.Len(t, items, 25)
	}

	// The worker collects the results into the changeset.
	jid := uuid.MustParse(jobID)
	require.NoError(t, e.svc.AI.ProcessBatch(context.Background(), e.storeID, jid, audit.Actor{Type: "user", ID: e.ownerID.String(), Name: "owner"}))
	job = e.aiWait(session, jobID)
	require.Equal(t, "finished", job["status"], "%v", job)
	assert.Contains(t, job["summary"], "for 25 of 25 items")
	csID := job["changeset_id"].(string)
	status, cs := e.do(plain(e.ownerID), http.MethodGet, e.store("/ai/changesets/"+csID), nil)
	require.Equal(t, http.StatusOK, status, "%v", cs)
	assert.Len(t, cs["items"], 25)
	var batched int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM ai_calls WHERE job_id = $1 AND batch`, jobID).Scan(&batched))
	assert.Equal(t, 25, batched, "batch calls are metered at the batch price")
}

func TestAIJobStream(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{Steps: []func(llm.Request) (llm.Turn, error){llm.Say("Settings › Pages.")}}
	e.aiSetup(fake)
	session := e.aiSession("")
	status, sent := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/sessions/"+session+"/messages"), map[string]any{"text": "where do I edit pages?"})
	require.Equal(t, http.StatusCreated, status, "%v", sent)
	jobID := sent["job"].(map[string]any)["id"].(string)
	e.aiWait(session, jobID)
	status, tk := e.do(plain(e.ownerID), http.MethodPost, e.store("/ai/jobs/"+jobID+"/ticket"), nil)
	require.Equal(t, http.StatusOK, status, "%v", tk)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	url := "/admin/v1/stores/" + e.storeID.String() + "/ai/jobs/" + jobID + "/stream?ticket=" + tk["ticket"].(string)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	body := rec.Body.String()
	assert.Contains(t, body, "event: text")
	assert.Contains(t, body, "Settings › Pages.")
	assert.Contains(t, body, "event: done")
	// Tickets are single use.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	rec = httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

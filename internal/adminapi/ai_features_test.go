package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/ai"
	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/s3test"
)

// AI features (specs-v2/54): drafts, the brand voice, translation, the
// assistant and image tools, with a scripted model.

// sayJSON answers with a JSON object (structured output).
func sayJSON(v any) func(llm.Request) (llm.Turn, error) {
	raw, _ := json.Marshal(v)
	return llm.Say(string(raw))
}

func lastText(r llm.Request) string {
	raw, _ := json.Marshal(r.Messages)
	return string(raw)
}

func TestAIDraftsFollowTheBrandAndNeverWrite(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{}
	e.aiSetup(fake)
	own := plain(e.ownerID)
	p := e.createProduct(tshirt("Linen Tee"))
	pid := p["id"].(string)

	status, b := e.do(own, http.MethodPut, e.store("/ai/brand"), map[string]any{"tone": "luxury", "about": "Handmade linen from Doha.",
		"glossary": []any{map[string]any{"term": "Sooq Linen", "ar": "سوق لينن"}}, "banned_words": []string{"cheap", " Cheap ", ""},
		"arabic": "native", "dialect": "gulf", "translation": "ai"})
	require.Equal(t, http.StatusOK, status, "%v", b)
	assert.Equal(t, []any{"cheap"}, b["banned_words"])
	status, out := e.do(own, http.MethodPut, e.store("/ai/brand"), map[string]any{"tone": "luxury", "arabic": "native", "dialect": "msa",
		"translation": "ai", "version": 0})
	assert.Equal(t, http.StatusConflict, status, "an old version: %v", out)

	fake.Steps = append(fake.Steps, sayJSON(map[string]any{"body_html": `<p>Soft <b>linen</b>.</p><script>alert(1)</script><p>Not cheap.</p>`}))
	status, d := e.do(own, http.MethodPost, e.store("/ai/generate"), map[string]any{"feature": "product_description", "resource_id": pid,
		"locale": "ar", "context": map[string]any{"title": "Linen Tee (unsaved title)"}})
	require.Equal(t, http.StatusOK, status, "%v", d)
	html := d["fields"].(map[string]any)["body_html"].(string)
	assert.NotContains(t, html, "<script")
	assert.Contains(t, html, "linen")
	assert.Contains(t, d["warnings"], "banned:cheap")
	assert.Greater(t, d["credits"].(float64), 0.0)
	req := fake.Requests[len(fake.Requests)-1]
	assert.Contains(t, req.Dynamic, "Tone: luxury")
	assert.Contains(t, req.Dynamic, "Sooq Linen")
	assert.Contains(t, req.Dynamic, "Gulf")
	assert.Contains(t, req.Dynamic, "Arabic")
	assert.Contains(t, lastText(req), "unsaved title", "the editor's current values are used")
	assert.Contains(t, lastText(req), "merchant_data", "store text goes as data")
	got, _ := e.getProduct(pid)
	assert.Equal(t, p["body_html"], got["body_html"], "a draft writes nothing")

	var n int
	var debug string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*), max(debug::text) FROM ai_requests WHERE store_id = $1
		AND feature = 'product_description'`, e.storeID).Scan(&n, &debug))
	assert.Equal(t, 1, n)
	assert.Contains(t, debug, "Linen")

	// Unknown features, wrong tone.
	status, _ = e.do(own, http.MethodPost, e.store("/ai/generate"), map[string]any{"feature": "nope"})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	status, _ = e.do(own, http.MethodPost, e.store("/ai/generate"), map[string]any{"feature": "product_seo", "tone": "angry"})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// A clerk without AI: the status says so and drafts are refused.
	clerk := e.addStaff("clerk@example.com", map[string]any{"permissions": []string{"orders.view"}})
	status, st := e.do(plain(clerk), http.MethodGet, e.store("/ai/status"), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, false, st["enabled"])
	assert.Equal(t, "no_permission", st["reason"])
	status, _ = e.do(plain(clerk), http.MethodPost, e.store("/ai/generate"), map[string]any{"feature": "product_seo"})
	assert.Equal(t, http.StatusForbidden, status)

	// Credits used up: a clear message, no call.
	_, err := e.owner.Exec(context.Background(), `UPDATE ai_requests SET credits = 1000000 WHERE store_id = $1`, e.storeID)
	require.NoError(t, err)
	calls := len(fake.Requests)
	status, out = e.do(own, http.MethodPost, e.store("/ai/generate"), map[string]any{"feature": "product_seo", "resource_id": pid})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, "ai_out_of_credits", out["code"], "%v", out)
	assert.Len(t, fake.Requests, calls)
}

func TestAIKillSwitchAndTranslation(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{}
	e.aiSetup(fake)
	own := plain(e.ownerID)
	p := e.createProduct(tshirt("Cotton Tee"))
	e.svc.Localize.SetTranslator(&ai.MT{AI: e.svc.AI}) // as app.Build does with an API key

	// Translation through the AI (the store chose it), with the glossary.
	status, out := e.do(own, http.MethodPut, e.store("/ai/brand"), map[string]any{"tone": "friendly", "arabic": "native", "dialect": "msa",
		"translation": "ai", "glossary": []any{map[string]any{"term": "Cotton Tee", "ar": "تيشيرت قطني"}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	translateStep := func(r llm.Request) (llm.Turn, error) {
		var msgs []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		require.NoError(t, json.Unmarshal([]byte(lastText(r)), &msgs))
		text := msgs[len(msgs)-1].Content[0].Text
		open := "kind=\"texts\">\n"
		start := strings.Index(text, open)
		end := strings.Index(text, "\n</merchant_data>")
		require.True(t, start >= 0 && end > start, text)
		var texts []string
		require.NoError(t, json.Unmarshal([]byte(text[start+len(open):end]), &texts))
		ar := make([]string, len(texts))
		for i := range texts {
			ar[i] = "ترجمة " + texts[i]
		}
		assert.Contains(t, r.Dynamic, "تيشيرت قطني")
		b, _ := json.Marshal(map[string]any{"translations": ar})
		return llm.Turn{Text: string(b), Usage: aiconfig.Usage{Input: 200, Output: 80}}, nil
	}
	fake.Steps = append(fake.Steps, translateStep, translateStep) // the plain texts, then the HTML
	status, tr := e.do(own, http.MethodPost, e.store("/translations/auto"), map[string]any{"resource_type": "product", "resource_id": p["id"], "locale": "ar"})
	require.Equal(t, http.StatusOK, status, "%v", tr)
	found := false
	for _, f := range tr["fields"].([]any) {
		fm := f.(map[string]any)
		if fm["key"] == "title" {
			assert.Equal(t, "ترجمة Cotton Tee", fm["value"])
			found = true
		}
	}
	assert.True(t, found, "%v", tr)

	// The ops console's switch turns AI off for the store.
	_, err := e.owner.Exec(context.Background(), `INSERT INTO feature_flags (key, enabled, rules) VALUES ('ai_off', false, $1)`,
		`{"stores": ["`+e.storeID.String()+`"]}`)
	require.NoError(t, err)
	e.svc.Controls.ResetCache()
	status, st := e.do(own, http.MethodGet, e.store("/ai/status"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, st["enabled"])
	assert.Equal(t, "turned_off", st["reason"])
	status, out = e.do(own, http.MethodPost, e.store("/ai/generate"), map[string]any{"feature": "product_seo", "resource_id": p["id"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, "ai_unavailable", out["code"])
}

func TestAIAssistantAnswersAndProposes(t *testing.T) {
	e := newEnv(t)
	fake := &llm.Fake{}
	e.aiSetup(fake)
	own := plain(e.ownerID)
	p := e.createProduct(tshirt("Summer Tee"))
	pid := p["id"].(string)

	fake.Steps = append(fake.Steps,
		llm.Use(llm.Call{Name: "search_help", Input: map[string]any{"query": "collections"}}),
		llm.Use(llm.Call{Name: "find_products", Input: map[string]any{"query": "Summer"}}),
		func(r llm.Request) (llm.Turn, error) {
			assert.Contains(t, lastText(r), pid, "the product search result reached the model")
			return llm.Use(llm.Call{Name: "propose_product_tags", Input: map[string]any{"product_ids": []string{pid}, "action": "add_tags",
				"tags": []string{"summer-sale"}}})(r)
		},
		llm.Say("I've proposed tagging Summer Tee with summer-sale. Confirm it in the panel."),
	)
	status, conv := e.do(own, http.MethodPost, e.store("/ai/assistant/ask"), map[string]any{"text": "How do collections work? Also tag Summer Tee for the sale.",
		"page": "/products"})
	require.Equal(t, http.StatusOK, status, "%v", conv)
	msgs := conv["messages"].([]any)
	require.Len(t, msgs, 2, "the question and the answer: %v", msgs)
	ans := msgs[1].(map[string]any)
	assert.Contains(t, ans["text"], "proposed")
	require.NotEmpty(t, ans["sources"])
	assert.Equal(t, "products/collections", ans["sources"].([]any)[0].(map[string]any)["slug"])
	actions := ans["actions"].([]any)
	require.Len(t, actions, 1)
	a := actions[0].(map[string]any)
	assert.Equal(t, "proposed", a["status"])
	assert.Equal(t, "/products/bulk", a["request"].(map[string]any)["path"])
	got, _ := e.getProduct(pid)
	assert.NotContains(t, got["tags"], "summer-sale", "nothing changes until the person confirms")
	var toolNames []string
	for _, tl := range fake.Requests[0].Tools {
		toolNames = append(toolNames, tl.Name)
	}
	assert.Contains(t, toolNames, "propose_discount")

	// The panel confirms: the normal API, as the person.
	req := a["request"].(map[string]any)
	status, out := e.do(own, req["method"].(string), e.store(req["path"].(string)), req["body"])
	require.Equal(t, http.StatusOK, status, "%v", out)
	got, _ = e.getProduct(pid)
	assert.Contains(t, got["tags"], "summer-sale")
	cid := conv["id"].(string)
	status, _ = e.do(own, http.MethodPost, e.store("/ai/assistant/conversations/"+cid+"/actions/"+a["id"].(string)), map[string]any{"status": "done",
		"link": "/products"})
	require.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(own, http.MethodPost, e.store("/ai/assistant/conversations/"+cid+"/actions/"+a["id"].(string)), map[string]any{"status": "dismissed"})
	assert.Equal(t, http.StatusConflict, status)

	// Customer-level reports stay out; a report over time works; the
	// conversation continues with its history.
	fake.Steps = append(fake.Steps,
		llm.Use(llm.Call{Name: "run_report", Input: map[string]any{"report": "sales_by_customer", "from": "2026-11-01", "to": "2026-11-30"}}),
		func(r llm.Request) (llm.Turn, error) {
			assert.Contains(t, lastText(r), "lists customers")
			assert.Contains(t, lastText(r), "How do collections work", "the earlier question is in the history")
			return llm.Use(llm.Call{Name: "run_report", Input: map[string]any{"report": "sales_over_time", "from": "2026-11-01", "to": "2026-11-30",
				"group_by": "week"}})(r)
		},
		func(r llm.Request) (llm.Turn, error) {
			assert.Contains(t, lastText(r), "net_sales")
			return llm.Say("No sales in November yet.")(r)
		},
	)
	status, conv = e.do(own, http.MethodPost, e.store("/ai/assistant/ask"), map[string]any{"conversation_id": cid, "text": "Sales this month?"})
	require.Equal(t, http.StatusOK, status, "%v", conv)
	msgs = conv["messages"].([]any)
	require.Len(t, msgs, 4)
	assert.Equal(t, "No sales in November yet.", msgs[3].(map[string]any)["text"])
	assert.Equal(t, "done", msgs[1].(map[string]any)["actions"].([]any)[0].(map[string]any)["status"])

	// Conversations are the person's own.
	other := e.addStaff("manager@example.com", map[string]any{"role_key": "store_manager"})
	status, _ = e.do(plain(other), http.MethodGet, e.store("/ai/assistant/conversations/"+cid), nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, list := e.do(plain(other), http.MethodGet, e.store("/ai/assistant/conversations"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, list["data"])
	status, _ = e.do(own, http.MethodDelete, e.store("/ai/assistant/conversations/"+cid), nil)
	assert.Equal(t, http.StatusNoContent, status)
}

func pngWithTransparency(t *testing.T, w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x > w/4 && x < 3*w/4 {
				img.Set(x, y, color.NRGBA{R: 200, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestAIImageTools(t *testing.T) {
	e := newEnv(t)
	e.aiSetup(&llm.Fake{})
	e.svc.Media.SetStorage(storage.New(s3test.New(t)))
	ctx := context.Background()
	own := plain(e.ownerID)

	removal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/remove" {
			http.NotFound(w, r)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "no file", http.StatusBadRequest)
			return
		}
		_, _ = io.Copy(io.Discard, f)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngWithTransparency(t, 40, 30))
	}))
	t.Cleanup(removal.Close)

	// A photo in the library.
	sc, err := e.svc.AI.Stores.ByID(ctx, e.storeID)
	require.NoError(t, err)
	eff, err := e.az.Effective(ctx, e.storeID, e.ownerID)
	require.NoError(t, err)
	actx := authz.WithEffective(tenancy.NewContext(ctx, sc), eff)
	var jpg bytes.Buffer
	src := image.NewRGBA(image.Rect(0, 0, 40, 30))
	require.NoError(t, jpeg.Encode(&jpg, src, nil))
	asset, err := e.svc.Media.ImportBytes(actx, "product_media", "tee.jpg", jpg.Bytes())
	require.NoError(t, err)

	// Without the removal service: only enlarging.
	status, st := e.do(own, http.MethodGet, e.store("/ai/status"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, map[string]any{"remove_background": false, "replace_background": false, "enlarge": true}, st["image_tools"])
	status, out := e.do(own, http.MethodPost, e.store("/ai/images/edits"), map[string]any{"asset_id": asset.ID, "operation": "remove_background"})
	assert.Equal(t, http.StatusServiceUnavailable, status, "%v", out)

	e.svc.AI.SetImageTools(removal.URL, removal.Client())
	status, out = e.do(own, http.MethodPost, e.store("/ai/images/edits"), map[string]any{"asset_id": asset.ID, "operation": "replace_background",
		"preset": "rainbow"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	for _, c := range []struct{ op, preset, ext string }{{"remove_background", "", "image/png"}, {"replace_background", "color:#8a1538", "image/jpeg"},
		{"replace_background", "soft", "image/jpeg"}, {"enlarge", "", "image/jpeg"}} {
		status, out = e.do(own, http.MethodPost, e.store("/ai/images/edits"), map[string]any{"asset_id": asset.ID, "operation": c.op, "preset": c.preset})
		require.Equal(t, http.StatusAccepted, status, "%v", out)
		id := uuid.MustParse(out["id"].(string))
		require.NoError(t, e.svc.AI.RunImageEdit(ctx, e.storeID, id))
		status, out = e.do(own, http.MethodGet, e.store("/ai/images/edits/"+id.String()), nil)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, "done", out["status"], "%s: %v", c.op, out)
		var ct string
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT content_type FROM assets WHERE id = $1`, out["result_asset_id"]).Scan(&ct))
		assert.Equal(t, c.ext, ct, c.op)
	}
	assert.Equal(t, 4, e.auditCount("ai.image_edit_started"))
}

package adminapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/inbox"
)

// connectWhatsApp connects the store's number against the fake Graph API
// with every template approved.
func (e *env) connectWhatsApp() *fakeGraph {
	e.t.Helper()
	f, srv := newFakeGraph(e.t)
	e.svc.Notify.SetGraphBase(srv.URL)
	owner := plain(e.ownerID)
	status, out := e.do(owner, http.MethodPut, e.store("/whatsapp"), map[string]any{"phone_number_id": "1100223344", "waba_id": "9988776655",
		"access_token": "EAAG-good", "app_secret": "s3cret", "version": 0})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/whatsapp/templates/submit"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/whatsapp/templates/sync"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return f
}

// whatsAppHook posts a signed webhook body; it returns the HTTP status.
func (e *env) whatsAppHook(body string) int {
	e.t.Helper()
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte(body))
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, "/hooks/whatsapp/"+e.storeID.String(), strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	e.hookRouter().ServeHTTP(rec, req)
	return rec.Code
}

func inboundHook(id, from, name, text string, at time.Time) string {
	return fmt.Sprintf(`{"object":"whatsapp_business_account","entry":[{"changes":[{"value":{"messaging_product":"whatsapp",
		"contacts":[{"wa_id":%q,"profile":{"name":%q}}],
		"messages":[{"id":%q,"from":%q,"timestamp":"%d","type":"text","text":{"body":%q}}]}}]}]}`, from, name, id, from, at.Unix(), text)
}

// runInboxJobs sends queued inbox messages (the worker's job).
func (e *env) runInboxJobs() int {
	e.t.Helper()
	rows, err := e.owner.Query(context.Background(), `SELECT id, args FROM river_job WHERE kind = 'inbox.send' AND state = 'available' ORDER BY id`)
	require.NoError(e.t, err)
	type job struct {
		id   int64
		args inbox.SendArgs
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
	w := &inbox.SendWorker{Inbox: e.svc.Inbox}
	for _, j := range jobs {
		err := w.Work(context.Background(), &river.Job[inbox.SendArgs]{JobRow: &rivertype.JobRow{ID: j.id}, Args: j.args})
		var cancel *river.JobCancelError
		if err != nil && !asCancel(err, &cancel) {
			require.NoError(e.t, err)
		}
		_, err = e.owner.Exec(context.Background(), `UPDATE river_job SET state = 'completed', finalized_at = now() WHERE id = $1`, j.id)
		require.NoError(e.t, err)
	}
	return len(jobs)
}

func asCancel(err error, target **river.JobCancelError) bool {
	c, ok := err.(*river.JobCancelError) //nolint:errorlint // river returns it unwrapped
	if ok {
		*target = c
	}
	return ok
}

func TestWhatsAppInbox(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	f := e.connectWhatsApp()
	owner := plain(e.ownerID)
	now := time.Now().UTC().Truncate(time.Second)
	e.svc.Inbox.SetClock(func() time.Time { return now })

	// Off by default: messages aren't kept and the inbox says so.
	require.Equal(t, http.StatusOK, e.whatsAppHook(inboundHook("wamid.in0", "97455501234", "Noor", "Hello?", now)))
	status, st := e.do(owner, http.MethodGet, e.store("/inbox/status"), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, false, st["enabled"])
	assert.Equal(t, true, st["connected"])
	status, list := e.do(owner, http.MethodGet, e.store("/inbox/conversations"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Empty(t, list["data"])

	// Turned on: a customer's message starts a conversation, linked to the
	// customer with that number, and Meta's retry doesn't duplicate it.
	e.setFeature("whatsapp_inbox", ptrBool(true), nil)
	status, cust := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Noor", "last_name": "Hassan", "phone": "+97455501234"})
	require.Equal(t, http.StatusCreated, status, "%v", cust)
	hook := inboundHook("wamid.in1", "97455501234", "Noor H", "Is the black abaya available in 54?", now)
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook))
	require.Equal(t, http.StatusOK, e.whatsAppHook(hook))
	status, list = e.do(owner, http.MethodGet, e.store("/inbox/conversations"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	data := list["data"].([]any)
	require.Len(t, data, 1)
	conv := data[0].(map[string]any)
	id := conv["id"].(string)
	assert.Equal(t, "+97455501234", conv["contact_phone"])
	assert.Equal(t, "Noor H", conv["contact_name"])
	assert.Equal(t, cust["id"], conv["customer_id"], "linked by phone")
	assert.Equal(t, "Noor Hassan", conv["customer_name"])
	assert.EqualValues(t, 1, conv["unread"], "the retry wasn't stored twice")
	assert.Equal(t, true, conv["session_open"])
	assert.Equal(t, "Is the black abaya available in 54?", conv["last_message_text"])
	assert.EqualValues(t, 1, list["counts"].(map[string]any)["unread"])

	// The sidebar: the customer and their orders.
	status, side := e.do(owner, http.MethodGet, e.store("/inbox/conversations/"+id+"/context"), nil)
	require.Equal(t, http.StatusOK, status, "%v", side)
	assert.Equal(t, "Noor Hassan", side["customer"].(map[string]any)["name"])
	assert.NotNil(t, side["orders"])

	// A reply goes out once, however often the browser sends it.
	reply := map[string]any{"client_id": "c-reply-0001", "text": "Yes! Size 54 is in stock."}
	status, m1 := e.do(owner, http.MethodPost, e.store("/inbox/conversations/"+id+"/messages"), reply)
	require.Equal(t, http.StatusCreated, status, "%v", m1)
	assert.Equal(t, "queued", m1["status"])
	status, m2 := e.do(owner, http.MethodPost, e.store("/inbox/conversations/"+id+"/messages"), reply)
	require.Equal(t, http.StatusCreated, status, "%v", m2)
	assert.Equal(t, m1["id"], m2["id"], "the same client id is the same message")
	before := len(f.sent)
	assert.Equal(t, 1, e.runInboxJobs())
	require.Len(t, f.sent, before+1)
	out := f.sent[len(f.sent)-1]
	assert.Equal(t, "97455501234", out["to"])
	assert.Equal(t, "text", out["type"])
	assert.Equal(t, "Yes! Size 54 is in stock.", out["text"].(map[string]any)["body"])
	status, msgs := e.do(owner, http.MethodGet, e.store("/inbox/conversations/"+id+"/messages"), nil)
	require.Equal(t, http.StatusOK, status, "%v", msgs)
	items := msgs["data"].([]any)
	require.Len(t, items, 2)
	sent := items[0].(map[string]any)
	assert.Equal(t, "out", sent["direction"])
	assert.Equal(t, "sent", sent["status"])
	assert.Equal(t, "in", items[1].(map[string]any)["direction"])
	var wamid string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT provider_message_id FROM conversation_messages WHERE id = $1`, sent["id"]).Scan(&wamid))
	require.NotEmpty(t, wamid)

	// Ticks: read, and a late "delivered" doesn't step back.
	status2 := func(s string) string {
		return `{"object":"whatsapp_business_account","entry":[{"changes":[{"value":{"statuses":[{"id":"` + wamid + `","status":"` + s + `"}]}}]}]}`
	}
	require.Equal(t, http.StatusOK, e.whatsAppHook(status2("read")))
	require.Equal(t, http.StatusOK, e.whatsAppHook(status2("delivered")))
	var tick string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM conversation_messages WHERE provider_message_id = $1`, wamid).Scan(&tick))
	assert.Equal(t, "read", tick)

	// A note stays inside the team.
	status, note := e.do(owner, http.MethodPost, e.store("/inbox/conversations/"+id+"/messages"), map[string]any{"client_id": "c-note-0001", "kind": "note", "text": "VIP, prefers delivery after 6pm"})
	require.Equal(t, http.StatusCreated, status, "%v", note)
	assert.Equal(t, "note", note["direction"])
	assert.Equal(t, 0, e.runInboxJobs())

	// Assign, label, close; the customer writing again reopens it.
	staff := e.addStaff("agent@example.com", map[string]any{"role_key": "support"})
	reader := e.addStaff("viewer@example.com", map[string]any{"permissions": []string{"inbox.view"}})
	status, agents := e.do(owner, http.MethodGet, e.store("/inbox/agents"), nil)
	require.Equal(t, http.StatusOK, status, "%v", agents)
	assert.Len(t, agents["data"], 2, "the owner and the support agent; the read-only member can't take conversations")
	status, upd := e.do(owner, http.MethodPatch, e.store("/inbox/conversations/"+id), map[string]any{"assigned_user_id": staff.String(), "labels": []string{"VIP", "size question", "vip"}, "status": "closed"})
	require.Equal(t, http.StatusOK, status, "%v", upd)
	assert.Equal(t, staff.String(), upd["assigned_user_id"])
	assert.Equal(t, []any{"vip", "size question"}, upd["labels"])
	assert.Equal(t, "closed", upd["status"])
	status, bad := e.do(owner, http.MethodPatch, e.store("/inbox/conversations/"+id), map[string]any{"assigned_user_id": reader.String()})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", bad)
	status, mine := e.do(plain(staff), http.MethodGet, e.store("/inbox/conversations?assigned=me&status=all"), nil)
	require.Equal(t, http.StatusOK, status, "%v", mine)
	assert.Len(t, mine["data"], 1)
	require.Equal(t, http.StatusOK, e.whatsAppHook(inboundHook("wamid.in2", "97455501234", "Noor H", "Thanks, ordering now", now.Add(time.Minute))))
	status, got := e.do(owner, http.MethodGet, e.store("/inbox/conversations/"+id), nil)
	require.Equal(t, http.StatusOK, status, "%v", got)
	assert.Equal(t, "open", got["status"], "a new message reopens it")

	// Read-only staff can read but not reply; staff without the inbox can't see it.
	status, _ = e.do(plain(reader), http.MethodGet, e.store("/inbox/conversations"), nil)
	assert.Equal(t, http.StatusOK, status)
	status, _ = e.do(plain(reader), http.MethodPost, e.store("/inbox/conversations/"+id+"/messages"), map[string]any{"client_id": "c-reader-001", "text": "hi"})
	assert.Equal(t, http.StatusForbidden, status)
	other := e.addStaff("warehouse@example.com", map[string]any{"role_key": "warehouse"})
	status, _ = e.do(plain(other), http.MethodGet, e.store("/inbox/conversations"), nil)
	assert.Equal(t, http.StatusForbidden, status)

	// 25 hours later the window has closed: free text is refused, the
	// approved follow-up template goes out instead.
	now = now.Add(25 * time.Hour)
	status, refused := e.do(owner, http.MethodPost, e.store("/inbox/conversations/"+id+"/messages"), map[string]any{"client_id": "c-late-0001", "text": "Are you still there?"})
	assert.Equal(t, http.StatusConflict, status, "%v", refused)
	assert.Equal(t, "session_closed", refused["code"])
	status, fu := e.do(owner, http.MethodPost, e.store("/inbox/conversations/"+id+"/messages"), map[string]any{"client_id": "c-follow-001", "kind": "followup"})
	require.Equal(t, http.StatusCreated, status, "%v", fu)
	assert.Equal(t, "template", fu["type"])
	assert.Contains(t, fu["text"], "Shop")
	assert.Equal(t, 1, e.runInboxJobs())
	tpl := f.sent[len(f.sent)-1]
	assert.Equal(t, "template", tpl["type"])
	assert.Equal(t, "sooquna_conversation_followup_v1", tpl["template"].(map[string]any)["name"])

	// The away message answers outside business hours, once.
	closedDay := map[time.Weekday]string{0: "mon", 1: "tue", 2: "wed", 3: "thu", 4: "fri", 5: "sat", 6: "sun"}[now.Weekday()]
	status, set := e.do(owner, http.MethodPut, e.store("/inbox/settings"), map[string]any{"away_enabled": true,
		"away_message": "We're closed now and will reply in the morning.", "business_hours": map[string]any{closedDay: []string{"09:00", "18:00"}}, "version": 0})
	require.Equal(t, http.StatusOK, status, "%v", set)
	require.Equal(t, http.StatusOK, e.whatsAppHook(inboundHook("wamid.in3", "97455509999", "Sara", "Hi, are you open?", now)))
	require.Equal(t, http.StatusOK, e.whatsAppHook(inboundHook("wamid.in4", "97455509999", "Sara", "Hello?", now.Add(time.Minute))))
	assert.Equal(t, 1, e.runInboxJobs(), "one away message for both")
	assert.Equal(t, "We're closed now and will reply in the morning.", f.sent[len(f.sent)-1]["text"].(map[string]any)["body"])

	// Quick replies.
	status, qr := e.do(owner, http.MethodPost, e.store("/inbox/quick-replies"), map[string]any{"shortcut": "/Delivery", "body": "Delivery takes 1–2 days in Doha."})
	require.Equal(t, http.StatusCreated, status, "%v", qr)
	assert.Equal(t, "delivery", qr["shortcut"])
	status, dup := e.do(owner, http.MethodPost, e.store("/inbox/quick-replies"), map[string]any{"shortcut": "delivery", "body": "x"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", dup)

	// Erasing the customer erases their chats.
	status, er := e.do(stepped(e.ownerID), http.MethodPost, e.store("/customers/"+cust["id"].(string)+"/erase"), map[string]any{"confirm": true})
	require.True(t, status < 300, "%v %v", status, er)
	status, _ = e.do(owner, http.MethodGet, e.store("/inbox/conversations/"+id), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

func buttonHook(id, from, text, payload string) string {
	return fmt.Sprintf(`{"object":"whatsapp_business_account","entry":[{"changes":[{"value":{"messaging_product":"whatsapp",
		"contacts":[{"wa_id":%q,"profile":{"name":"Noor"}}],
		"messages":[{"id":%q,"from":%q,"timestamp":"%d","type":"button","button":{"text":%q,"payload":%q}}]}}]}]}`, from, id, from, time.Now().Unix(), text, payload)
}

// COD confirmation with tap buttons (specs-v2/58 §2b).
func TestWhatsAppCODButtons(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	f := e.connectWhatsApp()
	variant := e.storeWithStock()

	// The order's confirmation goes out with three tap buttons.
	order := e.codOrder(variant, 1) // +97455123456
	e.drainEvents()
	require.Equal(t, 1, e.runWhatsAppJobs())
	tpl := f.sent[len(f.sent)-1]["template"].(map[string]any)
	assert.Equal(t, "sooquna_cod_confirmation_v2", tpl["name"])
	payload := func(i int) string {
		return tpl["components"].([]any)[i].(map[string]any)["parameters"].([]any)[0].(map[string]any)["payload"].(string)
	}
	assert.Equal(t, "cod_confirmation:confirm:"+order["id"].(string), payload(1))
	assert.Equal(t, "cod_confirmation:cancel:"+order["id"].(string), payload(2))
	assert.Equal(t, "cod_confirmation:address:"+order["id"].(string), payload(3))
	codStatus := func(id string) string {
		var s string
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT coalesce(cod_status, '') FROM orders WHERE id = $1`, id).Scan(&s))
		return s
	}
	assert.Equal(t, "pending", codStatus(order["id"].(string)))

	// A tap from another number does nothing.
	require.Equal(t, http.StatusOK, e.whatsAppHook(buttonHook("wamid.b0", "97455999999", "Confirm order", payload(1))))
	assert.Equal(t, "pending", codStatus(order["id"].(string)))

	// "Confirm order": confirmed, the hold released, and a thank-you (the
	// inbox is off here, so it's sent straight away). Meta's retry changes nothing.
	sent := len(f.sent)
	require.Equal(t, http.StatusOK, e.whatsAppHook(buttonHook("wamid.b1", "97455123456", "Confirm order", payload(1))))
	require.Equal(t, http.StatusOK, e.whatsAppHook(buttonHook("wamid.b1", "97455123456", "Confirm order", payload(1))))
	assert.Equal(t, "confirmed", codStatus(order["id"].(string)))
	got := e.order(order["id"].(string))
	assert.NotEqual(t, "on_hold", got["fulfillment_status"], "the hold was released")
	require.Greater(t, len(f.sent), sent)
	assert.Contains(t, f.sent[sent]["text"].(map[string]any)["body"], "is confirmed")

	// "Change address" with the inbox on: staff are told once, the
	// customer's reply goes through the inbox.
	e.setFeature("whatsapp_inbox", ptrBool(true), nil)
	second := e.codOrder(variant, 1)
	e.drainEvents()
	require.Equal(t, 1, e.runWhatsAppJobs())
	addr := "cod_confirmation:address:" + second["id"].(string)
	require.Equal(t, http.StatusOK, e.whatsAppHook(buttonHook("wamid.b2", "97455123456", "Change address", addr)))
	require.Equal(t, http.StatusOK, e.whatsAppHook(buttonHook("wamid.b3", "97455123456", "Change address", addr)))
	assert.Equal(t, "pending", codStatus(second["id"].(string)), "still waiting for confirmation")
	var asked int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM admin_notifications WHERE store_id = $1 AND type = 'cod_address_change'`, e.storeID).Scan(&asked))
	assert.Equal(t, 1, asked)
	before := len(f.sent)
	assert.Equal(t, 2, e.runInboxJobs(), "two taps, two replies in the conversation")
	assert.Contains(t, f.sent[before]["text"].(map[string]any)["body"], "update the delivery address")
	status, list := e.do(plain(e.ownerID), http.MethodGet, e.store("/inbox/conversations"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	require.Len(t, list["data"], 1, "the taps are in the inbox")

	// "Cancel order": cancelled and restocked.
	require.Equal(t, http.StatusOK, e.whatsAppHook(buttonHook("wamid.b4", "97455123456", "Cancel order", "cod_confirmation:cancel:"+second["id"].(string))))
	assert.Equal(t, "declined", codStatus(second["id"].(string)))
	assert.NotNil(t, e.order(second["id"].(string))["cancelled_at"])

	// A store whose tap-button version isn't approved yet still sends the
	// first version (the link to the order page).
	_, err := e.owner.Exec(context.Background(), `UPDATE whatsapp_settings SET templates = templates
		|| jsonb_build_object('cod_confirmation', jsonb_build_object('name', 'sooquna_cod_confirmation_v2', 'languages', jsonb_build_object('en', 'PENDING')),
		                      'cod_confirmation@v1', jsonb_build_object('name', 'sooquna_cod_confirmation_v1', 'languages', jsonb_build_object('en', 'APPROVED')))
		WHERE store_id = $1`, e.storeID)
	require.NoError(t, err)
	mark := len(f.sent)
	e.codOrder(variant, 1)
	e.drainEvents()
	require.Equal(t, 2, e.runWhatsAppJobs(), "this order's confirmation, and the earlier one's cancellation")
	var old map[string]any
	for _, m := range f.sent[mark:] {
		if tp, ok := m["template"].(map[string]any); ok && strings.HasPrefix(tp["name"].(string), "sooquna_cod_confirmation") {
			old = tp
		}
	}
	require.NotNil(t, old)
	assert.Equal(t, "sooquna_cod_confirmation_v1", old["name"])
	assert.Equal(t, "url", old["components"].([]any)[1].(map[string]any)["sub_type"])

	// The WhatsApp report counts the answers.
	status, rep := e.do(plain(e.ownerID), http.MethodGet, e.store("/whatsapp/report"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
	assert.InDelta(t, 3, rep["cod_asked"], 0)
	assert.InDelta(t, 1, rep["cod_confirmed"], 0)
	assert.InDelta(t, 1, rep["cod_declined"], 0)
	assert.InDelta(t, 1, rep["cod_no_answer"], 0)
}

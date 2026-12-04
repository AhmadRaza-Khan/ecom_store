package adminapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/flows"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
)

// runFlows delivers the pending events and runs the queued workflow runs,
// as the worker would, until nothing is left.
func (e *env) runFlows() int {
	e.t.Helper()
	ctx := context.Background()
	n := 0
	for range 50 {
		e.drainEvents()
		var id int64
		var raw []byte
		err := e.owner.QueryRow(ctx, `SELECT id, args FROM river_job WHERE kind = 'flows.run' ORDER BY id LIMIT 1`).Scan(&id, &raw)
		if err != nil {
			return n
		}
		var a flows.RunArgs
		require.NoError(e.t, json.Unmarshal(raw, &a))
		_, err = e.owner.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, id)
		require.NoError(e.t, err)
		require.NoError(e.t, e.svc.Flows.Execute(ctx, a.ID, a.RunID))
		n++
	}
	return n
}

// workflow creates a workflow and turns it on.
func (e *env) workflow(name string, def map[string]any, activate bool) string {
	e.t.Helper()
	own := plain(e.ownerID)
	status, w := e.do(own, http.MethodPost, e.store("/workflows"), map[string]any{"name": name, "definition": def})
	require.Equal(e.t, http.StatusCreated, status, "%v", w)
	id := w["id"].(string)
	if activate {
		status, w = e.do(own, http.MethodPost, e.store("/workflows/"+id+"/activate"), nil)
		require.Equal(e.t, http.StatusOK, status, "%v", w)
		require.Equal(e.t, "active", w["status"])
	}
	return id
}

func (e *env) workflowRuns(id string) []map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/workflows/"+id+"/runs"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	var list []map[string]any
	for _, r := range out["data"].([]any) {
		list = append(list, r.(map[string]any))
	}
	return list
}

func (e *env) workflowRun(id string) map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/workflow-runs/"+id), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return out
}

func stepsOf(run map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, s := range run["steps"].([]any) {
		m := s.(map[string]any)
		out[m["step_id"].(string)] = m
	}
	return out
}

func TestWorkflowHoldsLargeOrders(t *testing.T) {
	e := newEnv(t)
	variant := e.stocked("Tee", "60.00", 20).variant

	status, cat := e.do(plain(e.ownerID), http.MethodGet, e.store("/workflows/catalog"), nil)
	require.Equal(t, http.StatusOK, status, "%v", cat)
	assert.NotEmpty(t, cat["triggers"])
	assert.NotEmpty(t, cat["actions"])
	assert.NotEmpty(t, cat["templates"])

	id := e.workflow("Hold large orders", map[string]any{
		"trigger": map[string]any{"type": "order_created"},
		"steps": []any{map[string]any{"id": "c1", "type": "condition",
			"if": map[string]any{"all": []any{
				map[string]any{"field": "order.currency", "op": "eq", "value": "QAR"},
				map[string]any{"field": "order.total", "op": "gte", "value": "100"}}},
			"then": []any{
				map[string]any{"id": "a1", "type": "action", "action": "order_hold", "params": map[string]any{"reason": "high_risk", "note": "Call first"}},
				map[string]any{"id": "a2", "type": "action", "action": "order_add_tags", "params": map[string]any{"tags": []any{"big-{{order.currency}}"}}},
				map[string]any{"id": "a3", "type": "action", "action": "notify_staff", "params": map[string]any{"title": "Confirm {{order.name}}",
					"body": "{{order.total}} {{order.currency}}"}},
			}}},
	}, true)

	o := e.draftOrder(variant, 2, true) // 120.00
	require.GreaterOrEqual(t, e.runFlows(), 1)
	o = e.order(o["id"].(string))
	assert.Equal(t, "on_hold", o["fulfillment_status"])
	assert.Contains(t, o["tags"], "big-QAR")

	runs := e.workflowRuns(id)
	require.Len(t, runs, 1)
	assert.Equal(t, "succeeded", runs[0]["status"], "%v", runs[0])
	assert.Equal(t, "order", runs[0]["resource_type"])
	run := e.workflowRun(runs[0]["id"].(string))
	steps := stepsOf(run)
	assert.Equal(t, "succeeded", steps["c1"]["status"])
	assert.Equal(t, true, steps["c1"]["output"].(map[string]any)["result"], "%v", steps["c1"])
	assert.Equal(t, "succeeded", steps["a2"]["status"], "%v", steps["a2"])
	assert.EqualValues(t, 1, steps["a1"]["output"].(map[string]any)["fulfillment_orders"], "%v", steps["a1"])
	assert.Equal(t, []any{"big-QAR"}, steps["a2"]["input"].(map[string]any)["tags"], "inputs are shown rendered")
	assert.Equal(t, "succeeded", steps["a3"]["status"], "%v", steps["a3"])

	// The change is the workflow's in the audit log.
	var actor string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT actor_type FROM audit_events WHERE store_id = $1 AND action = 'order.fulfillment_held'
		ORDER BY occurred_at DESC LIMIT 1`, e.storeID).Scan(&actor))
	assert.Equal(t, "workflow", actor)

	// The same event delivered again runs nothing new.
	e.runFlows()
	assert.Len(t, e.workflowRuns(id), 1)

	// A small order doesn't match: the run succeeds with the branch skipped.
	e.draftOrder(variant, 1, true)
	e.runFlows()
	runs = e.workflowRuns(id)
	require.Len(t, runs, 2)
	steps = stepsOf(e.workflowRun(runs[0]["id"].(string)))
	assert.Equal(t, false, steps["c1"]["output"].(map[string]any)["result"])
	assert.NotContains(t, steps, "a1")

	// Paused: no new runs.
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/workflows/"+id+"/pause"), nil)
	require.Equal(t, http.StatusOK, status)
	e.draftOrder(variant, 2, true)
	e.runFlows()
	assert.Len(t, e.workflowRuns(id), 2)
}

func TestWorkflowLoopGuard(t *testing.T) {
	e := newEnv(t)
	p := e.createProduct(tshirt("Loop"))
	pid := p["id"].(string)
	// Each run changes the product, which starts the workflow again.
	id := e.workflow("Tag on update", map[string]any{
		"trigger": map[string]any{"type": "product_updated"},
		"steps": []any{map[string]any{"id": "a1", "type": "action", "action": "product_add_tags",
			"params": map[string]any{"tags": []any{"seen-{{steps.a1.count}}"}}}},
	}, true)
	e.runFlows() // the creation's events (not an update)
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+pid), map[string]any{"title": "Loop 2", "version": p["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.runFlows()

	status, w := e.do(plain(e.ownerID), http.MethodGet, e.store("/workflows/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "paused", w["status"])
	assert.Equal(t, "loop", w["paused_reason"])
	runs := e.workflowRuns(id)
	assert.Len(t, runs, 4, "the first run and three more in the chain")
	var notes int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM admin_notifications WHERE store_id = $1 AND type = 'workflow_paused'`,
		e.storeID).Scan(&notes))
	assert.Equal(t, 1, notes)
}

func TestWorkflowManualRunsWaitsAndTests(t *testing.T) {
	e := newEnv(t)
	own := plain(e.ownerID)
	ctx := context.Background()
	a := e.createProduct(tshirt("Alpha"))
	b := e.createProduct(tshirt("Beta"))

	id := e.workflow("Tag, wait, unpublish", map[string]any{
		"trigger": map[string]any{"type": "manual", "resource": "product"},
		"steps": []any{
			map[string]any{"id": "a1", "type": "action", "action": "product_add_tags", "params": map[string]any{"tags": []any{"clearance"}}},
			map[string]any{"id": "w1", "type": "wait", "minutes": 60},
			map[string]any{"id": "a2", "type": "action", "action": "product_unpublish", "params": map[string]any{}},
		},
	}, false)

	// A test run on one product: nothing changes.
	status, out := e.do(own, http.MethodPost, e.store("/workflows/"+id+"/test"), map[string]any{"resource": "product", "ids": []any{a["id"]}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.runFlows()
	got, _ := e.getProduct(a["id"].(string))
	assert.NotContains(t, got["tags"], "clearance")
	tr := e.workflowRun(out["run_ids"].([]any)[0].(string))
	assert.Equal(t, true, tr["test"])
	assert.Equal(t, "succeeded", tr["status"], "a test doesn't wait: %v", tr)
	assert.Equal(t, "skipped", stepsOf(tr)["a1"]["status"])
	assert.Equal(t, "skipped", stepsOf(tr)["w1"]["status"])
	assert.Equal(t, "skipped", stepsOf(tr)["a2"]["status"])

	// Run on both: off until turned on; then tags now, unpublished after the wait.
	body := map[string]any{"resource": "product", "ids": []any{a["id"], b["id"]}}
	status, _ = e.do(own, http.MethodPost, e.store("/workflows/"+id+"/run"), body)
	assert.Equal(t, http.StatusConflict, status)
	status, _ = e.do(own, http.MethodPost, e.store("/workflows/"+id+"/activate"), nil)
	require.Equal(t, http.StatusOK, status)
	status, out = e.do(own, http.MethodPost, e.store("/workflows/"+id+"/run"), body)
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.Len(t, out["run_ids"], 2)
	e.runFlows()
	got, _ = e.getProduct(b["id"].(string))
	assert.Contains(t, got["tags"], "clearance")
	r1 := e.workflowRun(out["run_ids"].([]any)[0].(string))
	assert.Equal(t, "waiting", r1["status"])
	assert.NotNil(t, r1["wake_at"])

	// An edit makes a new version; waiting runs finish on theirs.
	status, w := e.do(own, http.MethodGet, e.store("/workflows/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	def := w["definition"].(map[string]any)
	def["steps"] = def["steps"].([]any)[:1]
	status, w = e.do(own, http.MethodPut, e.store("/workflows/"+id), map[string]any{"name": "Tag only", "definition": def, "version": w["version"]})
	require.Equal(t, http.StatusOK, status, "%v", w)
	assert.EqualValues(t, 2, w["version_number"])

	// Cancel one; the other wakes on the sweep.
	status, _ = e.do(own, http.MethodPost, e.store("/workflow-runs/"+out["run_ids"].([]any)[1].(string)+"/cancel"), nil)
	require.Equal(t, http.StatusNoContent, status)
	_, err := e.owner.Exec(ctx, `UPDATE workflow_runs SET wake_at = now() - interval '1 second' WHERE store_id = $1 AND status = 'waiting'`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, e.svc.Flows.Sweep(ctx))
	e.runFlows()
	r1 = e.workflowRun(out["run_ids"].([]any)[0].(string))
	assert.Equal(t, "succeeded", r1["status"], "%v", r1)
	assert.Equal(t, "succeeded", stepsOf(r1)["a2"]["status"])
	assert.Equal(t, "cancelled", e.workflowRun(out["run_ids"].([]any)[1].(string))["status"])
	got, _ = e.getProduct(a["id"].(string))
	assert.Equal(t, false, got["published"], "unpublished after the wait")
	got, _ = e.getProduct(b["id"].(string))
	assert.Equal(t, true, got["published"], "its run was cancelled")
}

func TestWorkflowScheduleAndWebhook(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var mu sync.Mutex
	var got []*http.Request
	var bodies [][]byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, bodies = append(got, r), append(bodies, b)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	e.svc.Flows.SetHTTP(netsafe.New(netsafe.Options{AllowPrivate: true, AnyPort: true,
		TLS: &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12}}))

	id := e.workflow("Daily ping", map[string]any{
		"trigger": map[string]any{"type": "schedule", "every": "day", "at": "08:00"},
		"steps": []any{map[string]any{"id": "h1", "type": "action", "action": "http_request",
			"params": map[string]any{"url": srv.URL + "/hook", "method": "POST", "body": `{"store":"{{shop.name}}"}`, "secret": "s3cret"}}},
	}, true)
	status, w := e.do(plain(e.ownerID), http.MethodGet, e.store("/workflows/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, w["next_run_at"])

	// Not due yet: nothing. Due: one run, and the next one is set.
	require.NoError(t, e.svc.Flows.Sweep(ctx))
	e.runFlows()
	assert.Empty(t, e.workflowRuns(id))
	_, err := e.owner.Exec(ctx, `UPDATE workflows SET next_run_at = now() - interval '1 minute' WHERE id = $1`, id)
	require.NoError(t, err)
	require.NoError(t, e.svc.Flows.Sweep(ctx))
	e.runFlows()
	runs := e.workflowRuns(id)
	require.Len(t, runs, 1)
	assert.Equal(t, "succeeded", runs[0]["status"], "%v", e.workflowRun(runs[0]["id"].(string)))
	var next time.Time
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT next_run_at FROM workflows WHERE id = $1`, id).Scan(&next))
	assert.True(t, next.After(time.Now()))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, got, 1)
	assert.Equal(t, `{"store":"Shop"}`, string(bodies[0]))
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(bodies[0])
	assert.Equal(t, "sha256="+hex.EncodeToString(mac.Sum(nil)), got[0].Header.Get("X-Sooquna-Signature"))
	assert.Equal(t, id, got[0].Header.Get("X-Sooquna-Workflow"))
	out := stepsOf(e.workflowRun(runs[0]["id"].(string)))["h1"]["output"].(map[string]any)
	assert.EqualValues(t, 200, out["status"])
}

func TestWorkflowValidationAndPlan(t *testing.T) {
	e := newEnv(t)
	own := plain(e.ownerID)
	ctx := context.Background()

	// A draft saves unfinished; it turns on only when valid.
	for _, steps := range []any{
		[]any{map[string]any{"id": "a1", "type": "action", "action": "no_such_action"}},
		[]any{map[string]any{"id": "a1", "type": "action", "action": "order_hold", "params": map[string]any{}}}, // no order on a customer trigger
	} {
		bad := e.workflow("Unfinished", map[string]any{"trigger": map[string]any{"type": "customer_created"}, "steps": steps}, false)
		status, out := e.do(own, http.MethodPost, e.store("/workflows/"+bad+"/activate"), nil)
		assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	}
	var status int
	var out map[string]any

	// Every template is accepted as it is.
	status, cat := e.do(own, http.MethodGet, e.store("/workflows/catalog"), nil)
	require.Equal(t, http.StatusOK, status)
	for _, tpl := range cat["templates"].([]any) {
		m := tpl.(map[string]any)
		status, out = e.do(own, http.MethodPost, e.store("/workflows"), map[string]any{"name": m["key"], "template": m["key"], "definition": m["definition"]})
		assert.Equal(t, http.StatusCreated, status, "%s: %v", m["key"], out)
	}

	// Staff without automation access can't see workflows.
	clerk := e.addStaff("clerk@example.com", map[string]any{"permissions": []string{"orders.view"}})
	status, _ = e.do(plain(clerk), http.MethodGet, e.store("/workflows"), nil)
	assert.Equal(t, http.StatusForbidden, status)

	// The plan's active workflows (Grow: 50).
	for range 50 {
		_, err := e.owner.Exec(ctx, `INSERT INTO workflows (store_id, id, name, status) VALUES ($1, $2, 'Filler', 'active')`, e.storeID, uuid.New())
		require.NoError(t, err)
	}
	id := e.workflow("One too many", map[string]any{"trigger": map[string]any{"type": "order_paid"},
		"steps": []any{map[string]any{"id": "a1", "type": "action", "action": "log", "params": map[string]any{"message": "paid"}}}}, false)
	status, out = e.do(own, http.MethodPost, e.store("/workflows/"+id+"/activate"), nil)
	assert.Equal(t, http.StatusForbidden, status, "%v", out)

	status, _ = e.do(own, http.MethodDelete, e.store("/workflows/"+id), nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(own, http.MethodGet, e.store("/workflows/"+id), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

// Cash on delivery isn't offered to customers with a blocked tag (what the
// "Tag customers who refuse COD" workflow sets), known by their phone.
func TestCODNotOfferedToTaggedCustomers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.storeSettings()
	variant := e.storeWithStock()
	var version int
	_ = e.owner.QueryRow(ctx, `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&version)
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "version": version,
		"blocked_tags": []string{"cod-refused", " COD-refused ", ""}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, []any{"cod-refused"}, out["cod"].(map[string]any)["blocked_tags"])
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/bank_transfer"), map[string]any{"enabled": true,
		"instructions": "IBAN QA00 0000"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Noor", "phone": "+97455123456",
		"tags": []string{"COD-Refused"}})
	require.Equal(t, http.StatusCreated, status, "%v", out)

	payCOD := func(phone string) int {
		s := e.shopper()
		s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
		res, _ := s.do(http.MethodGet, "/checkout", "", nil)
		token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
		status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "buyer@example.com", "phone": phone,
			"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
				"address1": "Building 12, Street 950, Zone 66"}})
		require.Equal(t, http.StatusOK, status, "%v", view)
		status, _ = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
		return status
	}
	assert.Equal(t, http.StatusUnprocessableEntity, payCOD("+97455123456"), "a guest checkout with the tagged customer's phone")
	assert.Equal(t, http.StatusOK, payCOD("+97455999888"))
}

// Cash on delivery limits (specs 12 §3): a phone with too many open COD
// orders isn't offered it until one is paid, whatever the number's format;
// and COD only for orders shipped to the chosen countries.
func TestCODOpenOrdersPerPhoneAndCountries(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.storeSettings()
	variant := e.storeWithStock()
	// Enough stock for every checkout below (refused ones still hold a reservation).
	_, err := e.owner.Exec(ctx, `UPDATE inventory_levels SET available = 50 WHERE store_id = $1`, e.storeID)
	require.NoError(t, err)
	setCOD := func(body map[string]any) map[string]any {
		t.Helper()
		var version int
		_ = e.owner.QueryRow(context.Background(), `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&version)
		body["enabled"], body["version"] = true, version
		status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), body)
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out
	}
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/bank_transfer"), map[string]any{"enabled": true,
		"instructions": "IBAN QA00 0000"})
	require.Equal(t, http.StatusOK, status, "%v", out)

	out = setCOD(map[string]any{"max_open_per_phone": 1, "countries": []string{" qa", "QA", "sa"}})
	assert.EqualValues(t, 1, out["cod"].(map[string]any)["max_open_per_phone"])
	assert.Equal(t, []any{"QA", "SA"}, out["cod"].(map[string]any)["countries"], "upper case, no duplicates")

	payCOD := func(phone, country string) int {
		s := e.shopper()
		s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
		res, _ := s.do(http.MethodGet, "/checkout", "", nil)
		token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
		status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "buyer@example.com", "phone": phone,
			"shipping_address": map[string]any{"country_code": country, "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
				"address1": "Building 12, Street 950, Zone 66"}})
		require.Equal(t, http.StatusOK, status, "%v", view)
		status, _ = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
		return status
	}
	require.Equal(t, http.StatusOK, payCOD("+974 5512 3456", "QA"), "the first COD order")
	assert.Equal(t, http.StatusUnprocessableEntity, payCOD("55123456", "QA"), "the same phone, written locally, has an open COD order")
	assert.Equal(t, http.StatusOK, payCOD("+97455999888", "QA"), "another phone")

	// Paid on delivery: the phone may order with COD again.
	var orderID string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id::text FROM orders WHERE store_id = $1 AND phone = '+974 5512 3456'`, e.storeID).Scan(&orderID))
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/orders/"+orderID+"/mark-paid"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, http.StatusOK, payCOD("55123456", "QA"))

	// Countries: no COD for an order shipped elsewhere; no limit, no list: COD everywhere again.
	setCOD(map[string]any{"countries": []string{"SA"}})
	assert.Equal(t, http.StatusUnprocessableEntity, payCOD("+97455111222", "QA"))
	setCOD(map[string]any{"countries": []string{}})
	assert.Equal(t, http.StatusOK, payCOD("+97455111222", "QA"))

	// Bad settings are refused.
	var version int
	_ = e.owner.QueryRow(ctx, `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&version)
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "version": version,
		"countries": []string{"Qatar"}, "max_open_per_phone": -1})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
}

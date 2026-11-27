package adminapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// enableOrderChanges turns customer self-service on with the given payment
// methods allowed.
func (e *env) enableOrderChanges(methods ...string) map[string]any {
	e.t.Helper()
	status, cur := e.do(plain(e.ownerID), http.MethodGet, e.store("/settings/order-changes"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", cur)
	cur["enabled"] = true
	if len(methods) > 0 {
		cur["payment_methods"] = methods
	}
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/settings/order-changes"), cur)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return out
}

func (e *env) orderToken(id string) string {
	e.t.Helper()
	var token string
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT token FROM orders WHERE id = $1`, id).Scan(&token))
	return token
}

// verifyGuest asks for a code for the order and confirms it (the code is
// read from the queued notification).
func (e *env) verifyGuest(s *shopper, token string) {
	e.t.Helper()
	base := "/apps/order-changes/" + token
	status, out := s.json(http.MethodPost, base+"/code", map[string]any{}, sfHeader, "1")
	require.Less(e.t, status, 300, "%v", out)
	var code string
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT args->'vars'->>'code' FROM river_job
		WHERE kind = 'notify.send' AND args->>'type' = 'order_action_code' ORDER BY id DESC LIMIT 1`).Scan(&code))
	require.Len(e.t, code, 6)
	status, out = s.json(http.MethodPost, base+"/verify", map[string]any{"code": "000000x"}, sfHeader, "1")
	require.Equal(e.t, http.StatusUnprocessableEntity, status, "a wrong code is refused: %v", out)
	status, out = s.json(http.MethodPost, base+"/verify", map[string]any{"code": code}, sfHeader, "1")
	require.Less(e.t, status, 300, "%v", out)
}

func (e *env) queued(typ string) int {
	e.t.Helper()
	var n int
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM river_job
		WHERE kind = 'notify.send' AND args->>'type' = $1`, typ).Scan(&n))
	return n
}

func TestOrderChangeSettings(t *testing.T) {
	e := newEnv(t)
	status, st := e.do(plain(e.ownerID), http.MethodGet, e.store("/settings/order-changes"), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, false, st["enabled"], "off until the merchant turns it on")
	assert.EqualValues(t, 60, st["cancel_window_minutes"])
	assert.ElementsMatch(t, []any{"cod", "manual", "free"}, st["payment_methods"], "card refunds are manual: not offered by default")

	st["cancel_window_minutes"] = 120
	st["payment_methods"] = []string{"cod", "bitcoin"}
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/settings/order-changes"), st)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "unknown method: %v", out)

	st["payment_methods"] = []string{"cod"}
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/settings/order-changes"), st)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.EqualValues(t, 120, out["cancel_window_minutes"])

	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/settings/order-changes"), st)
	assert.Equal(t, http.StatusConflict, status, "stale version: %v", out)
}

func TestCustomerCancelsOrder(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	p := e.stocked("Cancel", "50.00", 5)
	o := e.draftOrder(p.variant, 2, false) // paid (manual)
	id := o["id"].(string)
	token := e.orderToken(id)
	avail, _ := e.levels(p.item, p.location)
	require.Equal(t, 3, avail)

	s := e.storefront()
	base := "/apps/order-changes/" + token
	cancel := map[string]any{"reason": "changed_mind"}

	status, out := s.json(http.MethodPost, base+"/cancel", cancel)
	assert.Equal(t, http.StatusForbidden, status, "the storefront header is required: %v", out)

	status, out = s.json(http.MethodPost, base+"/cancel", cancel, sfHeader, "1")
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	assert.Equal(t, "verify_first", out["code"], "%v", out)

	e.verifyGuest(s, token)
	status, out = s.json(http.MethodPost, base+"/cancel", cancel, sfHeader, "1")
	assert.Equal(t, http.StatusConflict, status, "self-service is off: %v", out)

	e.enableOrderChanges()
	status, out = s.json(http.MethodPost, base+"/cancel", map[string]any{"reason": "bored"}, sfHeader, "1")
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	status, out = s.json(http.MethodPost, base+"/cancel", cancel, sfHeader, "1")
	require.Less(t, status, 300, "%v", out)

	after := e.order(id)
	assert.NotNil(t, after["cancelled_at"])
	assert.Equal(t, after["total_received"], after["total_refunded"], "what was paid is refunded")
	avail, _ = e.levels(p.item, p.location)
	assert.Equal(t, 5, avail, "stock goes back")
	assert.Equal(t, 1, e.queued("order_cancelled"), "the buyer is told")

	var kind, st, reason, actor string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT kind, status, reason FROM order_customer_requests WHERE order_id = $1`, id).
		Scan(&kind, &st, &reason))
	assert.Equal(t, []string{"cancel", "applied", "changed_mind"}, []string{kind, st, reason})
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT actor_type FROM audit_events WHERE resource_id = $1 AND action = 'order.cancelled'
		LIMIT 1`, id).Scan(&actor))
	assert.Equal(t, "customer", actor)

	status, out = s.json(http.MethodPost, base+"/cancel", cancel, sfHeader, "1")
	assert.Equal(t, http.StatusConflict, status, "already cancelled: %v", out)

	// The report counts it.
	status, rep := e.do(plain(e.ownerID), http.MethodGet, e.store("/analytics/reports/customer_order_changes"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
}

func TestCustomerChangesWindowCloses(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.enableOrderChanges()
	p := e.stocked("Window", "40.00", 5)
	o := e.draftOrder(p.variant, 1, true)
	id := o["id"].(string)
	token := e.orderToken(id)
	s := e.storefront()
	e.verifyGuest(s, token)
	base := "/apps/order-changes/" + token

	// Staff start buying a label: the buyer can't change it any more.
	ctx := e.storeContext()
	require.NoError(t, e.svc.Orders.CloseCustomerChanges(ctx, uuid.MustParse(id)))
	status, out := s.json(http.MethodPost, base+"/cancel", map[string]any{"reason": "other"}, sfHeader, "1")
	assert.Equal(t, http.StatusConflict, status, "%v", out)

	// An order past the window.
	o2 := e.draftOrder(p.variant, 1, true)
	_, err := e.owner.Exec(context.Background(), `UPDATE orders SET processed_at = now() - interval '2 hours' WHERE id = $1`, o2["id"])
	require.NoError(t, err)
	token2 := e.orderToken(o2["id"].(string))
	e.verifyGuest(s, token2)
	status, out = s.json(http.MethodPost, "/apps/order-changes/"+token2+"/cancel", map[string]any{"reason": "other"}, sfHeader, "1")
	assert.Equal(t, http.StatusConflict, status, "%v", out)
}

func TestCustomerEditsOrder(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.enableOrderChanges()
	p := e.stocked("Edit", "30.00", 10)
	o := e.draftOrder(p.variant, 3, true) // unpaid: nothing to collect up front
	id := o["id"].(string)
	token := e.orderToken(id)
	line := e.order(id)["lines"].([]any)[0].(map[string]any)["id"].(string)
	s := e.storefront()
	status, page := s.page("/orders/" + token)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, page, "Change or cancel", "the card is on the order page")
	assert.Contains(t, page, "Send a code to b••••@example.com", "a guest confirms it's them first (masked)")
	assert.NotContains(t, page, "data-change-form", "no change forms before that")
	e.verifyGuest(s, token)
	_, page = s.page("/orders/" + token)
	assert.Contains(t, page, "data-change-form", "verified: the forms show")
	base := "/apps/order-changes/" + token
	edit := map[string]any{"set_quantity": []any{map[string]any{"line_id": line, "quantity": 1}}}

	status, out := s.json(http.MethodPost, base+"/edit", map[string]any{"set_quantity": edit["set_quantity"], "preview": true}, sfHeader, "1")
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["changes"])
	assert.Equal(t, float64(3), e.order(id)["lines"].([]any)[0].(map[string]any)["quantity"], "a preview changes nothing")

	status, out = s.json(http.MethodPost, base+"/edit", edit, sfHeader, "1")
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, false, out["needs_payment"])
	after := e.order(id)
	assert.Equal(t, float64(1), after["lines"].([]any)[0].(map[string]any)["quantity"])
	_, committed := e.levels(p.item, p.location)
	assert.Equal(t, 1, committed, "stock released")
	assert.Equal(t, 1, e.queued("order_edited"), "the buyer gets the updated order")

	status, out = s.json(http.MethodPost, base+"/edit", map[string]any{"set_quantity": []any{map[string]any{"line_id": line, "quantity": 99}}}, sfHeader, "1")
	assert.Equal(t, http.StatusConflict, status, "more than in stock: %v", out)
}

// A paid-online order that would cost more isn't changed until the
// difference is paid; an abandoned payment leaves it as it was.
func TestCustomerEditNeedsPayment(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.enableOrderChanges("card")
	p := e.stocked("Pay", "25.00", 10)
	o := e.draftOrder(p.variant, 1, false)
	id := o["id"].(string)
	_, err := e.owner.Exec(context.Background(), `UPDATE orders SET payment_method = 'tap' WHERE id = $1`, id)
	require.NoError(t, err)
	token := e.orderToken(id)
	line := uuid.MustParse(e.order(id)["lines"].([]any)[0].(map[string]any)["id"].(string))

	ctx := e.storeContext()
	res, err := e.svc.Orders.CustomerEdit(ctx, token, orders.CustomerEditInput{SetQuantity: []orders.EditQuantity{{LineID: line, Quantity: 2}}}, false)
	require.NoError(t, err)
	assert.True(t, res.NeedsPayment)
	require.NotNil(t, res.RequestID)
	assert.Equal(t, "25.00", res.AmountDue)

	assert.Equal(t, float64(1), e.order(id)["lines"].([]any)[0].(map[string]any)["quantity"], "unchanged until paid")
	var st string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM order_customer_requests WHERE id = $1`, *res.RequestID).Scan(&st))
	assert.Equal(t, "pending_payment", st)

	// An edit can't empty the order: that's a cancellation.
	_, err = e.svc.Orders.CustomerEdit(ctx, token, orders.CustomerEditInput{SetQuantity: []orders.EditQuantity{{LineID: line, Quantity: 0}}}, true)
	require.Error(t, err)

	// The buyer gave up on paying: the request is marked, the order untouched.
	require.NoError(t, e.tdb.WithStore(ctx, e.storeID, func(tx db.TenantTx) error {
		return e.svc.Orders.ChangePaymentFailed(ctx, tx, *res.RequestID)
	}))
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM order_customer_requests WHERE id = $1`, *res.RequestID).Scan(&st))
	assert.Equal(t, "payment_failed", st)
	assert.Equal(t, float64(1), e.order(id)["lines"].([]any)[0].(map[string]any)["quantity"])
}

func (e *env) storeContext() context.Context {
	e.t.Helper()
	sc, err := tenancy.NewResolver(e.tdb.Pool(), e.rc, slog.New(slog.NewTextHandler(io.Discard, nil))).ByID(context.Background(), e.storeID)
	require.NoError(e.t, err)
	return tenancy.NewContext(context.Background(), sc)
}

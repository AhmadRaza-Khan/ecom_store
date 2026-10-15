package adminapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *env) orderInvoices(id string) []map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/orders/"+id+"/invoices"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	var list []map[string]any
	for _, v := range out["data"].([]any) {
		list = append(list, v.(map[string]any))
	}
	return list
}

func TestInvoices(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	variant := e.storeWithStock()
	owner := plain(e.ownerID)
	year := fmt.Sprint(time.Now().UTC().Year())

	// Settings: defaults, validation, a custom prefix.
	status, st := e.do(owner, http.MethodGet, e.store("/invoice-settings"), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, "paid", st["issue_on"])
	assert.Equal(t, "INV-{year}-", st["invoice_prefix"])
	assert.Contains(t, st["template"], "{{ invoice.number }}", "the default template is shown")
	status, out := e.do(owner, http.MethodPut, e.store("/invoice-settings"), map[string]any{"issue_on": "paid", "invoice_prefix": "INV <x>",
		"credit_prefix": "CN-", "version": st["version"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPut, e.store("/invoice-settings"), map[string]any{"issue_on": "paid", "invoice_prefix": "SQ-{year}-",
		"credit_prefix": "SQCN-{year}-", "email_customer": true, "bilingual": true, "notes": "Thank you!", "template": "{% if %}", "version": st["version"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a broken template is refused: %v", out)
	status, st = e.do(owner, http.MethodPut, e.store("/invoice-settings"), map[string]any{"issue_on": "paid", "invoice_prefix": "SQ-{year}-",
		"credit_prefix": "SQCN-{year}-", "email_customer": true, "bilingual": true, "notes": "Thank you!", "version": st["version"]})
	require.Equal(t, http.StatusOK, status, "%v", st)

	// A cash-on-delivery order: no invoice until it's paid.
	o := e.codOrder(variant, 2)
	id := o["id"].(string)
	e.drainEvents()
	assert.Empty(t, e.orderInvoices(id))
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/mark-paid"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	list := e.orderInvoices(id)
	require.Len(t, list, 1)
	inv := list[0]
	assert.Equal(t, "SQ-"+year+"-000001", inv["number"])
	totals := inv["totals"].(map[string]any)
	assert.Equal(t, float64(11500), totals["gross"], "2 × 50 + 15 shipping")
	assert.Equal(t, float64(11500), totals["net"].(float64)+totals["tax"].(float64))
	assert.Equal(t, float64(0), totals["due"])
	lines := inv["lines"].([]any)
	require.Len(t, lines, 2)
	assert.Equal(t, "Shipping", lines[1].(map[string]any)["detail"])
	assert.Equal(t, "Noor Hassan", inv["buyer"].(map[string]any)["name"])
	assert.Equal(t, "Thank you!", inv["notes"])
	var emails int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM messages WHERE type = 'invoice_issued'`).Scan(&emails))
	assert.Equal(t, 1, emails, "the customer gets the invoice by email")
	e.drainEvents()
	assert.Len(t, e.orderInvoices(id), 1, "issued once")

	// The customer downloads it by the order's private token.
	var token string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT token FROM orders WHERE id = $1`, id).Scan(&token))
	res, body := e.shopper().do(http.MethodGet, "/checkouts/"+token+"/invoices/"+inv["id"].(string)+"?format=html", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	page := string(body)
	assert.Contains(t, page, "SQ-"+year+"-000001")
	assert.Contains(t, page, "فاتورة ضريبية", "bilingual")
	assert.Contains(t, page, "115.00")
	assert.Contains(t, res.Header.Get("Content-Security-Policy"), "default-src 'none'")
	res, _ = e.shopper().do(http.MethodGet, "/checkouts/wrong-token/invoices/"+inv["id"].(string)+"?format=html", "", nil)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	_, thanks := e.shopper().page("/checkouts/" + token + "/thank-you")
	assert.Contains(t, thanks, "/checkouts/"+token+"/invoices/"+inv["id"].(string))

	// A refund makes a credit note that points at the invoice.
	line := e.order(id)["lines"].([]any)[0].(map[string]any)
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+id+"/refunds"), map[string]any{
		"lines": []any{map[string]any{"line_id": line["id"], "quantity": 1}}, "idempotency_key": "r1"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	e.drainEvents()
	list = e.orderInvoices(id)
	require.Len(t, list, 2)
	cn := list[1]
	assert.Equal(t, "credit_note", cn["kind"])
	assert.Equal(t, "SQCN-"+year+"-000001", cn["number"])
	assert.Equal(t, "SQ-"+year+"-000001", cn["original_number"])
	assert.Equal(t, float64(5000), cn["totals"].(map[string]any)["gross"])

	// Issued documents can't change; the hash chains them.
	_, err := e.owner.Exec(context.Background(), `UPDATE invoices SET totals = '{}' WHERE id = $1`, inv["id"])
	assert.ErrorContains(t, err, "cannot be changed")
	var prev string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT previous_hash FROM invoices WHERE id = $1`, cn["id"]).Scan(&prev))
	assert.Equal(t, inv["hash"], prev)

	// The register and its CSV export.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/invoices/export"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	csvText := rec.Body.String()
	assert.Contains(t, csvText, "SQ-"+year+"-000001")
	assert.Contains(t, csvText, "-50.00", "credit notes count negative")

	// A template preview (escaping the customer's text).
	status, out = e.do(owner, http.MethodPost, e.store("/invoice-settings/preview"), map[string]any{"template": "<h1>{{ invoice.number }} CUSTOM {{ buyer.name }}</h1>"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Contains(t, out["html"], "CUSTOM")
	assert.Contains(t, out["html"], "Content-Security-Policy")
}

func TestInvoiceNumbersHaveNoGaps(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	owner := plain(e.ownerID)
	status, st := e.do(owner, http.MethodGet, e.store("/invoice-settings"), nil)
	require.Equal(t, http.StatusOK, status)
	status, st = e.do(owner, http.MethodPut, e.store("/invoice-settings"), map[string]any{"issue_on": "manual", "invoice_prefix": "INV-",
		"credit_prefix": "CN-", "version": st["version"]})
	require.Equal(t, http.StatusOK, status, "%v", st)
	sk := e.stocked("Gapless", "10", 100)
	var ids []string
	for range 20 {
		ids = append(ids, e.draftOrder(sk.variant, 1, false)["id"].(string))
	}
	e.drainEvents()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var numbers []string
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, out := e.do(owner, http.MethodPost, e.store("/orders/"+id+"/invoices"), nil)
			if assert.Equal(t, http.StatusCreated, status, "%v", out) {
				mu.Lock()
				numbers = append(numbers, out["number"].(string))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	sort.Strings(numbers)
	want := make([]string, 20)
	for i := range want {
		want[i] = fmt.Sprintf("INV-%06d", i+1)
	}
	assert.Equal(t, want, numbers, "no gaps, no duplicates")
	status, out := e.do(owner, http.MethodPost, e.store("/orders/"+ids[0]+"/invoices"), nil)
	assert.Equal(t, http.StatusConflict, status, "one invoice per order: %v", out)
	assert.True(t, strings.HasPrefix(numbers[0], "INV-"))
}

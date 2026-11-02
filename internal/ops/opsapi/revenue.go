package opsapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Platform billing in the console (specs 29, 31): revenue, invoices,
// payments, each store's statement, and Sooquna's SkipCash credentials.
// The rules live in internal/billing; these handlers only expose them.

func (s *Service) billing() *billing.Service { return s.d.Services.Billing }

func actor(o Operator) string { return "ops:" + o.Email }

func (s *Service) httpBillingOverview(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	return s.billing().Revenue(r.Context())
}

func (s *Service) httpBillingInvoices(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	q := r.URL.Query()
	list, err := s.billing().PlatformInvoices(r.Context(), q.Get("status"), q.Get("q"), q.Get("month"))
	return map[string]any{"data": list}, err
}

func (s *Service) httpBillingInvoice(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	inv, err := s.billing().Invoice(r.Context(), uuid.Nil, id)
	if err != nil {
		return nil, err
	}
	pays, err := s.billing().InvoicePayments(r.Context(), id)
	if err != nil {
		return nil, err
	}
	html, err := s.billing().InvoiceHTML(inv)
	return map[string]any{"invoice": inv, "payments": pays, "html": html}, err
}

func (s *Service) httpMarkInvoicePaid(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Reference string `json:"reference"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if len(in.Reference) < 3 {
		return nil, errs.Invalid("reference_required", "Enter the bank transfer's reference.", errs.FieldError{Field: "reference", Code: "required"})
	}
	return map[string]bool{"ok": true}, s.billing().MarkPaid(r.Context(), id, in.Reference, actor(o))
}

func (s *Service) httpVoidInvoice(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in reasonBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, s.billing().Void(r.Context(), id, in.Reason, actor(o))
}

func (s *Service) httpRefundInvoice(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		AmountMinor int64  `json:"amount_minor"`
		Reference   string `json:"reference"`
		Reason      string `json:"reason"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, s.billing().RecordRefund(r.Context(), id, in.AmountMinor, in.Reference, in.Reason, actor(o))
}

func (s *Service) httpManualInvoice(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Lines    []billing.Line `json:"lines"`
		Currency string         `json:"currency"`
		Note     string         `json:"note"`
		DueDays  int            `json:"due_days"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return s.billing().ManualInvoice(r.Context(), id, in.Lines, in.Currency, in.Note, in.DueDays, actor(o))
}

func (s *Service) httpBillingPayments(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.billing().PlatformPayments(r.Context(), r.URL.Query().Get("status"), r.URL.Query().Get("kind"))
	return map[string]any{"data": list}, err
}

func (s *Service) httpBillingWebhooks(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.billing().Webhooks(r.Context())
	return map[string]any{"data": list}, err
}

func (s *Service) httpStoreBilling(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	return s.billing().StoreStatement(r.Context(), id)
}

// httpStoreCollection moves a store to invoice-and-transfer billing
// (Enterprise), optionally from a new period end.
func (s *Service) httpStoreCollection(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Method    string     `json:"method"`
		PeriodEnd *time.Time `json:"period_end"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Method != "bank_transfer" && in.Method != "manual" {
		return nil, errs.Invalid("invalid_method", "Choose bank transfer or manual.", errs.FieldError{Field: "method", Code: "invalid"})
	}
	return map[string]bool{"ok": true}, s.billing().SetCollection(r.Context(), id, in.Method, in.PeriodEnd, actor(o))
}

func (s *Service) httpStoreBillingRun(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	return map[string]bool{"ok": true}, s.billing().RunCycle(r.Context())
}

// ---------- SkipCash credentials ----------

func (s *Service) httpGatewaySettings(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	return s.billing().GatewaySettings(r.Context())
}

func (s *Service) httpSaveGatewaySettings(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Mode    string                `json:"mode"`
		Sandbox *billing.GatewayCreds `json:"sandbox"`
		Live    *billing.GatewayCreds `json:"live"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return s.billing().SaveGatewaySettings(r.Context(), in.Mode, in.Sandbox, in.Live, actor(o))
}

func (s *Service) httpTestGateway(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	var in struct {
		Mode string `json:"mode"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Mode != "sandbox" && in.Mode != "live" {
		return nil, errs.Invalid("invalid_mode", "Choose sandbox or production.")
	}
	return s.billing().TestGateway(r.Context(), in.Mode, "")
}

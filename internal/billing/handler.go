package billing

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Billing writes platform tables, never the store's: every change is a
// billing event (billing_events) instead of a store audit row.
const billingAudit = "billing changes are recorded as billing events (billing_events)"

// StoreRoutes: Settings > Plan and Settings > Billing (specs 29 §6, §7).
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/billing/subscription", authz.Decl{Permission: authz.BillingView}, s.httpSubscription)
	rt.Post("/billing/subscription", authz.Decl{Permission: authz.BillingManage, NoAudit: true, Why: billingAudit}, s.httpChangePlan)
	rt.Post("/billing/subscription/cancel", authz.Decl{Permission: authz.BillingManage, NoAudit: true, Why: billingAudit}, s.httpCancel)
	rt.Post("/billing/subscription/resume", authz.Decl{Permission: authz.BillingManage, NoAudit: true, Why: billingAudit}, s.httpResume)
	rt.Get("/billing/checkouts/{id}", authz.Decl{Permission: authz.BillingView}, s.httpCheckout)
	rt.Post("/billing/payment-method", authz.Decl{Permission: authz.BillingManage, NoAudit: true, Why: billingAudit}, s.httpUpdateCard)
	rt.Get("/billing/profile", authz.Decl{Permission: authz.BillingView}, s.httpProfile)
	rt.Put("/billing/profile", authz.Decl{Permission: authz.BillingManage, NoAudit: true, Why: billingAudit}, s.httpSaveProfile)
	rt.Post("/billing/promo", authz.Decl{Permission: authz.BillingManage, NoAudit: true, Why: billingAudit}, s.httpPromo)
	rt.Get("/billing/usage", authz.Decl{Permission: authz.BillingView}, s.httpUsage)
	rt.Get("/billing/invoices", authz.Decl{Permission: authz.BillingView}, s.httpInvoices)
	rt.Get("/billing/invoices/{id}", authz.Decl{Permission: authz.BillingView}, s.httpInvoice)
	rt.Get("/billing/invoices/{id}/pdf", authz.Decl{Permission: authz.BillingView}, s.httpInvoicePDF)
	rt.Post("/billing/invoices/{id}/pay", authz.Decl{Permission: authz.BillingManage, NoAudit: true, Why: billingAudit}, s.httpPayInvoice)
}

func storeOf(r *http.Request) uuid.UUID {
	sc, _ := tenancy.FromContext(r.Context())
	return sc.ID
}

func actorOf(r *http.Request) (uuid.UUID, string) {
	if p, ok := authz.FromContext(r.Context()); ok {
		return p.UserID, "user:" + p.UserID.String()
	}
	return uuid.Nil, "user"
}

func (s *Service) httpSubscription(w http.ResponseWriter, r *http.Request) {
	st, err := s.State(r.Context(), storeOf(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, st)
}

// httpChangePlan: ?preview=true prices the change; otherwise it starts the
// checkout and answers with the payment page to send the merchant to.
func (s *Service) httpChangePlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Plan      string `json:"plan"`
		PromoCode string `json:"promo_code"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if in.Plan == "" {
		httpx.WriteError(w, r, errs.Invalid("invalid_plan", "Choose a plan.", errs.FieldError{Field: "plan", Code: "required"}))
		return
	}
	if preview, _ := strconv.ParseBool(r.URL.Query().Get("preview")); preview {
		out, err := s.Preview(r.Context(), storeOf(r), in.Plan, in.PromoCode)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, out)
		return
	}
	user, _ := actorOf(r)
	co, err := s.StartCheckout(r.Context(), storeOf(r), user, in.Plan, in.PromoCode)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, co)
}

// httpPayInvoice opens the payment page for an open apps or manual invoice.
func (s *Service) httpPayInvoice(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrInvoiceNotFound)
		return
	}
	sc, _ := tenancy.FromContext(r.Context())
	user, _ := actorOf(r)
	co, err := s.PayInvoice(r.Context(), sc.ID, user, id, fmt.Sprintf("%s/store/%s/settings/billing", strings.TrimRight(s.cfg.AdminURL, "/"), sc.Handle))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, co)
}

func (s *Service) httpCheckout(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrCheckoutNotFound)
		return
	}
	co, err := s.GetCheckout(r.Context(), storeOf(r), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, co)
}

func (s *Service) httpCancel(w http.ResponseWriter, r *http.Request) {
	_, actor := actorOf(r)
	if err := s.Cancel(r.Context(), storeOf(r), actor); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	s.httpSubscription(w, r)
}

func (s *Service) httpResume(w http.ResponseWriter, r *http.Request) {
	_, actor := actorOf(r)
	if err := s.Resume(r.Context(), storeOf(r), actor); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	s.httpSubscription(w, r)
}

func (s *Service) httpUpdateCard(w http.ResponseWriter, r *http.Request) {
	_, actor := actorOf(r)
	url, err := s.UpdateCard(r.Context(), storeOf(r), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"pay_url": url})
}

func (s *Service) httpProfile(w http.ResponseWriter, r *http.Request) {
	p, err := s.Profile(r.Context(), storeOf(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}

func (s *Service) httpSaveProfile(w http.ResponseWriter, r *http.Request) {
	var p Profile
	if err := httpx.DecodeJSON(w, r, &p, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	_, actor := actorOf(r)
	if err := s.SaveProfile(r.Context(), storeOf(r), p, actor); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	s.httpProfile(w, r)
}

func (s *Service) httpPromo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
		Plan string `json:"plan"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	_, actor := actorOf(r)
	if err := s.ApplyPromo(r.Context(), storeOf(r), in.Code, in.Plan, actor); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	s.httpSubscription(w, r)
}

func (s *Service) httpUsage(w http.ResponseWriter, r *http.Request) {
	u, err := s.Usage(r.Context(), storeOf(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, u)
}

func (s *Service) httpInvoices(w http.ResponseWriter, r *http.Request) {
	list, err := s.Invoices(r.Context(), storeOf(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Service) invoiceArg(w http.ResponseWriter, r *http.Request) (Invoice, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrInvoiceNotFound)
		return Invoice{}, false
	}
	v, err := s.Invoice(r.Context(), storeOf(r), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return v, false
	}
	return v, true
}

func (s *Service) httpInvoice(w http.ResponseWriter, r *http.Request) {
	if v, ok := s.invoiceArg(w, r); ok {
		httpx.WriteJSON(w, http.StatusOK, v)
	}
}

// httpInvoicePDF serves the PDF, or the printable page with ?format=html.
func (s *Service) httpInvoicePDF(w http.ResponseWriter, r *http.Request) {
	v, ok := s.invoiceArg(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("format") == "html" {
		html, err := s.InvoiceHTML(v)
		if err != nil {
			httpx.WriteError(w, r, errs.Internal(err))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		_, _ = w.Write([]byte(html)) //nolint:gosec // our invoice template, escaped by html/template, under a no-script CSP
		return
	}
	pdf, err := s.InvoicePDF(r.Context(), v)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="sooquna-`+v.Number+`.pdf"`)
	_, _ = w.Write(pdf) //nolint:gosec // a PDF Gotenberg rendered from our invoice, sent as a download
}

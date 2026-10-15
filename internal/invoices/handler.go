package invoices

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts Settings > Invoices, the invoices register and the
// order page's invoices.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/invoice-settings", authz.Decl{Permission: authz.SettingsTaxes}, s.httpSettings)
	rt.Put("/invoice-settings", authz.Decl{Permission: authz.SettingsTaxes}, s.httpUpdateSettings)
	rt.Post("/invoice-settings/preview", authz.Decl{Permission: authz.SettingsTaxes, NoAudit: true, Why: "renders a sample, nothing changes"}, s.httpPreview)
	rt.Get("/invoices", authz.Decl{Permission: authz.OrdersView}, s.httpList)
	rt.Get("/invoices/export", authz.Decl{Permission: authz.OrdersView}, s.httpExport)
	rt.Get("/invoices/{id}", authz.Decl{Permission: authz.OrdersView}, s.httpGet)
	rt.Get("/invoices/{id}/pdf", authz.Decl{Permission: authz.OrdersView}, s.httpPDF)
	rt.Get("/orders/{id}/invoices", authz.Decl{Permission: authz.OrdersView}, s.httpOrderInvoices)
	rt.Post("/orders/{id}/invoices", authz.Decl{Permission: authz.OrdersEdit}, s.httpIssue)
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	out, err := s.GetSettings(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in Settings
	if err := httpx.DecodeJSON(w, r, &in, 512<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.UpdateSettings(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// httpPreview renders a template (unsaved) with the store's latest invoice,
// or sample data, as HTML.
func (s *Service) httpPreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Template  string `json:"template"`
		Bilingual bool   `json:"bilingual"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 512<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	st := Settings{Template: in.Template, Custom: in.Template != "", Bilingual: in.Bilingual}
	if err := checkTemplate(cmpOr(in.Template, DefaultTemplate)); err != nil {
		httpx.WriteError(w, r, fieldErr("template", "invalid", "The template has an error: "+err.Error()))
		return
	}
	ctx := r.Context()
	var inv Invoice
	found := false
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		inv, err = scanInvoice(tx.QueryRow(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE i.kind = 'invoice' ORDER BY i.issued_at DESC LIMIT 1`))
		found = err == nil
		if !found {
			sel, serr := seller(ctx, tx)
			if serr == nil {
				inv = sample()
				inv.Seller = sel
				found = true
			}
		}
		return nil
	})
	if !found {
		inv = sample()
	}
	page, err := s.html(inv, st)
	if err != nil {
		httpx.WriteError(w, r, fieldErr("template", "invalid", "The template has an error: "+err.Error()))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"html": page})
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	f, err := filterOf(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.List(r.Context(), f)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func filterOf(r *http.Request) (ListFilter, error) {
	q := r.URL.Query()
	f := ListFilter{Kind: q.Get("kind")}
	if v := q.Get("from"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			return f, errs.Invalid("invalid_date", "Dates are YYYY-MM-DD.")
		}
		f.From = t
	}
	if v := q.Get("to"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			return f, errs.Invalid("invalid_date", "Dates are YYYY-MM-DD.")
		}
		f.To = t.AddDate(0, 0, 1)
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	return f, nil
}

// httpExport is the register as CSV, for accountants: one row per document
// and tax rate.
func (s *Service) httpExport(w http.ResponseWriter, r *http.Request) {
	f, err := filterOf(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	f.Limit = 5000
	list, err := s.List(r.Context(), f)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var buf bytes.Buffer
	buf.WriteString("\ufeff") // Excel reads UTF-8 with a BOM
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"Number", "Type", "Issue date", "Order", "Original invoice", "Customer", "Currency", "Tax rate %", "Taxable amount", "Tax", "Total"})
	for _, inv := range list {
		sign := int64(1)
		if inv.Kind == "credit_note" {
			sign = -1
		}
		for i, row := range inv.Totals.ByRate {
			total := ""
			if i == 0 {
				total = fmtPlain(sign*inv.Totals.Gross, inv.Currency)
			}
			_ = cw.Write([]string{inv.Number, map[string]string{"invoice": "Invoice", "credit_note": "Credit note"}[inv.Kind], inv.IssuedAt.Format("2006-01-02"),
				inv.OrderName, inv.OriginalNumber, inv.Buyer.Name, inv.Currency, row.Rate, fmtPlain(sign*row.Net, inv.Currency), fmtPlain(sign*row.Tax, inv.Currency), total})
		}
	}
	cw.Flush()
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="invoices.csv"`)
	_, _ = w.Write(buf.Bytes())
}

func fmtPlain(minor int64, currency string) string {
	return stripCommas(fmtMoney(minor, currency))
}

func stripCommas(s string) string {
	out := make([]byte, 0, len(s))
	for i := range len(s) {
		if s[i] != ',' {
			out = append(out, s[i])
		}
	}
	return string(out)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpOrderInvoices(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.OrderInvoices(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Service) httpIssue(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Issue(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, out)
}

func (s *Service) httpPDF(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	inv, err := s.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	s.servePDF(w, r, inv)
}

func (s *Service) servePDF(w http.ResponseWriter, r *http.Request, inv Invoice) {
	ctx := r.Context()
	var st Settings
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		st, err = loadSettings(ctx, tx)
		return err
	}); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("format") == "html" { // printing from the browser, previews
		page, err := s.html(inv, st)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:")
		_, _ = w.Write([]byte(page))
		return
	}
	out, err := s.renderPDF(ctx, inv, st)
	if err != nil {
		s.log.ErrorContext(ctx, "invoice PDF", "invoice_id", inv.ID, "error", err)
		httpx.WriteError(w, r, errs.Unavailable("pdf_unavailable", "The PDF couldn't be made right now. Try again in a minute.", err))
		return
	}
	h.Set("Content-Type", "application/pdf")
	h.Set("Content-Disposition", `inline; filename="`+inv.Number+`.pdf"`)
	_, _ = w.Write(out) //nolint:gosec // a PDF rendered by Gotenberg, served with nosniff
}

// StorefrontRoutes mounts the buyer's download, by the order's private token.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Get("/checkouts/{token}/invoices/{id}", s.httpCustomerPDF)
}

func (s *Service) httpCustomerPDF(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	token := chi.URLParam(r, "token")
	if err != nil || token == "" {
		http.NotFound(w, r)
		return
	}
	inv, err := s.forCustomer(r.Context(), token, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.servePDF(w, r, inv)
}

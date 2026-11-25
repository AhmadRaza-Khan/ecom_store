package checkout

// The payment page of a draft order's payment link (specs 13 §4 "send
// invoice", specs-v2/58 payment link): /invoices/<token> on the store's
// address, styled like checkout. The buyer picks an online method and is
// sent to the gateway; payments (12) turns the paid draft into an order.

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// DraftInvoice is what a payment link's page shows (orders, 13).
type DraftInvoice struct {
	ID         uuid.UUID
	Name       string // #D12
	Status     string // open | invoice_sent | completed
	OrderName  string
	OrderToken string // the order status page, once paid
	Currency   string
	Email      string
	Phone      string
	Address    *address.Address // billing (or shipping)
	ShipTo     *address.Address
	Lines      []DraftInvoiceLine
	Subtotal   int64
	Discount   int64
	Shipping   int64
	Tax        int64
	Taxes      bool // taxes included in prices
	Total      int64
	Note       string
}

type DraftInvoiceLine struct {
	Title, VariantTitle, Image string
	Quantity                   int64
	Total                      int64
}

// DraftInvoices loads a payment link's draft by its token.
type DraftInvoices interface {
	InvoiceByToken(ctx context.Context, tx db.TenantTx, token string) (DraftInvoice, error)
}

// SetDraftInvoices wires draft orders' payment links (13).
func (s *Service) SetDraftInvoices(d DraftInvoices) { s.drafts = d }

type invoicePage struct {
	page
	Invoice DraftInvoice
	Methods []PaymentMethod
	Error   string
	GoTo    string // the gateway (the redirect page)
}

func (s *Service) invoicePage(r *http.Request, tx db.TenantTx, token string) (invoicePage, error) {
	ctx := r.Context()
	inv, err := s.drafts.InvoiceByToken(ctx, tx, token)
	if err != nil {
		return invoicePage{}, err
	}
	p := invoicePage{page: s.basePage(r, ""), Invoice: inv}
	p.Token = token // brand.css doesn't depend on the checkout
	p.View.Currency = inv.Currency
	p.View.Email, p.View.Phone = inv.Email, inv.Phone
	if p.View.Settings, err = s.settingsIn(ctx, tx); err != nil {
		return invoicePage{}, err
	}
	if inv.Status == "completed" || s.payments == nil || inv.Total <= 0 {
		return p, nil
	}
	in := MethodsInput{Currency: inv.Currency, Total: inv.Total, RequiresShipping: inv.ShipTo != nil}
	if a := inv.ShipTo; a != nil {
		in.Country = a.CountryCode
	} else if a := inv.Address; a != nil {
		in.Country = a.CountryCode
	}
	ms, err := s.payments.Methods(ctx, tx, in)
	if err != nil {
		return invoicePage{}, err
	}
	for _, m := range ms {
		if m.Kind == "redirect" || m.Kind == "card" || m.Kind == "wallet" { // online only: COD and manual methods aren't a payment link
			p.Methods = append(p.Methods, m)
		}
	}
	return p, nil
}

func (s *Service) httpInvoice(w http.ResponseWriter, r *http.Request) {
	if s.drafts == nil {
		http.NotFound(w, r)
		return
	}
	token := chi.URLParam(r, "token")
	var p invoicePage
	err := s.inStore(r.Context(), func(tx db.TenantTx) error {
		var err error
		p, err = s.invoicePage(r, tx, token)
		return err
	})
	if s.invoiceGone(w, r, err) {
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	switch q := r.URL.Query().Get("payment"); q {
	case "failed", "pending":
		if p.Invoice.Status != "completed" {
			p.PaymentNotice = q
		}
	}
	render(w, "invoice.html", p)
}

// httpInvoicePay starts the payment at the chosen gateway (a plain form
// post: the page has no script).
func (s *Service) httpInvoicePay(w http.ResponseWriter, r *http.Request) {
	if s.drafts == nil || s.payments == nil {
		http.NotFound(w, r)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && !sameHost(o, r.Host) {
		httpx.WriteError(w, r, errs.Forbidden("csrf", "Reload the page and try again."))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		httpx.WriteError(w, r, errs.Invalid("invalid_form", "Reload the page and try again."))
		return
	}
	token, method := chi.URLParam(r, "token"), r.PostForm.Get("payment_method")
	ctx := r.Context()
	var p invoicePage
	var start PaymentStart
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if p, err = s.invoicePage(r, tx, token); err != nil {
			return err
		}
		inv := p.Invoice
		if inv.Status == "completed" {
			return nil
		}
		if !slices.ContainsFunc(p.Methods, func(m PaymentMethod) bool { return m.Handle == method }) {
			p.Error = p.T("invoice.choose")
			return nil
		}
		req := PaymentRequest{DraftOrderID: &inv.ID, Token: token, Method: method, Amount: inv.Total, Currency: inv.Currency, Email: inv.Email,
			Phone: inv.Phone, Locale: p.Lang, Shipping: inv.Shipping, Tax: inv.Tax, Discount: inv.Discount}
		if a := inv.Address; a != nil {
			req.FirstName, req.LastName, req.City, req.State, req.Country, req.Zip = a.FirstName, a.LastName, a.City, a.ProvinceCode, a.CountryCode, a.Zip
			req.Street = a.Address1
			if a.Address2 != "" {
				req.Street += " " + a.Address2
			}
		}
		if a := inv.ShipTo; a != nil {
			req.ShipTo = &PaymentAddress{FirstName: a.FirstName, LastName: a.LastName, Phone: a.Phone, Street: a.Address1, City: a.City,
				Region: a.ProvinceCode, Country: a.CountryCode, Zip: a.Zip}
		}
		for _, l := range inv.Lines {
			unit := int64(0)
			if l.Quantity > 0 {
				unit = l.Total / l.Quantity
			}
			req.Lines = append(req.Lines, PaymentLine{Title: l.Title, Quantity: l.Quantity, UnitPrice: unit, Total: l.Total})
		}
		start, err = s.payments.Start(ctx, tx, req)
		return err
	})
	if s.invoiceGone(w, r, err) {
		return
	}
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) && (e.Kind == errs.KindInvalid || e.Kind == errs.KindConflict || e.Kind == errs.KindPreconditionFailed) {
			p.Error = e.Message
			w.WriteHeader(http.StatusUnprocessableEntity)
			render(w, "invoice.html", p)
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	switch {
	case p.Error != "":
		w.WriteHeader(http.StatusUnprocessableEntity)
		render(w, "invoice.html", p)
	case start.RedirectURL != "":
		// A page that moves on by itself: CSP form-action would stop a
		// redirect from this post to the gateway's address.
		p.GoTo = start.RedirectURL
		render(w, "invoice_redirect.html", p)
	default: // already paid, or settled at once
		http.Redirect(w, r, "/invoices/"+token, http.StatusSeeOther) //nolint:gosec // the token was found in the database
	}
}

func (s *Service) invoiceGone(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil || errs.KindOf(err) != errs.KindNotFound {
		return false
	}
	p := s.basePage(r, "")
	w.WriteHeader(http.StatusNotFound)
	render(w, "invoice_gone.html", p)
	return true
}

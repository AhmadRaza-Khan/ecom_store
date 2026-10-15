package invoices

import "context"

// EInvoiceProvider reports or clears invoices with a tax authority (specs
// 15 §3): KSA ZATCA (FATOORA phase 2), UAE Peppol, … Each document moves
// pending -> submitted -> accepted | rejected; rejections show their
// errors to the merchant and can be retried.
type EInvoiceProvider interface {
	Name() string
	// Submit sends one issued document; it returns the authority's reference.
	Submit(ctx context.Context, inv Invoice) (ref string, accepted bool, errs []string, err error)
}

// RegisterProvider sets the provider for sellers in a country. Countries
// without one issue invoices without e-invoicing (status not_required).
func (s *Service) RegisterProvider(country string, p EInvoiceProvider) { s.providers[country] = p }

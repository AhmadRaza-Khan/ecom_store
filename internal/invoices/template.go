package invoices

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"html"
	"strings"
	"time"

	"github.com/osteele/liquid"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
	"rsc.io/qr"

	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/platform/pdf"
)

// DefaultTemplate is the invoice layout merchants start from (Settings >
// Invoices). The legal content comes from the data; the template only
// decides how it looks.
//
//go:embed default.liquid
var DefaultTemplate string

var engine = liquid.NewEngine()

func checkTemplate(src string) error {
	tpl, err := engine.ParseString(src)
	if err != nil {
		return err
	}
	_, rerr := tpl.Render(escaped(sampleData()).(map[string]any))
	if rerr != nil {
		return rerr
	}
	return nil
}

func countryName(code string) string {
	if reg, err := language.ParseRegion(code); err == nil {
		if n := display.Regions(language.English).Name(reg); n != "" {
			return n
		}
	}
	return code
}

// labels are the printed headings, in English and Arabic.
var labels = map[string][2]string{
	"tax_invoice":            {"Tax invoice", "فاتورة ضريبية"},
	"simplified_tax_invoice": {"Simplified tax invoice", "فاتورة ضريبية مبسطة"},
	"credit_note":            {"Credit note", "إشعار دائن"},
	"number":                 {"Number", "الرقم"},
	"issue_date":             {"Issue date", "تاريخ الإصدار"},
	"supply_date":            {"Date of supply", "تاريخ التوريد"},
	"order":                  {"Order", "الطلب"},
	"original_invoice":       {"Original invoice", "الفاتورة الأصلية"},
	"seller":                 {"Seller", "البائع"},
	"buyer":                  {"Bill to", "العميل"},
	"tax_number":             {"Tax registration number", "الرقم الضريبي"},
	"item":                   {"Item", "البند"},
	"quantity":               {"Qty", "الكمية"},
	"unit_price":             {"Unit price", "سعر الوحدة"},
	"discount":               {"Discount", "الخصم"},
	"net":                    {"Amount before tax", "المبلغ قبل الضريبة"},
	"tax_rate":               {"Tax %", "نسبة الضريبة"},
	"tax":                    {"Tax", "الضريبة"},
	"line_total":             {"Total", "الإجمالي"},
	"total_net":              {"Total before tax", "الإجمالي قبل الضريبة"},
	"total_tax":              {"Total tax", "إجمالي الضريبة"},
	"total_gross":            {"Total including tax", "الإجمالي شامل الضريبة"},
	"total_credited":         {"Total credited", "إجمالي المبلغ الدائن"},
	"paid":                   {"Paid", "المدفوع"},
	"due":                    {"Amount due", "المبلغ المستحق"},
	"tax_summary":            {"Tax summary", "ملخص الضريبة"},
	"rate":                   {"Rate", "النسبة"},
	"taxable":                {"Taxable amount", "المبلغ الخاضع للضريبة"},
	"currency":               {"Currency", "العملة"},
	"page_note":              {"This document was issued electronically.", "صدر هذا المستند إلكترونياً."},
}

func fmtMoney(minor int64, currency string) string {
	m, err := money.New(minor, currency)
	if err != nil {
		return ""
	}
	d := m.Decimal()
	neg := strings.HasPrefix(d, "-")
	d = strings.TrimPrefix(d, "-")
	whole, frac, _ := strings.Cut(d, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if frac != "" {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

// data is what the template sees: formatted values, never raw amounts to
// reformat (the figures are the issued ones).
func data(inv Invoice, bilingual bool, qrURI string) map[string]any {
	cur := inv.Currency
	f := func(v int64) string { return fmtMoney(v, cur) }
	lines := make([]map[string]any, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		lines = append(lines, map[string]any{"title": l.Title, "detail": l.Detail, "quantity": l.Quantity, "unit_price": f(l.UnitPrice),
			"discount": f(l.Discount), "has_discount": l.Discount != 0, "net": f(l.Net), "tax_rate": l.TaxRate, "tax": f(l.Tax), "gross": f(l.Gross)})
	}
	rates := make([]map[string]any, 0, len(inv.Totals.ByRate))
	for _, r := range inv.Totals.ByRate {
		rates = append(rates, map[string]any{"rate": r.Rate, "net": f(r.Net), "tax": f(r.Tax)})
	}
	party := func(p Party) map[string]any {
		return map[string]any{"name": p.Name, "name_lines": strings.Split(p.Name, "\n"), "address": p.Address, "country": countryName(p.Country),
			"tax_number": p.TaxNumber, "email": p.Email, "phone": p.Phone}
	}
	en, ar := map[string]string{}, map[string]string{}
	for k, v := range labels {
		en[k], ar[k] = v[0], v[1]
	}
	title := "tax_invoice"
	switch {
	case inv.Kind == "credit_note":
		title = "credit_note"
	case inv.Type == "simplified" && inv.Seller.Country == "SA":
		title = "simplified_tax_invoice"
	}
	return map[string]any{
		"invoice": map[string]any{"id": inv.ID.String(), "number": inv.Number, "kind": inv.Kind, "is_credit_note": inv.Kind == "credit_note", "type": inv.Type,
			"title_key": title, "title": en[title], "title_ar": ar[title], "issued_at": inv.IssuedAt.Format("2 Jan 2006, 15:04 MST"),
			"issue_date": inv.IssuedAt.Format("2006-01-02"), "supply_date": inv.SupplyDate, "order_name": inv.OrderName, "original_number": inv.OriginalNumber,
			"currency": cur, "notes": inv.Notes, "notes_lines": strings.Split(strings.TrimSpace(inv.Notes), "\n"), "hash": inv.Hash, "qr_code": qrURI},
		"seller": party(inv.Seller), "buyer": party(inv.Buyer), "lines": lines,
		"totals": map[string]any{"net": f(inv.Totals.Net), "discount": f(inv.Totals.Discount), "has_discount": inv.Totals.Discount != 0, "tax": f(inv.Totals.Tax),
			"gross": f(inv.Totals.Gross), "paid": f(inv.Totals.Paid), "due": f(inv.Totals.Due), "has_due": inv.Totals.Due > 0, "by_rate": rates},
		"en": en, "ar": ar, "bilingual": bilingual,
	}
}

// sampleData previews a template before any invoice exists.
func sampleData() map[string]any { return data(sample(), true, "") }

func sample() Invoice {
	return Invoice{Kind: "invoice", Number: "INV-2026-000001", OrderName: "#1001", Type: "simplified", IssuedAt: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC),
		SupplyDate: "2026-10-15", Currency: "QAR", Seller: Party{Name: "Your store", Address: []string{"Building 12, Street 950", "Doha", "Qatar"}, Country: "QA",
			TaxNumber: "123456789", Email: "hello@example.com"},
		Buyer: Party{Name: "Noor Hassan", Address: []string{"Villa 7, Al Waab", "Doha", "Qatar"}, Country: "QA", Email: "noor@example.com"},
		Lines: []Line{{Title: "Linen shirt", Detail: "M / White", Quantity: 2, UnitPrice: 15000, Net: 30000, TaxRate: "0", Gross: 30000},
			{Title: "Standard", Detail: "Shipping", Quantity: 1, UnitPrice: 1500, Net: 1500, TaxRate: "0", Gross: 1500}},
		Totals: Totals{Net: 31500, Gross: 31500, Paid: 31500, ByRate: []TaxRow{{Rate: "0", Net: 31500}}}, Notes: "Thank you for shopping with us."}
}

// zatcaQR is the QR code KSA requires on tax invoices (ZATCA): base64 of
// TLV fields — seller name, VAT number, timestamp, total with VAT, VAT.
func zatcaQR(inv Invoice) string {
	var b bytes.Buffer
	tlv := func(tag byte, v string) {
		if len(v) > 255 {
			v = v[:255]
		}
		b.WriteByte(tag)
		b.WriteByte(byte(len(v))) //nolint:gosec // at most 255: cut above
		b.WriteString(v)
	}
	m := func(v int64) string {
		mm, _ := money.New(v, inv.Currency)
		return mm.Decimal()
	}
	tlv(1, strings.ReplaceAll(inv.Seller.Name, "\n", " "))
	tlv(2, inv.Seller.TaxNumber)
	tlv(3, inv.IssuedAt.UTC().Format("2006-01-02T15:04:05Z"))
	tlv(4, m(inv.Totals.Gross))
	tlv(5, m(inv.Totals.Tax))
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// qrDataURI is a QR code image for the template.
func qrDataURI(text string) string {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(c.PNG())
}

// html renders a document with the store's template.
func (s *Service) html(inv Invoice, st Settings) (string, error) {
	src := DefaultTemplate
	if st.Custom && st.Template != "" {
		src = st.Template
	}
	tpl, err := engine.ParseString(src)
	if err != nil {
		return "", err
	}
	qrURI := ""
	if inv.Seller.Country == "SA" && inv.Seller.TaxNumber != "" { // ZATCA requires it
		qrURI = qrDataURI(zatcaQR(inv))
	}
	out, rerr := tpl.Render(escaped(data(inv, st.Bilingual, qrURI)).(map[string]any))
	if rerr != nil {
		return "", rerr
	}
	return lockDown(string(out)), nil
}

// escaped HTML-escapes every value the template prints (names, addresses
// and notes come from customers and staff).
func escaped(v any) any {
	switch x := v.(type) {
	case string:
		return html.EscapeString(x)
	case []string:
		out := make([]string, len(x))
		for i, s := range x {
			out[i] = html.EscapeString(s)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(x))
		for k, s := range x {
			out[k] = html.EscapeString(s)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = escaped(e)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, e := range x {
			out[i] = escaped(e).(map[string]any)
		}
		return out
	}
	return v
}

// lockDown stops the page from loading anything (the PDF renderer is a
// browser on our network): inline styles and data: images only.
const pageCSP = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:">`

func lockDown(page string) string {
	if i := strings.Index(strings.ToLower(page), "<head>"); i >= 0 {
		return page[:i+6] + pageCSP + page[i+6:]
	}
	return "<!doctype html><html><head>" + pageCSP + "</head><body>" + page + "</body></html>"
}

// renderPDF turns a document into a PDF (Gotenberg's Chromium shapes Arabic).
func (s *Service) renderPDF(ctx context.Context, inv Invoice, st Settings) ([]byte, error) {
	page, err := s.html(inv, st)
	if err != nil {
		return nil, err
	}
	if s.cfg.GotenbergURL == "" {
		return nil, errors.New("PDF rendering isn't configured")
	}
	return pdf.New(s.cfg.GotenbergURL).Render(ctx, page)
}

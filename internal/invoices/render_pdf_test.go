package invoices

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRenderPDF writes a sample invoice PDF when INVOICE_PDF_OUT and
// GOTENBERG_URL are set (a manual visual check of Arabic shaping).
func TestRenderPDF(t *testing.T) {
	out, url := os.Getenv("INVOICE_PDF_OUT"), os.Getenv("GOTENBERG_URL")
	if out == "" || url == "" {
		t.Skip("set INVOICE_PDF_OUT and GOTENBERG_URL")
	}
	s := &Service{cfg: Config{GotenbergURL: url}}
	inv := sample()
	inv.Seller = Party{Name: "متجر الساحل للتجارة\nSahil Trading", Address: []string{"Building 12, Street 950", "Riyadh", "Saudi Arabia"}, Country: "SA", TaxNumber: "310122393500003"}
	inv.Buyer.Name = "نور حسن"
	inv.Lines[0].Title = "قميص كتان"
	inv.Totals.Tax, inv.Totals.Gross = 4725, 36225
	inv.Lines[0].TaxRate, inv.Lines[0].Tax = "15", 4500
	pdf, err := s.renderPDF(t.Context(), inv, Settings{Bilingual: true})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(out, pdf, 0o600))
}

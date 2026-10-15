package invoices

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/orders"
)

func TestOrderLinesTaxInclusive(t *testing.T) {
	// UAE: 5% included. Shirt 105.00 x2 (10.00 tax), shipping 21.00 (1.00 tax).
	o := orders.Order{Summary: orders.Summary{Currency: "AED", Total: "231.00"}, TaxesIncluded: true, TotalShipping: "21.00",
		ShippingLine: json.RawMessage(`{"title":"Standard","tax":100}`), TotalReceived: "231.00", TotalRefunded: "0.00",
		Lines: []orders.Line{{ID: uuid.New(), Title: "Shirt", Quantity: 2, Price: "105.00", TotalDiscount: "0.00", Total: "210.00", Tax: "10.00",
			TaxLines: json.RawMessage(`[{"rate_percent":"5","amount":1000}]`)}}}
	lines, tot := orderLines(o)
	require.Len(t, lines, 2)
	assert.Equal(t, int64(10000), lines[0].UnitPrice, "100.00 before tax")
	assert.Equal(t, int64(20000), lines[0].Net)
	assert.Equal(t, "5", lines[0].TaxRate)
	assert.Equal(t, int64(2000), lines[1].Net)
	assert.Equal(t, "5", lines[1].TaxRate)
	assert.Equal(t, int64(23100), tot.Gross)
	assert.Equal(t, int64(1100), tot.Tax)
	assert.Equal(t, tot.Gross, tot.Net+tot.Tax)
	require.Len(t, tot.ByRate, 1)
	assert.Equal(t, int64(22000), tot.ByRate[0].Net)
}

func TestZatcaQR(t *testing.T) {
	inv := Invoice{Currency: "SAR", IssuedAt: time.Date(2026, 10, 15, 9, 30, 0, 0, time.UTC),
		Seller: Party{Name: "Sahil Trading", TaxNumber: "310122393500003"}, Totals: Totals{Gross: 115000, Tax: 15000}}
	raw, err := base64.StdEncoding.DecodeString(zatcaQR(inv))
	require.NoError(t, err)
	var fields []string
	for i := 0; i < len(raw); {
		tag, n := raw[i], int(raw[i+1])
		assert.Equal(t, byte(len(fields)+1), tag)
		fields = append(fields, string(raw[i+2:i+2+n]))
		i += 2 + n
	}
	assert.Equal(t, []string{"Sahil Trading", "310122393500003", "2026-10-15T09:30:00Z", "1150.00", "150.00"}, fields)
	assert.True(t, strings.HasPrefix(qrDataURI(zatcaQR(inv)), "data:image/png;base64,"))
}

func TestTemplateEscapesAndLocksDown(t *testing.T) {
	s := &Service{}
	inv := sample()
	inv.Buyer.Name = `<img src="http://169.254.169.254/x">`
	page, err := s.html(inv, Settings{Bilingual: true})
	require.NoError(t, err)
	assert.NotContains(t, page, `<img src="http://169.254`)
	assert.Contains(t, page, "&lt;img")
	assert.Contains(t, page, "default-src 'none'")
	assert.Contains(t, page, "فاتورة ضريبية")
	assert.Contains(t, page, "315.00")
	assert.NoError(t, checkTemplate(DefaultTemplate))
	assert.Error(t, checkTemplate("{% for %}"))
}

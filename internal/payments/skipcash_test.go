package payments

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ecom-platform/ecom/internal/checkout"
)

// The signature matches SkipCash's Node reference implementation
// (crypto.createHmac("sha256", secret).update("Key=value,…").digest("base64")),
// including leaving empty fields out.
func TestSkipCashSignature(t *testing.T) {
	fields := [][2]string{{"Uid", "2f1c0d3e-1111-4a2b-9c3d-0e1f2a3b4c5d"}, {"KeyId", "key-1"}, {"Amount", "115.00"}, {"FirstName", "Noor"},
		{"LastName", "Hassan"}, {"Phone", "+97455551234"}, {"Email", "noor@example.com"}, {"Street", "West Bay"}, {"City", "Doha"},
		{"State", "Doha"}, {"Country", "QA"}, {"PostalCode", "00000"}, {"TransactionId", "attempt-1"}}
	assert.Equal(t, "m2SqzWi3Yl0D+YMCbgyMz7r0BydsMFF8X931Lzb/6s4=", signature("secret-xyz", fields))
	fields[5][1] = "" // no phone
	assert.Equal(t, "oCnwl/HosW9kaxvIelRMUlvww1J1VF+Eeosm80SURDQ=", signature("secret-xyz", fields))
}

func TestCODRules(t *testing.T) {
	in := checkout.MethodsInput{Currency: "QAR", Total: 50000}
	m, ok := codMethod(CODSettings{FeeType: "percent", Fee: "2.5"}, in)
	assert.True(t, ok)
	assert.Equal(t, int64(1250), m.Fee, "2.5% of 500.00")
	_, ok = codMethod(CODSettings{MaxTotal: "400"}, in)
	assert.False(t, ok, "above the COD maximum")
	_, ok = codMethod(CODSettings{MinTotal: "600"}, in)
	assert.False(t, ok, "below the minimum")
	m, _ = codMethod(CODSettings{FeeType: "fixed", Fee: "1.500"}, checkout.MethodsInput{Currency: "KWD", Total: 10000})
	assert.Equal(t, int64(1500), m.Fee, "3-decimal currencies")
	assert.Equal(t, "••••cret", mask("key-secret"))
}

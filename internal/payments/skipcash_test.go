package payments

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/checkout"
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

// SkipCash's State takes at most 2 characters; Qatar addresses have none,
// so the municipality's code stands in.
func TestSkipCashStateCode(t *testing.T) {
	assert.Equal(t, "DA", stateCode("", "Doha", "QA"))
	assert.Equal(t, "RA", stateCode("", "al rayyan", "QA"))
	assert.Equal(t, "DA", stateCode("Doha", "Somewhere", "QA"))
	assert.Equal(t, "MA", stateCode("ma", "Muscat", "OM"))
	assert.Equal(t, "RI", stateCode("Riyadh Province", "Riyadh", "SA"))
}

// SkipCash's payment detail can pad the amount ("19.000" for QAR 19,
// manual 2.2.2); a paid payment must still match its order.
func TestSameAmountIgnoresPaddedDecimals(t *testing.T) {
	for _, c := range []struct {
		dec  string
		want int64
		ok   bool
	}{
		{"19.000", 1900, true}, {"19", 1900, true}, {"19.5", 1950, true}, {"15.25", 1525, true}, {"50.00", 5000, true},
		{"19.001", 1900, false}, {"19.000", 1901, false}, {"190.00", 1900, false}, {"", 0, false},
	} {
		assert.Equal(t, c.ok, sameAmount(c.dec, "QAR", c.want), c.dec)
	}
	assert.True(t, sameAmount("1.5000", "KWD", 1500), "3-decimal currencies")
}

// Every field fits SkipCash's limits (manual 2.1), and the signature is
// over exactly what's sent.
func TestSkipCashCreateFitsFieldLimits(t *testing.T) {
	var body map[string]string
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(raw, &body))
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"resultObj":{"id":"f0f18db8-ae45-4be2-a155-9f7f0714874b","payUrl":"https://pay.example/x"},"hasError":false}`))
	}))
	defer srv.Close()
	g := &SkipCash{HTTP: srv.Client(), SandboxURL: srv.URL, LiveURL: srv.URL}
	long := strings.Repeat("ب", 70)
	_, err := g.Create(t.Context(), Creds{"key_id": "key-1", "key_secret": "secret-xyz"}, true, Payment{
		AttemptID: "2f1c0d3e-1111-4a2b-9c3d-0e1f2a3b4c5d", Amount: 11550, Currency: "QAR", FirstName: long, LastName: "Hassan",
		Phone: "+974 5555-1234 (mobile)", Email: "noor@example.com",
		Street: "Building 12, Street 340, Zone 66, Al Waab, near the big roundabout, flat 4", City: "Doha", Country: "qa",
	})
	require.NoError(t, err)
	limits := map[string]int{"firstName": 60, "lastName": 60, "phone": 15, "email": 255, "street": 60, "city": 50, "state": 2,
		"country": 2, "postalCode": 10, "transactionId": 40}
	for k, n := range limits {
		assert.LessOrEqual(t, len([]rune(body[k])), n, k)
	}
	assert.Equal(t, "+974555512", body["phone"][:10], "spaces, dashes and brackets dropped")
	assert.Equal(t, "QA", body["country"])
	assert.Equal(t, "115.50", body["amount"])
	assert.Equal(t, signature("secret-xyz", [][2]string{{"Uid", body["uid"]}, {"KeyId", "key-1"}, {"Amount", body["amount"]},
		{"FirstName", body["firstName"]}, {"LastName", body["lastName"]}, {"Phone", body["phone"]}, {"Email", body["email"]},
		{"Street", body["street"]}, {"City", body["city"]}, {"State", body["state"]}, {"Country", body["country"]},
		{"PostalCode", body["postalCode"]}, {"TransactionId", body["transactionId"]}}), auth)
}

// The webhook signature follows the manual's field order and leaves empty
// fields (here transactionId and custom1, sent as null) out.
func TestSkipCashWebhookSignature(t *testing.T) {
	body := []byte(`{"paymentId":"c6409932-9c11-461b-b508-cb094d7db4f6","amount":"11.00","statusId":2,"transactionId":null,"custom1":null,"visaId":"6251217598876165804006"}`)
	sig := signature("hook-key", [][2]string{{"PaymentId", "c6409932-9c11-461b-b508-cb094d7db4f6"}, {"Amount", "11.00"}, {"StatusId", "2"},
		{"VisaId", "6251217598876165804006"}})
	ev, err := NewSkipCash().Webhook(Creds{"webhook_key": "hook-key"}, http.Header{"Authorization": {sig}}, body)
	require.NoError(t, err)
	assert.True(t, ev.SigOK)
	assert.Equal(t, "c6409932-9c11-461b-b508-cb094d7db4f6", ev.Ref)
	ev, _ = NewSkipCash().Webhook(Creds{"webhook_key": "other-key"}, http.Header{"Authorization": {sig}}, body)
	assert.False(t, ev.SigOK, "signed with the wrong key")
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

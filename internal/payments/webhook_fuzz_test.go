package payments

import (
	"net/http"
	"testing"
)

// Payment webhooks are public URLs: anyone can post anything to them. For
// every provider, a request not signed with the merchant's secret is never
// taken as signed (a signed result is trusted without asking the provider,
// specs 12), and no input crashes the parser (specs 37 §1).
func FuzzWebhookSignatures(f *testing.F) {
	for _, s := range []struct{ body, sig string }{
		{`{"paymentId":"c6409932-9c11-461b-b508-cb094d7db4f6","amount":"11.00","statusId":2,"transactionId":null,"custom1":null,"visaId":"6251217598876165804006"}`, "cU+MjEd02vqPcGlfq6GyIlkFm9Ug3lzqrmpTuyAZpiE="},
		{`{"id":"chg_TS02A1520231138Pj452811515","status":"CAPTURED","amount":10,"currency":"QAR","reference":{"order":"o1"}}`, "deadbeef"},
		{`{"EventType":1,"Data":{"InvoiceId":123,"TransactionStatus":"SUCCESS"}}`, "c2lnbmF0dXJl"},
		{`{"order_id":"o1","event_type":"order_approved"}`, "eyJhbGciOiJIUzI1NiJ9.e30.x"},
		{`ORDERID=1&RESPCODE=1&checksumhash=abc`, "abc"},
		{`{"id":"p1","status":"authorized"}`, ""},
		{`not json`, "x"}, {``, ``},
	} {
		f.Add(s.body, s.sig)
	}
	creds := Creds{"client_id": "client-1", "key_id": "key-1", "key_secret": "secret-key-xyz", "webhook_key": "webhook-key-xyz",
		"secret_key": "sk_test_xyz", "api_key": "api-key-xyz", "merchant_id": "m1", "notification_token": "token-xyz",
		"secret": "secret-xyz", storeCurrency: "QAR"}
	gateways := map[string]Gateway{ProviderSkipCash: NewSkipCash(), ProviderSadad: NewSadad(), ProviderTap: NewTap(),
		ProviderMyFatoorah: NewMyFatoorah(), ProviderPayLater: NewPayLater(), ProviderTabby: NewTabby(), ProviderTamara: NewTamara()}
	f.Fuzz(func(t *testing.T, body, sig string) {
		h := http.Header{}
		for _, k := range []string{"Authorization", "Hashstring", "MyFatoorah-Signature", "X-Signature", "Signature", "X-Tamara-Token"} {
			h.Set(k, sig)
		}
		for name, g := range gateways {
			wh, ok := g.(webhooker)
			if !ok {
				continue
			}
			ev, err := wh.Webhook(creds, h, []byte(body))
			if err != nil {
				continue
			}
			if ev.SigOK {
				t.Fatalf("%s: an unsigned request passed as signed: body %q, signature %q", name, body, sig)
			}
		}
	})
}

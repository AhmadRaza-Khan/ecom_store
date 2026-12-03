package payments

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The provider list the App Store shows (specs-v2/43) and the small parts
// of the pay-later gateways the flows don't reach.
func TestGatewayCatalog(t *testing.T) {
	s := &Service{gateways: map[string]Gateway{ProviderTap: NewTap(), ProviderSkipCash: NewSkipCash(), ProviderTabby: NewTabby(), ProviderTamara: NewTamara()}}
	var names []string
	for _, g := range s.Gateways() {
		names = append(names, g.Provider)
	}
	assert.Equal(t, []string{ProviderSkipCash, ProviderTap, ProviderTabby, ProviderTamara}, names, "in Settings › Payments' order, only those present")
	assert.Equal(t, s.Gateways(), s.Catalog())
	assert.Empty(t, (&Service{}).Gateways())
	assert.NotNil(t, (&Service{}).Gateways(), "an empty list, not null")
}

func TestPayLaterHelpers(t *testing.T) {
	id := "0b8f1c3e-2d4a-4f6b-9c1e-7a5d3b2f1e0c"

	tabby := NewTabby()
	ref, st := tabby.ReturnRef(httptest.NewRequestWithContext(t.Context(), "GET", "/r?payment_id="+id, nil), nil)
	assert.Equal(t, id, ref)
	assert.Nil(t, st)
	ref, _ = tabby.ReturnRef(httptest.NewRequestWithContext(t.Context(), "GET", "/r?payment_id=../etc", nil), nil)
	assert.Empty(t, ref, "only ids")
	assert.NoError(t, tabby.Check(Creds{}, true))
	assert.NoError(t, tabby.Check(Creds{"secret_key": "sk_test_1"}, true))
	assert.Error(t, tabby.Check(Creds{"secret_key": "sk_live"}, true))
	assert.Error(t, tabby.Check(Creds{"secret_key": "sk_test_1"}, false))

	tamara := NewTamara()
	ref, st = tamara.ReturnRef(httptest.NewRequestWithContext(t.Context(), "GET", "/r?orderId="+id+"&paymentStatus=approved", nil), nil)
	assert.Equal(t, id, ref)
	assert.Nil(t, st)
	ref, _ = tamara.ReturnRef(httptest.NewRequestWithContext(t.Context(), "GET", "/r", nil), nil)
	assert.Empty(t, ref)
	assert.NoError(t, tamara.Check(Creds{}, false))
	assert.Equal(t, tamara.SandboxURL, tamara.base(true))
	assert.Equal(t, tamara.LiveURL, tamara.base(false))

	assert.Equal(t, "payments.reconcile", ReconcileArgs{}.Kind())
	assert.Equal(t, "tap: declined", (&GatewayError{Provider: "tap", Code: "declined", Message: "declined"}).Error())
	assert.Equal(t, "tap unreachable: boom", (&netError{provider: "tap", err: errors.New("boom")}).Error())
}

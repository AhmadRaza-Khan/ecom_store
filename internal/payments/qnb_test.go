package payments

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestQNBGatewayAddress(t *testing.T) {
	g := NewQNB()
	for in, want := range map[string]string{
		"https://qnb.gateway.mastercard.com":      "https://qnb.gateway.mastercard.com",
		"qnb.gateway.mastercard.com":              "https://qnb.gateway.mastercard.com",
		"https://test-gateway.mastercard.com/":    "https://test-gateway.mastercard.com",
		"https://QNBQatar.Gateway.Mastercard.com": "https://qnbqatar.gateway.mastercard.com",
	} {
		got, err := g.qnbHost(in)
		assert.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	// Only Mastercard Gateway hosts, over https, with nothing else in the address.
	for _, in := range []string{"", "http://qnb.gateway.mastercard.com", "https://evil.com", "https://gateway.mastercard.com.evil.com",
		"https://qnb.gateway.mastercard.com:8443", "https://user:pw@qnb.gateway.mastercard.com", "https://qnb.gateway.mastercard.com/api",
		"https://www.mastercard.com", "https://169.254.169.254", "https://qnb.gateway.mastercard.com?x=1"} {
		_, err := g.qnbHost(in)
		assert.Error(t, err, in)
	}
}

func TestQNBCheck(t *testing.T) {
	g := NewQNB()
	ok := Creds{"merchant_id": "TEST123456", "api_password": "x", "gateway_url": "https://test-gateway.mastercard.com"}
	assert.NoError(t, g.Check(ok, true))
	assert.Error(t, g.Check(ok, false), "a test merchant ID needs test mode")
	live := Creds{"merchant_id": "123456", "gateway_url": "https://qnb.gateway.mastercard.com"}
	assert.NoError(t, g.Check(live, false))
	assert.Error(t, g.Check(live, true), "test mode needs a TEST merchant ID")
	assert.Error(t, g.Check(Creds{"merchant_id": "12 34"}, false))
	assert.Error(t, g.Check(Creds{"gateway_url": "https://example.com"}, false))
	assert.NoError(t, g.Check(Creds{}, false), "blank fields are checked when turning it on")
}

func TestQNBState(t *testing.T) {
	for status, want := range map[string]string{"CAPTURED": "paid", "PARTIALLY_REFUNDED": "paid", "AUTHORIZED": "authorized", "CANCELLED": "cancelled",
		"FAILED": "failed", "DECLINED": "failed", "AUTHENTICATION_UNSUCCESSFUL": "failed", "AUTHENTICATION_INITIATED": "pending", "": "pending"} {
		assert.Equal(t, want, qnbState(status, "SUCCESS"), status)
	}
	assert.Equal(t, "failed", qnbState("", "FAILURE"))
}

package mailer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSMTP2GO(t *testing.T) {
	var got smtp2goRequest
	status, resp := http.StatusOK, `{"request_id":"r1","data":{"succeeded":1,"failed":0,"email_id":"e1"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "secret-key", r.Header.Get("X-Smtp2go-Api-Key"))
		raw, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(raw, &got))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	defer srv.Close()

	m, err := NewSMTP2GO("secret-key", &mail.Address{Name: "Sooquna-shop", Address: "noreply@example.com"})
	require.NoError(t, err)
	m.URL = srv.URL
	ctx := context.Background()

	id, err := m.Send(ctx, Message{To: "Sara <sara@mail.sooquna.com>", Subject: "مرحبا", Text: "t", HTML: "<p>h</p>",
		Headers: map[string]string{"Reply-To": "help@example.com"}})
	require.NoError(t, err)
	assert.Equal(t, "e1", id, "provider id returned for webhook matching")
	assert.Equal(t, `"Sooquna-shop" <noreply@example.com>`, got.Sender)
	assert.Equal(t, []string{`"Sara" <sara@mail.sooquna.com>`}, got.To)
	assert.Equal(t, "مرحبا", got.Subject)
	assert.Equal(t, []smtp2goHeader{{"Reply-To", "help@example.com"}}, got.CustomHeaders)

	status, resp = http.StatusBadRequest, `{"request_id":"r2","data":{"error":"Sender not verified","error_code":"E_ApiResponseCodes.NON_VERIFIED_SENDER"}}`
	_, err = m.Send(ctx, Message{To: "a@mail.sooquna.com", Subject: "s", Text: "t"})
	assert.True(t, errors.Is(err, ErrPermanent), "%v", err)
	assert.Contains(t, err.Error(), "Sender not verified")

	status, resp = http.StatusServiceUnavailable, `{}`
	_, err = m.Send(ctx, Message{To: "a@mail.sooquna.com", Subject: "s", Text: "t"})
	assert.Error(t, err)
	assert.False(t, errors.Is(err, ErrPermanent), "5xx is retried")

	_, err = m.Send(ctx, Message{To: "not an address"})
	assert.True(t, errors.Is(err, ErrPermanent))
}

func TestNewSelectsProvider(t *testing.T) {
	_, p, err := New(Config{SMTP2GOKey: "k", SMTP2GOSender: "noreply@example.com"})
	require.NoError(t, err)
	assert.Equal(t, "smtp2go", p)
	_, p, err = New(Config{SMTP: SMTPConfig{Host: "localhost", Port: 1025, From: "x <x@example.com>"}})
	require.NoError(t, err)
	assert.Equal(t, "smtp", p)
	_, _, err = New(Config{SMTP2GOKey: "k", SMTP2GOSender: "Sooquna-shop"})
	assert.Error(t, err, "sender must be an address")
}

package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"time"
)

// SMTP2GO sends through the SMTP2GO HTTP API (preferred over SMTP, specs 00 §6).
type SMTP2GO struct {
	apiKey string
	from   *mail.Address
	client *http.Client
	URL    string
}

// ErrPermanent marks failures that retrying will not fix (bad recipient,
// unverified sender, invalid key); jobs should stop retrying.
var ErrPermanent = errors.New("mailer: permanent failure")

func NewSMTP2GO(apiKey string, from *mail.Address) (*SMTP2GO, error) {
	if apiKey == "" {
		return nil, errors.New("mailer: SMTP2GO_API_KEY is empty")
	}
	return &SMTP2GO{apiKey: apiKey, from: from, client: &http.Client{Timeout: 20 * time.Second},
		URL: "https://api.smtp2go.com/v3/email/send"}, nil
}

type smtp2goHeader struct {
	Header string `json:"header"`
	Value  string `json:"value"`
}

type smtp2goRequest struct {
	Sender        string          `json:"sender"`
	To            []string        `json:"to"`
	Subject       string          `json:"subject"`
	TextBody      string          `json:"text_body"`
	HTMLBody      string          `json:"html_body,omitempty"`
	CustomHeaders []smtp2goHeader `json:"custom_headers,omitempty"`
}

type smtp2goResponse struct {
	RequestID string `json:"request_id"`
	Data      struct {
		Succeeded int      `json:"succeeded"`
		Failed    int      `json:"failed"`
		Failures  []string `json:"failures"`
		Error     string   `json:"error"`
		ErrorCode string   `json:"error_code"`
		EmailID   string   `json:"email_id"`
	} `json:"data"`
}

func (s *SMTP2GO) Send(ctx context.Context, m Message) (string, error) {
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return "", fmt.Errorf("%w: recipient: %w", ErrPermanent, err)
	}
	if Reserved(to.Address) {
		// Sample data, seeded dev users and tests: never leaves the building.
		return "", fmt.Errorf("%w: %s is a reserved address (RFC 2606), not sent", ErrPermanent, to.Address)
	}
	sender := s.from
	if m.FromName != "" {
		sender = &mail.Address{Name: m.FromName, Address: s.from.Address}
	}
	body := smtp2goRequest{Sender: sender.String(), To: []string{to.String()}, Subject: m.Subject,
		TextBody: m.Text, HTMLBody: m.HTML}
	if m.ReplyTo != "" {
		body.CustomHeaders = append(body.CustomHeaders, smtp2goHeader{Header: "Reply-To", Value: m.ReplyTo})
	}
	for k, v := range m.Headers {
		body.CustomHeaders = append(body.CustomHeaders, smtp2goHeader{Header: k, Value: v})
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Smtp2go-Api-Key", s.apiKey)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("mailer: smtp2go: %w", err) // network: retry
	}
	defer resp.Body.Close()
	var out smtp2goResponse
	_ = json.NewDecoder(resp.Body).Decode(&out)

	switch {
	case resp.StatusCode == http.StatusOK && out.Data.Succeeded > 0:
		return out.Data.EmailID, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return "", fmt.Errorf("mailer: smtp2go: status %d (retrying)", resp.StatusCode)
	default:
		msg := out.Data.Error
		if msg == "" && len(out.Data.Failures) > 0 {
			msg = out.Data.Failures[0]
		}
		return "", fmt.Errorf("%w: smtp2go status %d %s: %s (request %s)", ErrPermanent, resp.StatusCode, out.Data.ErrorCode, msg, out.RequestID)
	}
}

// Config selects and configures the provider.
type Config struct {
	Provider      string `env:"MAIL_PROVIDER"` // smtp2go | smtp; default: smtp2go when a key is set
	FromName      string `env:"MAIL_FROM_NAME" envDefault:"Sooquna"`
	SMTP2GOKey    string `env:"SMTP2GO_API_KEY"`
	SMTP2GOSender string `env:"SMTP2GO_SENDER"` // verified sender address
	SMTP          SMTPConfig
}

// New builds the configured provider.
func New(c Config) (Mailer, string, error) {
	provider := c.Provider
	if provider == "" {
		provider = "smtp"
		if c.SMTP2GOKey != "" {
			provider = "smtp2go"
		}
	}
	switch provider {
	case "smtp2go":
		addr, err := mail.ParseAddress(c.SMTP2GOSender)
		if err != nil {
			return nil, "", fmt.Errorf("mailer: SMTP2GO_SENDER must be the verified sender address: %w", err)
		}
		addr.Name = c.FromName
		m, err := NewSMTP2GO(c.SMTP2GOKey, addr)
		return m, provider, err
	case "smtp":
		m, err := NewSMTP(c.SMTP)
		return m, provider, err
	default:
		return nil, "", fmt.Errorf("mailer: unknown MAIL_PROVIDER %q", provider)
	}
}

// Package mailer sends transactional email. Module 23 adds the SMTP2GO HTTP API
// provider, templates and delivery tracking; this is the provider interface plus
// an SMTP implementation (Mailpit locally, SMTP2GO's SMTP relay as fallback).
package mailer

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/sooquna/sooquna/internal/platform/crypto"
)

type Message struct {
	// FromName overrides the display name of the (verified) sender address,
	// e.g. the store name for store emails.
	FromName string
	ReplyTo  string
	To       string
	Subject  string
	Text     string
	HTML     string
	// Headers are extra headers, e.g. List-Unsubscribe or Reply-To.
	Headers map[string]string
}

// Mailer sends a message and returns the provider's message id (used to match
// delivery/bounce webhooks back to the message log).
type Mailer interface {
	Send(ctx context.Context, m Message) (string, error)
}

type SMTPConfig struct {
	Host     string `env:"SMTP_HOST" envDefault:"localhost"`
	Port     int    `env:"SMTP_PORT" envDefault:"51025"`
	Username string `env:"SMTP_USERNAME"`
	Password string `env:"SMTP_PASSWORD"`
	From     string `env:"MAIL_FROM" envDefault:"Sooquna <no-reply@sooquna.test>"`
	// StartTLS is required whenever credentials are configured.
	StartTLS bool `env:"SMTP_STARTTLS" envDefault:"false"`
}

type SMTP struct {
	cfg  SMTPConfig
	from *mail.Address
}

func NewSMTP(cfg SMTPConfig) (*SMTP, error) {
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("mailer: MAIL_FROM: %w", err)
	}
	if cfg.Username != "" && !cfg.StartTLS {
		return nil, errors.New("mailer: refusing to send SMTP credentials without STARTTLS")
	}
	return &SMTP{cfg: cfg, from: from}, nil
}

func (s *SMTP) Send(ctx context.Context, m Message) (string, error) {
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return "", fmt.Errorf("%w: recipient: %w", ErrPermanent, err)
	}
	msgID := crypto.NewToken() + "@" + domainOf(s.from.Address)
	raw, err := s.build(to, m, msgID)
	if err != nil {
		return "", err
	}
	return msgID, s.deliver(ctx, to, raw)
}

func (s *SMTP) deliver(ctx context.Context, to *mail.Address, raw []byte) error {

	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("mailer: dial: %w", err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("mailer: smtp: %w", err)
	}
	defer c.Close()
	if s.cfg.StartTLS {
		if err := c.StartTLS(&tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("mailer: starttls: %w", err)
		}
	}
	if s.cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)); err != nil {
			return fmt.Errorf("mailer: auth: %w", err)
		}
	}
	if err := c.Mail(s.from.Address); err != nil {
		return fmt.Errorf("mailer: MAIL FROM: %w", err)
	}
	if err := c.Rcpt(to.Address); err != nil {
		return fmt.Errorf("mailer: RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("mailer: DATA: %w", err)
	}
	if _, err := w.Write(raw); err != nil {
		return fmt.Errorf("mailer: write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("mailer: send: %w", err)
	}
	return c.Quit()
}

// build renders a multipart/alternative message. Header values are Q-encoded
// (Arabic subjects) and CR/LF are rejected to prevent header injection.
func (s *SMTP) build(to *mail.Address, m Message, msgID string) ([]byte, error) {
	var buf bytes.Buffer
	hdr := func(k, v string) error {
		if bytes.ContainsAny([]byte(v), "\r\n") {
			return fmt.Errorf("mailer: invalid header %s", k)
		}
		buf.WriteString(k + ": " + v + "\r\n")
		return nil
	}
	mw := multipart.NewWriter(&buf)
	headers := make([][2]string, 0, 7+len(m.Headers))
	headers = append(headers, [][2]string{
		{"From", s.sender(m).String()},
		{"To", to.String()},
		{"Subject", mime.QEncoding.Encode("utf-8", m.Subject)},
		{"Date", time.Now().UTC().Format(time.RFC1123Z)},
		{"Message-ID", "<" + msgID + ">"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "multipart/alternative; boundary=" + mw.Boundary()},
	}...)
	if m.ReplyTo != "" {
		headers = append(headers, [2]string{"Reply-To", m.ReplyTo})
	}
	for k, v := range m.Headers {
		headers = append(headers, [2]string{k, v})
	}
	for _, h := range headers {
		if err := hdr(h[0], h[1]); err != nil {
			return nil, err
		}
	}
	buf.WriteString("\r\n")
	parts := [][2]string{{"text/plain; charset=utf-8", m.Text}}
	if m.HTML != "" {
		parts = append(parts, [2]string{"text/html; charset=utf-8", m.HTML})
	}
	for _, p := range parts {
		pw, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {p[0]},
			"Content-Transfer-Encoding": {"8bit"},
		})
		if err != nil {
			return nil, err
		}
		if _, err := pw.Write([]byte(p[1])); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *SMTP) sender(m Message) *mail.Address {
	if m.FromName == "" {
		return s.from
	}
	return &mail.Address{Name: m.FromName, Address: s.from.Address}
}

func domainOf(addr string) string {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == '@' {
			return addr[i+1:]
		}
	}
	return "localhost"
}

// Recorder captures messages in memory, for tests.
type Recorder struct {
	Sent []Message
}

func (r *Recorder) Send(_ context.Context, m Message) (string, error) {
	r.Sent = append(r.Sent, m)
	return fmt.Sprintf("rec-%d", len(r.Sent)), nil
}

// Reserved reports whether an address is on a domain reserved for examples
// and testing (RFC 2606 / RFC 6761): example.com/.net/.org and the .test,
// .example, .invalid and .localhost TLDs. Sample customers and seeded dev
// users live there; a real provider must never be asked to deliver to them.
func Reserved(addr string) bool {
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return false
	}
	d := strings.TrimSuffix(strings.ToLower(addr[at+1:]), ".")
	for _, r := range []string{"example.com", "example.net", "example.org"} {
		if d == r || strings.HasSuffix(d, "."+r) {
			return true
		}
	}
	for _, tld := range []string{".test", ".example", ".invalid", ".localhost"} {
		if strings.HasSuffix(d, tld) || d == strings.TrimPrefix(tld, ".") {
			return true
		}
	}
	return false
}

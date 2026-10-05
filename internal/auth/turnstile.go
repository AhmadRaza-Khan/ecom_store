package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Turnstile verifies Cloudflare Turnstile tokens (signup, forgot password, and
// login after 3 failures from an IP).
type Turnstile struct {
	secret string
	client *http.Client
	URL    string
}

func NewTurnstile(secret string) *Turnstile {
	return &Turnstile{secret: secret, client: &http.Client{Timeout: 5 * time.Second},
		URL: "https://challenges.cloudflare.com/turnstile/v0/siteverify"}
}

func (t *Turnstile) Verify(ctx context.Context, token, ip string) (bool, error) {
	form := url.Values{"secret": {t.secret}, "response": {token}}
	if ip != "" {
		form.Set("remoteip", ip)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, strings.NewReader(form.Encode()))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := t.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("turnstile: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Success bool `json:"success"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, fmt.Errorf("turnstile: %w", err)
	}
	return out.Success, nil
}

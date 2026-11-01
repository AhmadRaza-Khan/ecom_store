package billing

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Sooquna's SkipCash credentials live in the ops console (billing_gateway_
// settings, encrypted with the keyring), one set for the sandbox and one
// for production, with a switch between them. Environment variables are the
// fallback when the console has none.

// GatewayCreds are one SkipCash account's credentials.
type GatewayCreds struct {
	ClientID   string `json:"client_id"`
	KeyID      string `json:"key_id"`
	KeySecret  string `json:"key_secret"`
	WebhookKey string `json:"webhook_key"`
}

func (c GatewayCreds) complete() bool { return c.ClientID != "" && c.KeyID != "" && c.KeySecret != "" }

// GatewayFactory builds the gateway for credentials (nil when incomplete).
type GatewayFactory func(c GatewayCreds, sandbox bool) Gateway

type gatewaySource struct {
	keyring crypto.Keyring
	factory GatewayFactory
	env     GatewayCreds
	envLive bool

	mu     sync.Mutex
	cached Gateway
	mode   string
	from   string // console | environment | none
	at     time.Time
}

// SetGatewaySource tells billing where its gateway's credentials come from.
func (s *Service) SetGatewaySource(kr crypto.Keyring, f GatewayFactory, env GatewayCreds, envLive bool) {
	s.src = &gatewaySource{keyring: kr, factory: f, env: env, envLive: envLive}
}

const gatewayCacheTTL = 30 * time.Second

func credsAAD(mode string) []byte { return []byte("billing-gateway:skipcash:" + mode) }

// gateway returns the gateway in use (nil: card payments unavailable).
func (s *Service) gateway(ctx context.Context) Gateway {
	if s.gw != nil || s.src == nil {
		return s.gw // fixed (tests) or none configured
	}
	src := s.src
	src.mu.Lock()
	defer src.mu.Unlock()
	if !src.at.IsZero() && time.Since(src.at) < gatewayCacheTTL {
		return src.cached
	}
	src.cached, src.mode, src.from, src.at = nil, "", "none", time.Now()
	mode, creds, err := s.storedCreds(ctx)
	switch {
	case err != nil:
		s.log.ErrorContext(ctx, "billing: reading the gateway settings failed", "error", err)
		src.at = time.Time{} // try again on the next call
	case creds.complete():
		src.cached, src.mode, src.from = src.factory(creds, mode == "sandbox"), mode, "console"
	case src.env.complete():
		mode = "sandbox"
		if src.envLive {
			mode = "live"
		}
		src.cached, src.mode, src.from = src.factory(src.env, !src.envLive), mode, "environment"
	}
	return src.cached
}

// storedCreds reads the console's settings: the mode and its credentials.
func (s *Service) storedCreds(ctx context.Context) (string, GatewayCreds, error) {
	all, mode, _, _, err := s.loadSettings(ctx)
	if err != nil {
		return "", GatewayCreds{}, err
	}
	return mode, all[mode], nil
}

func (s *Service) loadSettings(ctx context.Context) (map[string]GatewayCreds, string, string, *time.Time, error) {
	out := map[string]GatewayCreds{}
	var mode, by string
	var at time.Time
	var enc [2][]byte
	err := s.pool.QueryRow(ctx, `SELECT mode, sandbox_enc, live_enc, updated_by, updated_at FROM billing_gateway_settings WHERE gateway = 'skipcash'`).
		Scan(&mode, &enc[0], &enc[1], &by, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, "sandbox", "", nil, nil
	}
	if err != nil {
		return nil, "", "", nil, err
	}
	for i, m := range []string{"sandbox", "live"} {
		if len(enc[i]) == 0 {
			continue
		}
		raw, err := s.src.keyring.Decrypt(enc[i], credsAAD(m))
		if err != nil {
			return nil, "", "", nil, err
		}
		var c GatewayCreds
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, "", "", nil, err
		}
		out[m] = c
	}
	return out, mode, by, &at, nil
}

// ---------- the ops console ----------

// CredsView shows which credentials are set, never their values.
type CredsView struct {
	Complete      bool   `json:"complete"`
	ClientID      string `json:"client_id_hint"`
	KeyID         string `json:"key_id_hint"`
	HasKeySecret  bool   `json:"has_key_secret"`
	HasWebhookKey bool   `json:"has_webhook_key"`
}

func hint(v string) string {
	if v == "" {
		return ""
	}
	if len(v) <= 4 {
		return "••••"
	}
	return "••••" + v[len(v)-4:]
}

func viewOf(c GatewayCreds) CredsView {
	return CredsView{Complete: c.complete(), ClientID: hint(c.ClientID), KeyID: hint(c.KeyID), HasKeySecret: c.KeySecret != "", HasWebhookKey: c.WebhookKey != ""}
}

// GatewaySettings is the console's view of the billing gateway.
type GatewaySettings struct {
	Gateway    string     `json:"gateway"`
	Mode       string     `json:"mode"`   // sandbox | live: what the console selected
	Active     string     `json:"active"` // what's charging now: sandbox | live | none
	Source     string     `json:"source"` // console | environment | none
	Sandbox    CredsView  `json:"sandbox"`
	Live       CredsView  `json:"live"`
	WebhookURL string     `json:"webhook_url"`
	UpdatedBy  string     `json:"updated_by,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

func (s *Service) GatewaySettings(ctx context.Context) (GatewaySettings, error) {
	if s.src == nil {
		return GatewaySettings{}, ErrBillingUnavailable
	}
	all, mode, by, at, err := s.loadSettings(ctx)
	if err != nil {
		return GatewaySettings{}, err
	}
	s.src.mu.Lock()
	s.src.at = time.Time{} // re-read now
	s.src.mu.Unlock()
	active := "none"
	if s.gateway(ctx) != nil {
		active = s.src.mode
	}
	return GatewaySettings{Gateway: "skipcash", Mode: mode, Active: active, Source: s.src.from, Sandbox: viewOf(all["sandbox"]), Live: viewOf(all["live"]),
		WebhookURL: strings.TrimRight(s.cfg.APIURL, "/") + "/hooks/billing/skipcash", UpdatedBy: by, UpdatedAt: at}, nil
}

// SaveGatewaySettings stores credentials (blank fields keep what's saved)
// and the mode. Production needs complete production credentials.
func (s *Service) SaveGatewaySettings(ctx context.Context, mode string, sandbox, live *GatewayCreds, actor string) (GatewaySettings, error) {
	if s.src == nil {
		return GatewaySettings{}, ErrBillingUnavailable
	}
	if mode != "sandbox" && mode != "live" {
		return GatewaySettings{}, errs.Invalid("invalid_mode", "Choose sandbox or production.", errs.FieldError{Field: "mode", Code: "invalid"})
	}
	all, _, _, _, err := s.loadSettings(ctx)
	if err != nil {
		return GatewaySettings{}, err
	}
	merge := func(old GatewayCreds, in *GatewayCreds) GatewayCreds {
		if in == nil {
			return old
		}
		for _, f := range []struct{ dst, src *string }{{&old.ClientID, &in.ClientID}, {&old.KeyID, &in.KeyID}, {&old.KeySecret, &in.KeySecret}, {&old.WebhookKey, &in.WebhookKey}} {
			if v := strings.TrimSpace(*f.src); v != "" {
				*f.dst = v
			}
		}
		return old
	}
	all["sandbox"], all["live"] = merge(all["sandbox"], sandbox), merge(all["live"], live)
	if !all[mode].complete() {
		return GatewaySettings{}, errs.Invalid("incomplete_credentials", "Enter the Client ID, Key ID and Key secret for "+map[string]string{"sandbox": "the sandbox", "live": "production"}[mode]+" first.")
	}
	var enc [2][]byte
	for i, m := range []string{"sandbox", "live"} {
		c := all[m]
		if c == (GatewayCreds{}) {
			continue
		}
		if c.ClientID == c.KeyID {
			return GatewaySettings{}, errs.Invalid("invalid_credentials", "The Client ID and the Key ID are the same: copy the Client ID from SkipCash's portal.")
		}
		raw, _ := json.Marshal(c)
		if enc[i], err = s.src.keyring.Encrypt(raw, credsAAD(m)); err != nil {
			return GatewaySettings{}, err
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO billing_gateway_settings (gateway, mode, sandbox_enc, live_enc, updated_by, updated_at)
		VALUES ('skipcash', $1, $2, $3, $4, now()) ON CONFLICT (gateway) DO UPDATE SET mode = excluded.mode, sandbox_enc = excluded.sandbox_enc,
		live_enc = excluded.live_enc, updated_by = excluded.updated_by, updated_at = now()`, mode, enc[0], enc[1], actor); err != nil {
		return GatewaySettings{}, err
	}
	return s.GatewaySettings(ctx)
}

// TestGateway opens a one-off payment of 1.00 with a mode's credentials:
// it proves they work, and paying it (a test card in the sandbox) proves
// the whole round trip.
func (s *Service) TestGateway(ctx context.Context, mode, returnURL string) (map[string]string, error) {
	if s.src == nil {
		return nil, ErrBillingUnavailable
	}
	all, _, _, _, err := s.loadSettings(ctx)
	if err != nil {
		return nil, err
	}
	c := all[mode]
	if !c.complete() && s.src.env.complete() && (mode == "live") == s.src.envLive {
		c = s.src.env
	}
	gw := s.src.factory(c, mode != "live")
	if gw == nil {
		return nil, errs.Invalid("incomplete_credentials", "Save complete credentials for this mode first.")
	}
	t, ok := gw.(interface {
		TestPayment(ctx context.Context, returnURL string) (string, string, error)
	})
	if !ok {
		return nil, errs.Invalid("unsupported", "This gateway has no test payment.")
	}
	ref, url, err := t.TestPayment(ctx, returnURL)
	if err != nil {
		return nil, errs.Invalid("gateway_error", "SkipCash refused the request: "+err.Error())
	}
	return map[string]string{"payment_id": ref, "pay_url": url, "mode": mode}, nil
}

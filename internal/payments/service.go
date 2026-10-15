// Package payments takes payments at checkout (specs 12), modelled on
// Shopify's Settings > Payments: providers (SkipCash for cards, Qatar) and
// manual methods (cash on delivery). It implements checkout.Payments, keeps
// payment attempts and the transactions ledger, and confirms gateway
// payments from three signals — the buyer's return, the gateway's webhook
// and a reconciliation poll — whichever comes first; the rest are no-ops.
package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	// StorefrontURL is a store's public URL (the SkipCash return URL lives there).
	StorefrontURL func(handle string) string
	// APIURL hosts inbound webhooks (/hooks/payments/{provider}/{store_id}).
	APIURL string
}

type Service struct {
	cfg      Config
	tdb      *db.TenantDB
	pool     *pgxpool.Pool // sooquna_platform: webhooks and reconciliation across stores
	keyring  crypto.Keyring
	checkout *checkout.Service
	stores   *tenancy.Resolver
	skipcash *SkipCash
	log      *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, pool *pgxpool.Pool, kr crypto.Keyring, co *checkout.Service, stores *tenancy.Resolver,
	log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, pool: pool, keyring: kr, checkout: co, stores: stores, skipcash: NewSkipCash(), log: log}
	co.SetPayments(s)
	return s
}

// Log is the service logger (jobs share it).
func (s *Service) Log() *slog.Logger { return s.log }

// SetSkipCash swaps the SkipCash client (tests point it at a fake server).
func (s *Service) SetSkipCash(g *SkipCash) { s.skipcash = g }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

// forStore gives jobs and webhooks (which arrive without a store) the
// store's context, as a storefront request has.
func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	if sc, ok := tenancy.FromContext(ctx); ok && sc.ID == storeID {
		return ctx, nil
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

const (
	ProviderSkipCash = "skipcash"
	ProviderCOD      = "cod"
)

// ---------- providers ----------

type provider struct {
	Provider string
	Enabled  bool
	TestMode bool
	credsEnc []byte
	Hint     map[string]string
	Settings json.RawMessage
	Version  int32
}

func loadProviders(ctx context.Context, tx db.TenantTx) (map[string]provider, error) {
	rows, err := tx.Query(ctx, `SELECT provider, enabled, test_mode, credentials_enc, credentials_hint, settings, version FROM payment_providers`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]provider{}
	for rows.Next() {
		var p provider
		var hint []byte
		if err := rows.Scan(&p.Provider, &p.Enabled, &p.TestMode, &p.credsEnc, &hint, &p.Settings, &p.Version); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(hint, &p.Hint)
		out[p.Provider] = p
	}
	return out, rows.Err()
}

func credsAAD(storeID uuid.UUID, provider string) []byte {
	return []byte("payment_credentials:" + storeID.String() + ":" + provider)
}

func (s *Service) skipCashCreds(storeID uuid.UUID, p provider) (SkipCashCredentials, error) {
	var c SkipCashCredentials
	if len(p.credsEnc) == 0 {
		return c, errs.Invalid("not_configured", "SkipCash isn't set up.")
	}
	raw, err := s.keyring.Decrypt(p.credsEnc, credsAAD(storeID, ProviderSkipCash))
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(raw, &c)
}

// mask shows the end of a secret: "••••a1b2".
func mask(v string) string {
	if v == "" {
		return ""
	}
	if utf8.RuneCountInString(v) <= 4 {
		return "••••"
	}
	r := []rune(v)
	return "••••" + string(r[len(r)-4:])
}

// CODSettings: Shopify's manual "Cash on Delivery" method, plus the Gulf
// rules from specs 12 §3 (fee, order limits).
type CODSettings struct {
	FeeType      string `json:"fee_type"` // none | fixed | percent
	Fee          string `json:"fee"`      // amount, or percent ("2.5")
	MinTotal     string `json:"min_total"`
	MaxTotal     string `json:"max_total"`
	Instructions string `json:"instructions"`
}

type ProviderView struct {
	Provider    string            `json:"provider"`
	Enabled     bool              `json:"enabled"`
	TestMode    bool              `json:"test_mode"`
	Configured  bool              `json:"configured"`
	Credentials map[string]string `json:"credentials"` // masked
	COD         *CODSettings      `json:"cod,omitempty"`
	ReturnURL   string            `json:"return_url,omitempty"`  // to paste into the SkipCash portal
	WebhookURL  string            `json:"webhook_url,omitempty"` // likewise
	Currencies  []string          `json:"currencies"`
	Version     int32             `json:"version"`
}

func (s *Service) view(ctx context.Context, name string, p provider) ProviderView {
	v := ProviderView{Provider: name, Enabled: p.Enabled, TestMode: p.TestMode, Credentials: p.Hint, Version: p.Version}
	if v.Credentials == nil {
		v.Credentials = map[string]string{}
	}
	switch name {
	case ProviderSkipCash:
		v.Configured = len(p.credsEnc) > 0
		v.Currencies = []string{"QAR"}
		if s.cfg.StorefrontURL != nil {
			v.ReturnURL = s.cfg.StorefrontURL(current(ctx).Handle) + "/payments/skipcash/return"
		}
		v.WebhookURL = strings.TrimRight(s.cfg.APIURL, "/") + "/hooks/payments/skipcash/" + current(ctx).ID.String()
	case ProviderCOD:
		v.Configured = true
		v.Currencies = []string{}
		c := CODSettings{FeeType: "none"}
		_ = json.Unmarshal(p.Settings, &c)
		v.COD = &c
	}
	return v
}

// Providers lists Settings > Payments.
func (s *Service) Providers(ctx context.Context) ([]ProviderView, error) {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return nil, err
	}
	var out []ProviderView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		for _, name := range []string{ProviderSkipCash, ProviderCOD} {
			p, ok := ps[name]
			if !ok {
				p = provider{Provider: name, TestMode: true}
			}
			if current(ctx).Development {
				p.TestMode = true // development stores never take real payments
			}
			out = append(out, s.view(ctx, name, p))
		}
		return nil
	})
	return out, err
}

type SkipCashInput struct {
	Enabled    bool    `json:"enabled"`
	TestMode   bool    `json:"test_mode"`
	ClientID   *string `json:"client_id"` // nil or "" keeps the stored value
	KeyID      *string `json:"key_id"`
	KeySecret  *string `json:"key_secret"`
	WebhookKey *string `json:"webhook_key"`
	Version    int32   `json:"version"`
}

// UpdateSkipCash saves credentials (encrypted) and the switches. Turning it
// on requires credentials that SkipCash accepts.
func (s *Service) UpdateSkipCash(ctx context.Context, in SkipCashInput) (ProviderView, error) {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return ProviderView{}, err
	}
	sc := current(ctx)
	if sc.Development {
		in.TestMode = true
	}
	var out ProviderView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		cur, exists := ps[ProviderSkipCash]
		if exists && in.Version != cur.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		var creds SkipCashCredentials
		if exists && len(cur.credsEnc) > 0 {
			if creds, err = s.skipCashCreds(sc.ID, cur); err != nil {
				return err
			}
		}
		for _, f := range []struct {
			in  *string
			dst *string
		}{{in.ClientID, &creds.ClientID}, {in.KeyID, &creds.KeyID}, {in.KeySecret, &creds.KeySecret}, {in.WebhookKey, &creds.WebhookKey}} {
			if f.in != nil && strings.TrimSpace(*f.in) != "" {
				*f.dst = strings.TrimSpace(*f.in)
			}
		}
		if in.Enabled {
			switch {
			case creds.ClientID == "":
				return fieldErr("client_id", "required", "Enter the Client ID from your SkipCash portal.")
			case creds.KeyID == "":
				return fieldErr("key_id", "required", "Enter the Key ID from your SkipCash portal.")
			case creds.KeySecret == "":
				return fieldErr("key_secret", "required", "Enter the Key secret from your SkipCash portal.")
			case creds.ClientID == creds.KeyID:
				return fieldErr("client_id", "is_key_id", "This is the Key ID. Enter the Client ID from your SkipCash portal.")
			case creds.KeySecret == creds.WebhookKey:
				return fieldErr("key_secret", "is_webhook_key", "This is the webhook key. Enter the Key secret, the long value next to the Key ID in your SkipCash portal.")
			case sc.Currency != "QAR":
				return errs.Invalid("currency_unsupported", "SkipCash only takes payments in QAR.")
			}
		}
		raw, _ := json.Marshal(creds)
		enc, err := s.keyring.Encrypt(raw, credsAAD(sc.ID, ProviderSkipCash))
		if err != nil {
			return err
		}
		hint, _ := json.Marshal(map[string]string{"client_id": mask(creds.ClientID), "key_id": mask(creds.KeyID),
			"key_secret": mask(creds.KeySecret), "webhook_key": mask(creds.WebhookKey)})
		if _, err := tx.Exec(ctx, `INSERT INTO payment_providers (store_id, provider, enabled, test_mode, credentials_enc, credentials_hint)
			VALUES ($1, 'skipcash', $2, $3, $4, $5)
			ON CONFLICT (store_id, provider) DO UPDATE SET enabled = $2, test_mode = $3, credentials_enc = $4, credentials_hint = $5,
			  version = payment_providers.version + 1`, sc.ID, in.Enabled, in.TestMode, enc, hint); err != nil {
			return err
		}
		ps, err = loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		out = s.view(ctx, ProviderSkipCash, ps[ProviderSkipCash])
		// Never the secrets themselves: which ones changed, and the switches.
		changed := []string{}
		for k, v := range map[string]*string{"client_id": in.ClientID, "key_id": in.KeyID, "key_secret": in.KeySecret, "webhook_key": in.WebhookKey} {
			if v != nil && strings.TrimSpace(*v) != "" {
				changed = append(changed, k)
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "payment_provider.updated", ResourceType: "payment_provider", ResourceID: ProviderSkipCash,
			Metadata: map[string]any{"enabled": in.Enabled, "test_mode": in.TestMode, "credentials_changed": changed}})
	})
	return out, err
}

// TestSkipCash checks the stored credentials with SkipCash.
func (s *Service) TestSkipCash(ctx context.Context) error {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return err
	}
	var creds SkipCashCredentials
	var test bool
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		p, ok := ps[ProviderSkipCash]
		if !ok {
			return errs.Invalid("not_configured", "Save your SkipCash credentials first.")
		}
		test = p.TestMode || current(ctx).Development
		creds, err = s.skipCashCreds(current(ctx).ID, p)
		return err
	})
	if err != nil {
		return err
	}
	if err := s.skipcash.TestConnection(ctx, creds, test); err != nil {
		return errs.Invalid("connection_failed", "SkipCash didn't accept these credentials: "+err.Error())
	}
	return nil
}

type CODInput struct {
	Enabled bool `json:"enabled"`
	CODSettings
	Version int32 `json:"version"`
}

func (s *Service) UpdateCOD(ctx context.Context, in CODInput) (ProviderView, error) {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return ProviderView{}, err
	}
	cur := current(ctx).Currency
	switch in.FeeType {
	case "", "none":
		in.FeeType, in.Fee = "none", ""
	case "fixed":
		if _, err := money.Parse(in.Fee, cur); err != nil {
			return ProviderView{}, fieldErr("fee", "invalid", "Enter a fee like 10.00.")
		}
	case "percent":
		if p, err := parsePercent(in.Fee); err != nil || p <= 0 || p > 2000 {
			return ProviderView{}, fieldErr("fee", "invalid", "Enter a percentage from 0.01 to 20.")
		}
	default:
		return ProviderView{}, fieldErr("fee_type", "invalid", "The fee is none, a fixed amount or a percentage.")
	}
	var minT, maxT int64
	var err error
	if in.MinTotal != "" {
		if minT, err = amount(in.MinTotal, cur); err != nil {
			return ProviderView{}, fieldErr("min_total", "invalid", "Enter an amount like 50.00.")
		}
	}
	if in.MaxTotal != "" {
		if maxT, err = amount(in.MaxTotal, cur); err != nil {
			return ProviderView{}, fieldErr("max_total", "invalid", "Enter an amount like 2000.00.")
		}
		if maxT < minT {
			return ProviderView{}, fieldErr("max_total", "invalid", "The maximum is below the minimum.")
		}
	}
	in.Instructions = strings.TrimSpace(in.Instructions)
	if utf8.RuneCountInString(in.Instructions) > 500 {
		return ProviderView{}, fieldErr("instructions", "too_long", "Keep instructions under 500 characters.")
	}
	var out ProviderView
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		if p, ok := ps[ProviderCOD]; ok && p.Version != in.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		settings, _ := json.Marshal(in.CODSettings)
		if _, err := tx.Exec(ctx, `INSERT INTO payment_providers (store_id, provider, enabled, test_mode, settings) VALUES ($1, 'cod', $2, false, $3)
			ON CONFLICT (store_id, provider) DO UPDATE SET enabled = $2, settings = $3, version = payment_providers.version + 1`,
			tx.StoreID(), in.Enabled, settings); err != nil {
			return err
		}
		if ps, err = loadProviders(ctx, tx); err != nil {
			return err
		}
		out = s.view(ctx, ProviderCOD, ps[ProviderCOD])
		return audit.Write(ctx, tx, audit.Entry{Action: "payment_provider.updated", ResourceType: "payment_provider", ResourceID: ProviderCOD,
			Metadata: map[string]any{"enabled": in.Enabled, "fee_type": in.FeeType, "fee": in.Fee, "min_total": in.MinTotal, "max_total": in.MaxTotal}})
	})
	return out, err
}

func amount(v, currency string) (int64, error) {
	m, err := money.Parse(strings.TrimSpace(v), currency)
	if err != nil || m.Amount < 0 {
		return 0, errors.New("invalid amount")
	}
	return m.Amount, nil
}

// parsePercent reads "2.5" as 250 hundredths of a percent.
func parsePercent(v string) (int64, error) {
	var whole, frac int64
	parts := strings.SplitN(strings.TrimSpace(v), ".", 2)
	if _, err := fmt.Sscan(parts[0], &whole); err != nil {
		return 0, err
	}
	if len(parts) == 2 {
		f := (parts[1] + "00")[:2]
		if _, err := fmt.Sscan(f, &frac); err != nil {
			return 0, err
		}
	}
	return whole*100 + frac, nil
}

// HasPaymentMethod is the setup guide / launch check: something can take money.
func (s *Service) HasPaymentMethod(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payment_providers WHERE enabled)`).Scan(&ok)
	})
	return ok, err
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// Package payments takes payments at checkout (specs 12), modelled on
// Sooquna's Settings > Payments: providers (SkipCash for cards, Qatar) and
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
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/storeapps"
	"github.com/sooquna/sooquna/internal/storelinks"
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
	gateways map[string]Gateway
	events   *outbox.Emitter
	allow    func(ctx context.Context, provider, country string) bool
	drafts   DraftPayer   // draft orders' payment links (13)
	changes  ChangePayer  // customers' order edits (specs-v2/60)
	balances BalancePayer // pre-order balances (specs-v2/52)
	offers   OfferPayer   // post-purchase offers paid on the provider's page (specs-v2/61)
	log      *slog.Logger
}

// SetAvailability applies Sooquna's gateway switches (31): a gateway turned
// off for the store's country can't be enabled or offered at checkout.
func (s *Service) SetAvailability(allow func(ctx context.Context, provider, country string) bool) {
	s.allow = allow
}

func (s *Service) platformAllows(ctx context.Context, provider string) bool {
	return s.allow == nil || s.allow(ctx, provider, current(ctx).Country)
}

// SetEvents lets payments emit order_transaction.created (webhooks, 30).
func (s *Service) SetEvents(e outbox.Emitter) { s.events = &e }

func NewService(cfg Config, tdb *db.TenantDB, pool *pgxpool.Pool, kr crypto.Keyring, co *checkout.Service, stores *tenancy.Resolver,
	log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, pool: pool, keyring: kr, checkout: co, stores: stores, log: log, gateways: map[string]Gateway{
		ProviderSkipCash: NewSkipCash(), ProviderQNB: NewQNB(), ProviderSadad: NewSadad(), ProviderTap: NewTap(), ProviderMyFatoorah: NewMyFatoorah(),
		ProviderPayLater: NewPayLater(), ProviderTabby: NewTabby(), ProviderTamara: NewTamara(),
	}}
	co.SetPayments(s)
	return s
}

// Log is the service logger (jobs share it).
func (s *Service) Log() *slog.Logger { return s.log }

// SetGateway swaps a provider's client (tests point it at a fake server).
func (s *Service) SetGateway(provider string, g Gateway) { s.gateways[provider] = g }

// SetSkipCash swaps the SkipCash client.
func (s *Service) SetSkipCash(g *SkipCash) { s.SetGateway(ProviderSkipCash, g) }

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
	ProviderSkipCash   = "skipcash"
	ProviderSadad      = "sadad"
	ProviderQNB        = "qnb"
	ProviderTap        = "tap"
	ProviderMyFatoorah = "myfatoorah"
	ProviderPayLater   = "paylater"
	ProviderTabby      = "tabby"
	ProviderTamara     = "tamara"
	ProviderCOD        = "cod"
	ProviderBank       = "bank_transfer"
	ProviderManual     = "manual"
)

// gatewayOrder is Settings > Payments' order: Qatar's providers first.
var gatewayOrder = []string{ProviderSkipCash, ProviderQNB, ProviderSadad, ProviderMyFatoorah, ProviderTap, ProviderPayLater, ProviderTabby, ProviderTamara}

// manualProviders take no money online: the order is placed with payment
// pending and marked paid by the merchant (13).
var manualProviders = []string{ProviderCOD, ProviderBank, ProviderManual}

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

// creds decrypts a provider's credentials (with the store's currency added).
func (s *Service) creds(ctx context.Context, storeID uuid.UUID, p provider) (Creds, error) {
	c := Creds{}
	if len(p.credsEnc) == 0 {
		return c, errs.Invalid("not_configured", "This payment provider isn't set up.")
	}
	raw, err := s.keyring.Decrypt(p.credsEnc, credsAAD(storeID, p.Provider))
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, err
	}
	c[storeCurrency] = current(ctx).Currency
	return c, nil
}

// inTestMode: development stores never take real payments.
func inTestMode(ctx context.Context, p provider) bool { return p.TestMode || current(ctx).Development }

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

var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

// CODSettings: Sooquna's manual "Cash on Delivery" method, plus the Gulf
// rules from specs 12 §3 (fee, order limits).
type CODSettings struct {
	FeeType      string `json:"fee_type"` // none | fixed | percent
	Fee          string `json:"fee"`      // amount, or percent ("2.5")
	MinTotal     string `json:"min_total"`
	MaxTotal     string `json:"max_total"`
	Instructions string `json:"instructions"`
	// BlockedTags: customers with any of these tags aren't offered cash on
	// delivery (e.g. "cod-refused", set by a workflow, specs-v2/55).
	BlockedTags []string `json:"blocked_tags"`
	// Countries: cash on delivery only for orders shipped to these countries
	// (ISO codes; empty: everywhere). Pickup orders aren't limited.
	Countries []string `json:"countries"`
	// MaxOpenPerPhone: a phone with this many open cash-on-delivery orders
	// (not paid, cancelled or closed yet) isn't offered it again (0: no limit).
	MaxOpenPerPhone int `json:"max_open_per_phone"`
}

// ManualSettings: bank transfer (the account details) and a custom manual
// method (its name and instructions), shown at checkout and on the order
// confirmation (specs 12 §3).
type ManualSettings struct {
	Name         string `json:"name,omitempty"`
	Instructions string `json:"instructions"`
}

type ProviderView struct {
	Provider string `json:"provider"`
	Enabled  bool   `json:"enabled"`
	// Installed: COD, bank transfer and manual payments are built in; card
	// and pay-later providers are apps installed from the App Store
	// (specs-v2/43), and Settings › Payments lists only those installed.
	Installed   bool              `json:"installed"`
	TestMode    bool              `json:"test_mode"`
	Configured  bool              `json:"configured"`
	Available   bool              `json:"available"`             // takes the store's currency, and Sooquna offers it here
	Unavailable string            `json:"unavailable,omitempty"` // why not: currency | platform
	Credentials map[string]string `json:"credentials"`           // secrets masked
	Gateway     *GatewayInfo      `json:"gateway,omitempty"`
	COD         *CODSettings      `json:"cod,omitempty"`
	Manual      *ManualSettings   `json:"manual,omitempty"`
	ReturnURL   string            `json:"return_url,omitempty"`  // to paste into the provider's portal
	WebhookURL  string            `json:"webhook_url,omitempty"` // likewise
	Currencies  []string          `json:"currencies"`
	// PostPurchaseCharge: the card can be charged again for an offer
	// accepted after paying (specs-v2/61).
	PostPurchaseCharge bool `json:"post_purchase_charge"`
	// AccountType: for providers with saved cards (SkipCash), which kind of
	// account the merchant has: one_time | recurring ("" for the others).
	AccountType string `json:"account_type,omitempty"`
	Version     int32  `json:"version"`
}

func (s *Service) returnURL(ctx context.Context, provider string) string {
	if s.cfg.StorefrontURL == nil {
		return ""
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle)).PaymentReturn(provider)
}

func (s *Service) webhookURL(ctx context.Context, provider string) string {
	return strings.TrimRight(s.cfg.APIURL, "/") + "/hooks/payments/" + provider + "/" + current(ctx).ID.String()
}

func (s *Service) view(ctx context.Context, name string, p provider) ProviderView {
	v := ProviderView{Provider: name, Enabled: p.Enabled, TestMode: p.TestMode, Credentials: p.Hint, Version: p.Version, Currencies: []string{}, Available: true}
	if v.Credentials == nil {
		v.Credentials = map[string]string{}
	}
	if g, ok := s.gateways[name]; ok {
		info := g.Info()
		v.Gateway = &info
		v.Configured = len(p.credsEnc) > 0
		v.Currencies = info.Currencies
		v.PostPurchaseCharge = s.CanChargeAgain(name)
		if r, ok := g.(CardRepayer); ok && r.RepaysSavedCards() {
			v.AccountType = accountType(p)
			v.PostPurchaseCharge = v.PostPurchaseCharge || v.AccountType == AccountRecurring
		}
		v.Available = slices.Contains(info.Currencies, current(ctx).Currency)
		if !v.Available {
			v.Unavailable = "currency"
		}
		if !s.platformAllows(ctx, name) {
			v.Available, v.Unavailable = false, "platform"
		}
		if info.ReturnURL {
			v.ReturnURL = s.returnURL(ctx, name)
		}
		if info.Webhook {
			v.WebhookURL = s.webhookURL(ctx, name)
		}
		return v
	}
	v.Configured = true
	switch name {
	case ProviderCOD:
		c := CODSettings{FeeType: "none"}
		_ = json.Unmarshal(p.Settings, &c)
		if c.Countries == nil {
			c.Countries = []string{}
		}
		if c.BlockedTags == nil {
			c.BlockedTags = []string{}
		}
		v.COD = &c
	case ProviderBank, ProviderManual:
		m := ManualSettings{}
		_ = json.Unmarshal(p.Settings, &m)
		v.Manual = &m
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
		apps, err := storeapps.Explicit(ctx, tx)
		if err != nil {
			return err
		}
		for _, name := range append(slices.Clone(gatewayOrder), manualProviders...) {
			p, ok := ps[name]
			if !ok {
				p = provider{Provider: name, TestMode: true}
			}
			if current(ctx).Development {
				p.TestMode = true // development stores never take real payments
			}
			v := s.view(ctx, name, p)
			v.Installed = slices.Contains(manualProviders, name) || apps[name]
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// GatewayInput turns a provider on or off and sets its credentials. Blank
// or missing credentials keep what is stored.
type GatewayInput struct {
	Enabled     bool              `json:"enabled"`
	TestMode    bool              `json:"test_mode"`
	Credentials map[string]string `json:"credentials"`
	// AccountType: one_time | recurring, for providers with saved cards
	// (SkipCash); empty keeps the current one.
	AccountType string `json:"account_type,omitempty"`
	Version     int32  `json:"version"`
}

// UpdateGateway saves credentials (encrypted) and the switches. Turning a
// provider on needs every required credential and the store's currency;
// one card provider is active at a time (as on Sooquna).
func (s *Service) UpdateGateway(ctx context.Context, name string, in GatewayInput) (ProviderView, error) {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return ProviderView{}, err
	}
	g, ok := s.gateways[name]
	if !ok {
		return ProviderView{}, errs.NotFound("provider_not_found", "Payment provider not found.")
	}
	info := g.Info()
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
		cur, exists := ps[name]
		if exists && in.Version != cur.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		creds := Creds{}
		if exists && len(cur.credsEnc) > 0 {
			if creds, err = s.creds(ctx, sc.ID, cur); err != nil {
				return err
			}
			delete(creds, storeCurrency)
		}
		changed := []string{}
		for _, f := range info.Fields {
			v := strings.TrimSpace(in.Credentials[f.Key])
			if v == "" {
				continue
			}
			if len(f.Options) > 0 && !slices.Contains(f.Options, v) {
				return fieldErr(f.Key, "invalid", "Choose one of the options.")
			}
			if utf8.RuneCountInString(v) > 500 {
				return fieldErr(f.Key, "too_long", "This value is too long.")
			}
			creds[f.Key] = v
			changed = append(changed, f.Key)
		}
		if in.Enabled {
			for _, f := range info.Fields {
				if f.Required && creds[f.Key] == "" {
					return fieldErr(f.Key, "required", "Enter this from your "+info.Name+" account.")
				}
			}
			if !s.platformAllows(ctx, name) {
				return errs.Invalid("provider_unavailable", info.Name+" isn't available for stores in your country right now.")
			}
			if !slices.Contains(info.Currencies, sc.Currency) {
				return errs.Invalid("currency_unsupported", info.Name+" takes payments in "+strings.Join(info.Currencies, ", ")+", not "+sc.Currency+".")
			}
			if info.Kind == "cards" {
				for _, other := range gatewayOrder {
					if o, ok := ps[other]; ok && other != name && o.Enabled && s.gateways[other].Info().Kind == "cards" {
						return errs.Conflict("card_provider_active", "Only one card payment provider can be active. Turn off "+
							s.gateways[other].Info().Name+" first.")
					}
				}
			}
		}
		if err := g.Check(creds, in.TestMode); err != nil {
			return err
		}
		raw, _ := json.Marshal(creds)
		enc, err := s.keyring.Encrypt(raw, credsAAD(sc.ID, name))
		if err != nil {
			return err
		}
		hints := map[string]string{}
		for _, f := range info.Fields {
			if f.Secret {
				hints[f.Key] = mask(creds[f.Key])
			} else {
				hints[f.Key] = creds[f.Key]
			}
		}
		hint, _ := json.Marshal(hints)
		gs := gatewaySettings{}
		if r, ok := g.(CardRepayer); ok && r.RepaysSavedCards() {
			gs.AccountType = accountType(cur)
			switch in.AccountType {
			case "":
			case AccountOneTime, AccountRecurring:
				gs.AccountType = in.AccountType
			default:
				return fieldErr("account_type", "invalid", "Choose one-time or recurring payments.")
			}
		} else if in.AccountType != "" {
			return fieldErr("account_type", "invalid", info.Name+" has no account types.")
		}
		settings, _ := json.Marshal(gs)
		if _, err := tx.Exec(ctx, `INSERT INTO payment_providers (store_id, provider, enabled, test_mode, credentials_enc, credentials_hint, settings)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (store_id, provider) DO UPDATE SET enabled = $3, test_mode = $4, credentials_enc = $5, credentials_hint = $6, settings = $7,
			  version = payment_providers.version + 1`, sc.ID, name, in.Enabled, in.TestMode, enc, hint, settings); err != nil {
			return err
		}
		// Setting a provider up installs its app (the API needs no install step).
		if err := storeapps.Ensure(ctx, tx, name, false); err != nil {
			return err
		}
		if ps, err = loadProviders(ctx, tx); err != nil {
			return err
		}
		out = s.view(ctx, name, ps[name])
		out.Installed = true
		// Never the secrets themselves: which ones changed, and the switches.
		return audit.Write(ctx, tx, audit.Entry{Action: "payment_provider.updated", ResourceType: "payment_provider", ResourceID: name,
			Metadata: map[string]any{"enabled": in.Enabled, "test_mode": in.TestMode, "credentials_changed": changed,
				"account_type": gs.AccountType}})
	})
	return out, err
}

// Gateways lists the providers that are apps, in Settings › Payments' order.
func (s *Service) Gateways() []GatewayInfo {
	out := []GatewayInfo{}
	for _, name := range gatewayOrder {
		if g, ok := s.gateways[name]; ok {
			out = append(out, g.Info())
		}
	}
	return out
}

// SetInstalled installs or uninstalls a provider's app (specs-v2/43).
// Uninstalling switches it off for checkout; its credentials stay, so
// payments already taken can still be refunded and checked, and installing
// it again needs no new setup.
func (s *Service) SetInstalled(ctx context.Context, name string, installed bool) (ProviderView, error) {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return ProviderView{}, err
	}
	g, ok := s.gateways[name]
	if !ok {
		return ProviderView{}, errs.NotFound("provider_not_found", "Payment provider not found.")
	}
	if installed && !s.platformAllows(ctx, name) {
		return ProviderView{}, errs.Invalid("provider_unavailable", g.Info().Name+" isn't available for stores in your country right now.")
	}
	var out ProviderView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if installed {
			if err := storeapps.Ensure(ctx, tx, name, false); err != nil {
				return err
			}
		} else {
			changed, err := storeapps.Mark(ctx, tx, name, false, false)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE payment_providers SET enabled = false, version = version + 1 WHERE provider = $1 AND enabled`, name); err != nil {
				return err
			}
			if changed {
				if err := audit.Write(ctx, tx, audit.Entry{Action: "app.uninstalled", ResourceType: "app", ResourceID: name}); err != nil {
					return err
				}
			}
		}
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		p, ok := ps[name]
		if !ok {
			p = provider{Provider: name, TestMode: true}
		}
		out = s.view(ctx, name, p)
		out.Installed = installed
		return nil
	})
	return out, err
}

// TestGateway checks the stored credentials with the provider.
func (s *Service) TestGateway(ctx context.Context, name string) error {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return err
	}
	g, ok := s.gateways[name]
	if !ok {
		return errs.NotFound("provider_not_found", "Payment provider not found.")
	}
	var creds Creds
	var test bool
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		p, ok := ps[name]
		if !ok || len(p.credsEnc) == 0 {
			return errs.Invalid("not_configured", "Save your "+g.Info().Name+" credentials first.")
		}
		test = inTestMode(ctx, p)
		creds, err = s.creds(ctx, current(ctx).ID, p)
		return err
	})
	if err != nil {
		return err
	}
	if err := g.TestConnection(ctx, creds, test); err != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return errs.Invalid("connection_failed", g.Info().Name+" didn't accept these credentials: "+ge.Message)
		}
		var fe *errs.Error
		if errors.As(err, &fe) {
			return err
		}
		return errs.Invalid("connection_failed", "Couldn't reach "+g.Info().Name+". Try again in a minute.")
	}
	return nil
}

// TestSkipCash checks SkipCash's stored credentials.
func (s *Service) TestSkipCash(ctx context.Context) error {
	return s.TestGateway(ctx, ProviderSkipCash)
}

type ManualInput struct {
	Enabled bool `json:"enabled"`
	ManualSettings
	Version int32 `json:"version"`
}

// UpdateManual saves bank transfer or the custom manual method.
func (s *Service) UpdateManual(ctx context.Context, name string, in ManualInput) (ProviderView, error) {
	if err := authz.Require(ctx, authz.SettingsPayments); err != nil {
		return ProviderView{}, err
	}
	in.Name, in.Instructions = strings.TrimSpace(in.Name), strings.TrimSpace(in.Instructions)
	if name == ProviderBank {
		in.Name = ""
		if in.Enabled && in.Instructions == "" {
			return ProviderView{}, fieldErr("instructions", "required", "Enter the bank account customers transfer to.")
		}
	} else if in.Enabled && in.Name == "" {
		return ProviderView{}, fieldErr("name", "required", "Name the payment method, like \"Pay at the store\".")
	}
	if utf8.RuneCountInString(in.Name) > 60 {
		return ProviderView{}, fieldErr("name", "too_long", "Keep the name under 60 characters.")
	}
	if utf8.RuneCountInString(in.Instructions) > 1000 {
		return ProviderView{}, fieldErr("instructions", "too_long", "Keep instructions under 1,000 characters.")
	}
	var out ProviderView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		if p, ok := ps[name]; ok && p.Version != in.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		settings, _ := json.Marshal(in.ManualSettings)
		if _, err := tx.Exec(ctx, `INSERT INTO payment_providers (store_id, provider, enabled, test_mode, settings) VALUES ($1, $2, $3, false, $4)
			ON CONFLICT (store_id, provider) DO UPDATE SET enabled = $3, settings = $4, version = payment_providers.version + 1`,
			tx.StoreID(), name, in.Enabled, settings); err != nil {
			return err
		}
		if ps, err = loadProviders(ctx, tx); err != nil {
			return err
		}
		out = s.view(ctx, name, ps[name])
		return audit.Write(ctx, tx, audit.Entry{Action: "payment_provider.updated", ResourceType: "payment_provider", ResourceID: name,
			Metadata: map[string]any{"enabled": in.Enabled, "name": in.Name}})
	})
	return out, err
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
	tags := []string{}
	for _, tag := range in.BlockedTags {
		tag = strings.TrimSpace(tag)
		if tag == "" || slices.ContainsFunc(tags, func(x string) bool { return strings.EqualFold(x, tag) }) {
			continue
		}
		if utf8.RuneCountInString(tag) > 255 {
			return ProviderView{}, fieldErr("blocked_tags", "too_long", "Keep each tag under 255 characters.")
		}
		tags = append(tags, tag)
	}
	if len(tags) > 20 {
		return ProviderView{}, fieldErr("blocked_tags", "too_many", "Use 20 tags at most.")
	}
	in.BlockedTags = tags
	countries := []string{}
	for _, cc := range in.Countries {
		cc = strings.ToUpper(strings.TrimSpace(cc))
		if cc == "" || slices.Contains(countries, cc) {
			continue
		}
		if !countryCode.MatchString(cc) {
			return ProviderView{}, fieldErr("countries", "invalid", "Use two-letter country codes, like QA.")
		}
		countries = append(countries, cc)
	}
	if len(countries) > 250 {
		return ProviderView{}, fieldErr("countries", "too_many", "Choose 250 countries at most.")
	}
	in.Countries = countries
	if in.MaxOpenPerPhone < 0 || in.MaxOpenPerPhone > 100 {
		return ProviderView{}, fieldErr("max_open_per_phone", "invalid", "Enter a number from 0 (no limit) to 100.")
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

// Catalog lists the gateway integrations (ops console: availability per country).
func (s *Service) Catalog() []GatewayInfo {
	out := make([]GatewayInfo, 0, len(gatewayOrder))
	for _, name := range gatewayOrder {
		if g, ok := s.gateways[name]; ok {
			out = append(out, g.Info())
		}
	}
	return out
}

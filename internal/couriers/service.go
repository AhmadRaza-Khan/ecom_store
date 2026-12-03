package couriers

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/storeapps"
	"github.com/sooquna/sooquna/internal/tenancy"
)

const (
	CarrierAramex = "aramex"
	CarrierDHL    = "dhl_express"
	CarrierNBox   = "nbox"
)

// carrierOrder is Settings > Shipping's order: Qatar's courier first.
var carrierOrder = []string{CarrierNBox, CarrierAramex, CarrierDHL}

type Config struct {
	// APIURL hosts courier webhooks (/hooks/carriers/{carrier}/{store_id}).
	APIURL string
}

type Service struct {
	cfg      Config
	tdb      *db.TenantDB
	pool     *pgxpool.Pool // sooquna_platform: tracking across stores
	keyring  crypto.Keyring
	orders   *orders.Service
	stores   *tenancy.Resolver
	carriers map[string]Carrier
	allow    func(ctx context.Context, carrier, country string) bool
	log      *slog.Logger
}

// SetAvailability applies Sooquna's courier switches (31).
func (s *Service) SetAvailability(allow func(ctx context.Context, carrier, country string) bool) {
	s.allow = allow
}

func (s *Service) platformAllows(ctx context.Context, carrier, country string) bool {
	return s.allow == nil || s.allow(ctx, carrier, country)
}

func NewService(cfg Config, tdb *db.TenantDB, pool *pgxpool.Pool, kr crypto.Keyring, ord *orders.Service, stores *tenancy.Resolver, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, pool: pool, keyring: kr, orders: ord, stores: stores, log: log,
		carriers: map[string]Carrier{CarrierAramex: NewAramex(), CarrierDHL: NewDHL(), CarrierNBox: NewNBox()}}
}

// SetCarrier swaps a courier's client (tests point it at a fake server).
func (s *Service) SetCarrier(name string, c Carrier) { s.carriers[name] = c }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// forStore gives jobs and webhooks the store's context.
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

// ---------- accounts ----------

type account struct {
	Carrier  string
	Enabled  bool
	TestMode bool
	credsEnc []byte
	Hint     map[string]string
	Settings accountSettings
	Version  int32
}

type accountSettings struct {
	WebhookKey string `json:"webhook_key,omitempty"`
	WebhookID  string `json:"webhook_id,omitempty"`
}

func loadAccounts(ctx context.Context, tx db.TenantTx) (map[string]account, error) {
	rows, err := tx.Query(ctx, `SELECT carrier, enabled, test_mode, credentials_enc, credentials_hint, settings, version FROM carrier_accounts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]account{}
	for rows.Next() {
		var a account
		var hint, settings []byte
		if err := rows.Scan(&a.Carrier, &a.Enabled, &a.TestMode, &a.credsEnc, &hint, &settings, &a.Version); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(hint, &a.Hint)
		_ = json.Unmarshal(settings, &a.Settings)
		out[a.Carrier] = a
	}
	return out, rows.Err()
}

func credsAAD(storeID uuid.UUID, carrier string) []byte {
	return []byte("carrier_credentials:" + storeID.String() + ":" + carrier)
}

func (s *Service) creds(storeID uuid.UUID, a account) (Creds, error) {
	c := Creds{}
	if len(a.credsEnc) == 0 {
		return c, errs.Invalid("courier_not_connected", "Connect this courier in Settings > Shipping first.")
	}
	raw, err := s.keyring.Decrypt(a.credsEnc, credsAAD(storeID, a.Carrier))
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(raw, &c)
}

func testMode(ctx context.Context, a account) bool { return a.TestMode || current(ctx).Development }

func mask(v string) string {
	if v == "" {
		return ""
	}
	r := []rune(v)
	if len(r) <= 4 {
		return "••••"
	}
	return "••••" + string(r[len(r)-4:])
}

type AccountView struct {
	Carrier    string `json:"carrier"`
	Enabled    bool   `json:"enabled"`
	TestMode   bool   `json:"test_mode"`
	Configured bool   `json:"configured"`
	// Installed: couriers are apps from the App Store (specs-v2/43);
	// Settings › Shipping lists only those installed.
	Installed   bool              `json:"installed"`
	Credentials map[string]string `json:"credentials"` // secrets masked
	Info        Info              `json:"info"`
	WebhookURL  string            `json:"webhook_url,omitempty"` // registered with the courier
	Version     int32             `json:"version"`
}

func (s *Service) webhookURL(ctx context.Context, carrier, key string) string {
	return strings.TrimRight(s.cfg.APIURL, "/") + "/hooks/carriers/" + carrier + "/" + current(ctx).ID.String() + "?key=" + key
}

func (s *Service) view(ctx context.Context, name string, a account) AccountView {
	v := AccountView{Carrier: name, Enabled: a.Enabled, TestMode: a.TestMode, Configured: len(a.credsEnc) > 0, Credentials: a.Hint,
		Info: s.carriers[name].Info(), Version: a.Version}
	if v.Credentials == nil {
		v.Credentials = map[string]string{}
	}
	if a.Settings.WebhookID != "" {
		v.WebhookURL = strings.TrimRight(s.cfg.APIURL, "/") + "/hooks/carriers/" + name + "/" + current(ctx).ID.String()
	}
	if current(ctx).Development {
		v.TestMode = true
	}
	return v
}

// Accounts lists the couriers a store can connect.
func (s *Service) Accounts(ctx context.Context) ([]AccountView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return nil, err
	}
	var out []AccountView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		as, err := loadAccounts(ctx, tx)
		if err != nil {
			return err
		}
		apps, err := storeapps.Explicit(ctx, tx)
		if err != nil {
			return err
		}
		for _, name := range carrierOrder {
			a, ok := as[name]
			if !ok {
				a = account{Carrier: name, TestMode: true}
			}
			v := s.view(ctx, name, a)
			v.Installed = apps[name]
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// AccountInput connects or updates a courier account. Blank credentials keep
// what is stored.
type AccountInput struct {
	Enabled     bool              `json:"enabled"`
	TestMode    bool              `json:"test_mode"`
	Credentials map[string]string `json:"credentials"`
	Version     int32             `json:"version"`
}

// UpdateAccount saves credentials (encrypted). Connecting a courier that
// pushes tracking registers our webhook with it (a secret key in the URL
// authenticates its calls).
func (s *Service) UpdateAccount(ctx context.Context, name string, in AccountInput) (AccountView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return AccountView{}, err
	}
	g, ok := s.carriers[name]
	if !ok {
		return AccountView{}, errs.NotFound("courier_not_found", "Courier not found.")
	}
	info := g.Info()
	sc := current(ctx)
	if sc.Development {
		in.TestMode = true
	}
	if in.Enabled && !s.platformAllows(ctx, name, sc.Country) {
		return AccountView{}, errs.Invalid("courier_unavailable", info.Name+" isn't available for stores in your country right now.")
	}
	var cur account
	var exists bool
	creds := Creds{}
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		as, err := loadAccounts(ctx, tx)
		if err != nil {
			return err
		}
		cur, exists = as[name]
		if exists && in.Version != cur.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		if exists && len(cur.credsEnc) > 0 {
			creds, err = s.creds(sc.ID, cur)
		}
		return err
	}); err != nil {
		return AccountView{}, err
	}
	changed := []string{}
	for _, f := range info.Fields {
		v := strings.TrimSpace(in.Credentials[f.Key])
		if v == "" {
			continue
		}
		if utf8.RuneCountInString(v) > 300 {
			return AccountView{}, fieldErr(f.Key, "too_long", "This value is too long.")
		}
		creds[f.Key] = v
		changed = append(changed, f.Key)
	}
	if in.Enabled {
		for _, f := range info.Fields {
			if f.Required && creds[f.Key] == "" {
				return AccountView{}, fieldErr(f.Key, "required", "Enter this from your "+info.Name+" account.")
			}
		}
	}
	if err := g.Check(creds); err != nil {
		return AccountView{}, err
	}
	settings := cur.Settings
	test := in.TestMode
	credsChanged := len(changed) > 0 || cur.TestMode != test
	if r, ok := g.(registrar); ok && in.Enabled && (settings.WebhookID == "" || credsChanged) {
		if settings.WebhookKey == "" {
			settings.WebhookKey = randomKey()
		}
		id, err := r.Register(ctx, creds, test, s.webhookURL(ctx, name, settings.WebhookKey))
		if err != nil {
			var ce *CarrierError
			if errors.As(err, &ce) {
				return AccountView{}, errs.Invalid("courier_rejected", info.Name+" didn't accept these details: "+ce.Message)
			}
			return AccountView{}, errs.Unavailable("courier_unreachable", "Couldn't reach "+info.Name+". Try again in a minute.", err)
		}
		settings.WebhookID = cmpOr(id, "registered")
	}
	raw, _ := json.Marshal(creds)
	enc, err := s.keyring.Encrypt(raw, credsAAD(sc.ID, name))
	if err != nil {
		return AccountView{}, err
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
	set, _ := json.Marshal(settings)
	var out AccountView
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO carrier_accounts (store_id, carrier, enabled, test_mode, credentials_enc, credentials_hint, settings)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (store_id, carrier) DO UPDATE SET enabled = $3, test_mode = $4, credentials_enc = $5, credentials_hint = $6, settings = $7,
			  version = carrier_accounts.version + 1 WHERE carrier_accounts.version = $8`, sc.ID, name, in.Enabled, test, enc, hint, set, cur.Version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		// Connecting a courier installs its app (the API needs no install step).
		if err := storeapps.Ensure(ctx, tx, name, false); err != nil {
			return err
		}
		as, err := loadAccounts(ctx, tx)
		if err != nil {
			return err
		}
		out = s.view(ctx, name, as[name])
		out.Installed = true
		return audit.Write(ctx, tx, audit.Entry{Action: "carrier_account.updated", ResourceType: "carrier_account", ResourceID: name,
			Metadata: map[string]any{"enabled": in.Enabled, "test_mode": test, "credentials_changed": changed}})
	})
	return out, err
}

// Carriers lists the couriers (all apps), in Settings › Shipping's order.
func (s *Service) Carriers() []Info {
	out := []Info{}
	for _, name := range carrierOrder {
		if g, ok := s.carriers[name]; ok {
			out = append(out, g.Info())
		}
	}
	return out
}

// Available reports whether Sooquna offers a courier to the store's country.
func (s *Service) Available(ctx context.Context, name string) bool {
	return s.platformAllows(ctx, name, current(ctx).Country)
}

// SetInstalled installs or uninstalls a courier's app (specs-v2/43).
// Uninstalling stops new labels and live rates; the account details stay,
// so shipments already booked keep their tracking and can be cancelled,
// and installing it again needs no new setup.
func (s *Service) SetInstalled(ctx context.Context, name string, installed bool) (AccountView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return AccountView{}, err
	}
	g, ok := s.carriers[name]
	if !ok {
		return AccountView{}, errs.NotFound("courier_not_found", "Courier not found.")
	}
	if installed && !s.Available(ctx, name) {
		return AccountView{}, errs.Invalid("courier_unavailable", g.Info().Name+" isn't available for stores in your country right now.")
	}
	var out AccountView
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
			if _, err := tx.Exec(ctx, `UPDATE carrier_accounts SET enabled = false, version = version + 1 WHERE carrier = $1 AND enabled`, name); err != nil {
				return err
			}
			if changed {
				if err := audit.Write(ctx, tx, audit.Entry{Action: "app.uninstalled", ResourceType: "app", ResourceID: name}); err != nil {
					return err
				}
			}
		}
		as, err := loadAccounts(ctx, tx)
		if err != nil {
			return err
		}
		a, ok := as[name]
		if !ok {
			a = account{Carrier: name, TestMode: true}
		}
		out = s.view(ctx, name, a)
		out.Installed = installed
		return nil
	})
	return out, err
}

func randomKey() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// TestAccount checks the stored credentials with the courier.
func (s *Service) TestAccount(ctx context.Context, name string) error {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return err
	}
	g, ok := s.carriers[name]
	if !ok {
		return errs.NotFound("courier_not_found", "Courier not found.")
	}
	c, test, err := s.accountCreds(ctx, name, false)
	if err != nil {
		return err
	}
	if err := g.TestConnection(ctx, c, test); err != nil {
		return s.carrierErr(name, err)
	}
	return nil
}

// accountCreds loads a connected courier's credentials (enabled ones only,
// unless any is allowed).
func (s *Service) accountCreds(ctx context.Context, name string, enabledOnly bool) (Creds, bool, error) {
	var c Creds
	var test bool
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		as, err := loadAccounts(ctx, tx)
		if err != nil {
			return err
		}
		a, ok := as[name]
		if !ok || len(a.credsEnc) == 0 || (enabledOnly && !a.Enabled) {
			return errs.Invalid("courier_not_connected", "Connect this courier in Settings > Shipping first.")
		}
		test = testMode(ctx, a)
		c, err = s.creds(current(ctx).ID, a)
		return err
	})
	return c, test, err
}

// carrierErr shows a courier failure to the merchant.
func (s *Service) carrierErr(name string, err error) error {
	info := s.carriers[name].Info()
	var ce *CarrierError
	if errors.As(err, &ce) {
		return errs.Invalid("courier_error", info.Name+": "+ce.Message)
	}
	var fe *errs.Error
	if errors.As(err, &fe) {
		return err
	}
	return errs.Unavailable("courier_unreachable", "Couldn't reach "+info.Name+". Try again in a minute.", err)
}

// webhookKeyOK checks the key in a webhook's URL against the account's.
func webhookKeyOK(a account, key string) bool {
	return a.Settings.WebhookKey != "" && subtle.ConstantTimeCompare([]byte(a.Settings.WebhookKey), []byte(key)) == 1
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// Catalog lists the courier integrations (ops console: availability per country).
func (s *Service) Catalog() []Info {
	out := make([]Info, 0, len(carrierOrder))
	for _, name := range carrierOrder {
		if c, ok := s.carriers[name]; ok {
			out = append(out, c.Info())
		}
	}
	return out
}

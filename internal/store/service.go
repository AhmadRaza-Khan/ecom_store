// Package store creates and configures stores (specs 06): the creation wizard
// API, resumable provisioning, store details, setup guide and launch.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/billing"
	"github.com/ecom-platform/ecom/internal/billing/billingdb"
	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/notify"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/i18n"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/money"
	"github.com/ecom-platform/ecom/internal/store/storedb"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

var (
	ErrHandleTaken = errs.Conflict("handle_taken", "This store address is already taken. Try another.")
	ErrNotFound    = errs.NotFound("store_not_found", "Store not found.")
)

// Orgs answers organization questions for store creation (implemented by the
// partner module, which in turn uses this package for development stores).
type Orgs interface {
	// CanCreateStore checks the user may create stores in org (owner/admin/builder).
	CanCreateStore(ctx context.Context, userID, orgID uuid.UUID) error
	// PersonalOrg returns (creating if needed) the user's merchant organization.
	PersonalOrg(ctx context.Context, u identity.User) (uuid.UUID, error)
	OrgName(ctx context.Context, orgID uuid.UUID) (string, error)
}

type Config struct {
	StorefrontDomain  string // myecom.com: stores live at {handle}.{StorefrontDomain}
	AdminURL          string
	TrialAllowsLaunch bool // business switch (specs 06 §5)
	// StorefrontPort is appended to storefront links when set (local dev
	// behind Caddy on :8443); production uses the default HTTPS port.
	StorefrontPort string
}

type Service struct {
	cfg      Config
	platform *pgxpool.Pool
	tdb      *db.TenantDB
	rc       redis.Cmdable
	jobs     *jobs.Client
	ids      *identity.Service
	billing  *billing.Service
	notify   *notify.Service
	stores   *tenancy.Resolver
	orgs     Orgs
	log      *slog.Logger

	steps    []Step
	guide    []GuideItem
	launchCk []LaunchCheck
}

func NewService(cfg Config, platform *pgxpool.Pool, tdb *db.TenantDB, rc redis.Cmdable, jc *jobs.Client, ids *identity.Service,
	bill *billing.Service, n *notify.Service, stores *tenancy.Resolver, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, platform: platform, tdb: tdb, rc: rc, jobs: jc, ids: ids, billing: bill, notify: n, stores: stores, log: log}
	s.registerDefaults()
	return s
}

func (s *Service) SetOrgs(o Orgs) { s.orgs = o }

func (s *Service) StorefrontHost(handle string) string { return handle + "." + s.cfg.StorefrontDomain }

// StorefrontURL is the link merchants open (with the dev port when set).
func (s *Service) StorefrontURL(handle string) string {
	return StorefrontURLFor(s.cfg.StorefrontDomain, s.cfg.StorefrontPort, handle)
}

// StorefrontURLFor builds https://{handle}.{domain}[:port] (processes
// without a store.Service, like the storefront).
func StorefrontURLFor(domain, port, handle string) string {
	u := "https://" + handle + "." + domain
	if port != "" {
		u += ":" + port
	}
	return u
}

func (s *Service) adminURL(handle string) string {
	return strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + handle
}

// ---------- handles ----------

type HandleCheck struct {
	Handle    string `json:"handle"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"` // length | characters | reserved | not_allowed | taken
	URL       string `json:"url"`
}

// CheckHandle validates a handle, or suggests one from a store name, and finds
// a free variant (name, name-2, ...) when it is taken.
func (s *Service) CheckHandle(ctx context.Context, handle, name string) (HandleCheck, error) {
	suggest := handle == ""
	if suggest {
		handle = Slugify(name)
		if len(handle) < minHandle {
			handle = strings.Trim(handle+"-store", "-")
		}
	}
	handle = strings.ToLower(strings.TrimSpace(handle))
	out := HandleCheck{Handle: handle, URL: s.StorefrontURL(handle)}
	if p := HandleProblem(handle); p != "" {
		out.Reason = p
		return out, nil
	}
	q := storedb.New(s.platform)
	for i := 1; i <= 20; i++ {
		candidate := handle
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d", strings.TrimRight(handle[:min(len(handle), maxHandle-4)], "-"), i)
		}
		taken, err := q.HandleTaken(ctx, candidate)
		if err != nil {
			return out, err
		}
		if !taken {
			out.Handle, out.Available, out.URL = candidate, true, s.StorefrontURL(candidate)
			out.Reason = ""
			return out, nil
		}
		out.Reason = "taken"
		if !suggest {
			return out, nil // an explicit handle is not silently changed
		}
	}
	return out, nil
}

// ---------- creation ----------

type CreateInput struct {
	OrgID       *uuid.UUID `json:"org_id"`
	Name        string     `json:"name"`
	Handle      string     `json:"handle"`
	Country     string     `json:"country"`
	Currency    string     `json:"currency"`
	Locales     []string   `json:"locales"`
	Sells       []string   `json:"sells"`
	Industry    string     `json:"industry"`
	ThemeKey    string     `json:"theme_key"`
	Color       string     `json:"color"`
	LogoAssetID *uuid.UUID `json:"logo_asset_id"`
	SeedDemo    bool       `json:"seed_demo"`
	Plan        string     `json:"plan"`
	Development bool       `json:"-"` // set by the partner module only
}

type Created struct {
	StoreID uuid.UUID `json:"store_id"`
	Handle  string    `json:"handle"`
	Status  string    `json:"status"`
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// Create inserts the store, its owner membership and settings, and queues
// provisioning, all in one transaction (specs 06 §2 step 1). The rest happens
// in the resumable store.provision job.
func (s *Service) Create(ctx context.Context, user identity.User, in CreateInput) (Created, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 255 {
		return Created{}, errs.Invalid("invalid_name", "Enter a store name.", errs.FieldError{Field: "name", Code: "required", Message: "Enter a store name."})
	}
	handle := strings.ToLower(strings.TrimSpace(in.Handle))
	if handle == "" {
		handle = Slugify(name)
	}
	if p := HandleProblem(handle); p != "" {
		return Created{}, errs.Invalid("invalid_handle", "This store address can't be used ("+p+").",
			errs.FieldError{Field: "handle", Code: p, Message: "This store address can't be used."})
	}
	defs, ok := DefaultsFor(in.Country)
	if !ok {
		return Created{}, errs.Invalid("invalid_country", "This country is not supported yet.", errs.FieldError{Field: "country", Code: "unsupported"})
	}
	currency := strings.ToUpper(in.Currency)
	if currency == "" {
		currency = defs.Currency
	}
	if !money.Currency(currency).Valid() {
		return Created{}, errs.Invalid("invalid_currency", "Unknown currency.", errs.FieldError{Field: "currency", Code: "invalid"})
	}
	locales := in.Locales
	if len(locales) == 0 {
		locales = defs.Locales
	}
	for _, l := range locales {
		if !slices.Contains(i18n.Supported, l) {
			return Created{}, errs.Invalid("invalid_locale", "Unsupported language: "+l)
		}
	}
	if in.Color != "" && !validColor(in.Color) {
		return Created{}, errs.Invalid("invalid_color", "Colour must be like #1a2b3c.")
	}
	if user.Status != "active" {
		return Created{}, authz.ErrForbidden
	}
	if s.orgs == nil {
		return Created{}, errs.Internal(errors.New("store: organizations not wired"))
	}
	var orgID uuid.UUID
	if in.OrgID != nil {
		orgID = *in.OrgID
		if err := s.orgs.CanCreateStore(ctx, user.ID, orgID); err != nil {
			return Created{}, err
		}
	} else {
		id, err := s.orgs.PersonalOrg(ctx, user)
		if err != nil {
			return Created{}, err
		}
		orgID = id
	}
	orgName, err := s.orgs.OrgName(ctx, orgID)
	if err != nil {
		return Created{}, errs.Internal(err)
	}

	params, _ := json.Marshal(map[string]any{"theme_key": in.ThemeKey, "color": in.Color, "logo_asset_id": in.LogoAssetID,
		"seed_demo": in.SeedDemo, "plan": in.Plan, "development": in.Development})
	brand, _ := json.Marshal(map[string]any{"primary_color": cmpOr(in.Color, "#1c1917"), "logo_asset_id": in.LogoAssetID})
	storeID := ids.New()
	err = pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		if !in.Development {
			if err := s.billing.CanStartTrial(ctx, billingdb.New(tx), orgID); err != nil {
				return err
			}
		}
		q := storedb.New(tx)
		if _, err := q.InsertStore(ctx, storedb.InsertStoreParams{
			ID: storeID, Handle: handle, Name: name, Country: strings.ToUpper(in.Country), Currency: currency,
			Timezone: defs.Timezone, PrimaryLocale: locales[0], EnabledLocales: locales, OrgID: &orgID,
			IsDevelopment: in.Development, CreatedBy: &user.ID,
		}); err != nil {
			if isUnique(err) {
				return ErrHandleTaken // concurrent creation with the same handle: exactly one wins
			}
			return err
		}
		if err := q.InsertOwnerMember(ctx, storedb.InsertOwnerMemberParams{StoreID: storeID, UserID: user.ID}); err != nil {
			return err
		}
		contact := user.Email
		if err := q.InsertStoreSettings(ctx, storedb.InsertStoreSettingsParams{StoreID: storeID, LegalName: orgName,
			ContactEmail: &contact, SenderEmailName: name, Brand: brand, Sells: nonNil(in.Sells), Industry: in.Industry}); err != nil {
			return err
		}
		if err := q.InsertProvisioning(ctx, storedb.InsertProvisioningParams{StoreID: storeID, Params: params}); err != nil {
			return err
		}
		_, err := s.jobs.InsertTx(ctx, tx, ProvisionArgs{Store: jobs.Store{ID: storeID}}, nil)
		return err
	})
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return Created{}, err
		}
		return Created{}, errs.Internal(err)
	}
	return Created{StoreID: storeID, Handle: handle, Status: "provisioning"}, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func validColor(c string) bool {
	if len(c) != 7 || c[0] != '#' {
		return false
	}
	for _, r := range c[1:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

// ---------- store info (notify.StoreDirectory) ----------

func (s *Service) Info(ctx context.Context, storeID uuid.UUID) (notify.StoreInfo, error) {
	st, err := storedb.New(s.platform).GetStore(ctx, storeID)
	if err != nil {
		return notify.StoreInfo{}, err
	}
	info := notify.StoreInfo{Name: st.Name, Locale: st.PrimaryLocale, AdminURL: s.adminURL(st.Handle)}
	if set, err := storedb.New(s.platform).GetStoreSettings(ctx, storeID); err == nil {
		var brand struct {
			PrimaryColor string `json:"primary_color"`
		}
		_ = json.Unmarshal(set.Brand, &brand)
		info.PrimaryColor = brand.PrimaryColor
		if set.ContactEmail != nil {
			info.ContactEmail = *set.ContactEmail
		}
	}
	return info, nil
}

// ---------- settings > general ----------

type General struct {
	Name              string          `json:"name"`
	Handle            string          `json:"handle"`
	Country           string          `json:"country"`
	Currency          string          `json:"currency"`
	Timezone          string          `json:"timezone"`
	WeightUnit        string          `json:"weight_unit"`
	UnitSystem        string          `json:"unit_system"`
	LegalName         string          `json:"legal_name"`
	TaxRegistrationNo string          `json:"tax_registration_no"`
	Address           json.RawMessage `json:"address"`
	ContactEmail      string          `json:"contact_email"`
	SenderName        string          `json:"sender_name"`
	SupportPhone      string          `json:"support_phone"`
	OrderPrefix       string          `json:"order_prefix"`
	OrderSuffix       string          `json:"order_suffix"`
	Brand             json.RawMessage `json:"brand"`
	StoreVersion      int32           `json:"store_version"`
	SettingsVersion   int32           `json:"settings_version"`
}

func storeID(ctx context.Context) uuid.UUID {
	sc, _ := tenancy.FromContext(ctx)
	return sc.ID
}

func (s *Service) General(ctx context.Context) (General, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return General{}, err
	}
	id := storeID(ctx)
	st, err := storedb.New(s.platform).GetStore(ctx, id)
	if err != nil {
		return General{}, ErrNotFound
	}
	var set storedb.StoreSetting
	err = s.tdb.WithStore(ctx, id, func(tx db.TenantTx) error {
		var err error
		set, err = storedb.New(tx).GetStoreSettings(ctx, id)
		return err
	})
	if err != nil {
		return General{}, errs.Internal(err)
	}
	g := General{Name: st.Name, Handle: st.Handle, Country: st.Country, Currency: st.Currency, Timezone: st.Timezone,
		WeightUnit: st.WeightUnit, UnitSystem: st.UnitSystem, LegalName: set.LegalName, TaxRegistrationNo: set.TaxRegistrationNo,
		Address: set.Address, SenderName: set.SenderEmailName, SupportPhone: set.SupportPhone, OrderPrefix: set.OrderPrefix,
		OrderSuffix: set.OrderSuffix, Brand: set.Brand, StoreVersion: st.Version, SettingsVersion: set.Version}
	if set.ContactEmail != nil {
		g.ContactEmail = *set.ContactEmail
	}
	return g, nil
}

// UpdateGeneral saves Settings > General with optimistic concurrency (both the
// global store row and the tenant settings row carry versions).
func (s *Service) UpdateGeneral(ctx context.Context, in General) (General, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return General{}, err
	}
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 255 {
		return General{}, errs.Invalid("invalid_name", "Enter a store name.")
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil || in.Timezone == "" {
		return General{}, errs.Invalid("invalid_timezone", "Unknown time zone.")
	}
	if in.ContactEmail != "" {
		if _, err := identity.NormalizeEmail(in.ContactEmail); err != nil {
			return General{}, err
		}
	}
	if len(in.OrderPrefix) > 10 || len(in.OrderSuffix) > 10 {
		return General{}, errs.Invalid("invalid_order_format", "Order prefix and suffix can be at most 10 characters.")
	}
	if len(in.Address) == 0 {
		in.Address = json.RawMessage("{}")
	}
	if len(in.Brand) == 0 {
		in.Brand = json.RawMessage("{}")
	}
	before, err := s.General(ctx)
	if err != nil {
		return General{}, err
	}
	id := storeID(ctx)
	err = pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		_, err := storedb.New(tx).UpdateStoreDetails(ctx, storedb.UpdateStoreDetailsParams{ID: id, Name: strings.TrimSpace(in.Name),
			Timezone: in.Timezone, WeightUnit: in.WeightUnit, UnitSystem: in.UnitSystem, Version: in.StoreVersion})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "These settings were changed by someone else. Reload and try again.")
		}
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23514" {
			return errs.Invalid("invalid_units", "Unknown weight unit or unit system.")
		}
		return err
	})
	if err != nil {
		return General{}, wrap(err)
	}
	var email *string
	if in.ContactEmail != "" {
		e := strings.ToLower(in.ContactEmail)
		email = &e
	}
	err = s.tdb.WithStore(ctx, id, func(tx db.TenantTx) error {
		if _, err := storedb.New(tx).UpdateStoreSettings(ctx, storedb.UpdateStoreSettingsParams{StoreID: id, LegalName: in.LegalName,
			TaxRegistrationNo: in.TaxRegistrationNo, Address: in.Address, ContactEmail: email, SenderEmailName: in.SenderName,
			SupportPhone: in.SupportPhone, OrderPrefix: in.OrderPrefix, OrderSuffix: in.OrderSuffix, Brand: in.Brand,
			Version: in.SettingsVersion}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.Conflict("version_conflict", "These settings were changed by someone else. Reload and try again.")
			}
			return err
		}
		after := in
		after.Handle, after.Country, after.Currency = before.Handle, before.Country, before.Currency
		after.StoreVersion, after.SettingsVersion = before.StoreVersion, before.SettingsVersion
		return audit.Write(ctx, tx, audit.Entry{Action: "store.settings_updated", ResourceType: "store", ResourceID: id.String(),
			Changes: audit.Diff(before, after)})
	})
	if err != nil {
		return General{}, wrap(err)
	}
	_ = s.stores.InvalidateStore(ctx, id) // name/timezone appear in cached StoreContext
	return s.General(ctx)
}

func wrap(err error) error {
	var e *errs.Error
	if errors.As(err, &e) {
		return err
	}
	return errs.Internal(err)
}

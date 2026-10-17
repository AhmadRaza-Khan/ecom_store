package tax

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
	"github.com/sooquna/sooquna/internal/tax/taxdb"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// GCC countries always appear in the settings list (specs 15 seeds them).
var GCC = []string{"AE", "SA", "QA", "KW", "BH", "OM"}

var (
	ErrRegistrationNotFound = errs.NotFound("registration_not_found", "Registration not found.")
	ErrOverrideNotFound     = errs.NotFound("override_not_found", "Override not found.")
	countryRe               = regexp.MustCompile(`^[A-Z]{2}$`)
	numberRe                = regexp.MustCompile(`^[A-Za-z0-9 \-/.]{0,64}$`)
)

type Service struct {
	tdb     *db.TenantDB
	catalog *catalog.Service
	log     *slog.Logger
}

func NewService(tdb *db.TenantDB, cat *catalog.Service, log *slog.Logger) *Service {
	return &Service{tdb: tdb, catalog: cat, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx, q *taxdb.Queries) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error { return fn(tx, taxdb.New(tx)) })
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- numeric <-> Rate ----------

func numericRate(n pgtype.Numeric) Rate {
	if !n.Valid || n.Int == nil {
		return 0
	}
	// value = Int × 10^Exp; Rate = value × 10^4 (numeric(6,4) keeps it exact)
	v := new(big.Int).Set(n.Int)
	if e := int64(n.Exp) + 4; e >= 0 {
		v.Mul(v, new(big.Int).Exp(big.NewInt(10), big.NewInt(e), nil))
	} else {
		v.Quo(v, new(big.Int).Exp(big.NewInt(10), big.NewInt(-e), nil))
	}
	return Rate(v.Int64())
}

func rateNumeric(r Rate) pgtype.Numeric {
	var n pgtype.Numeric
	_ = n.Scan(r.Fraction())
	return n
}

func dateOf(d pgtype.Date) string {
	if !d.Valid {
		return ""
	}
	return d.Time.Format(time.DateOnly)
}

func parseDate(field, s string) (pgtype.Date, error) {
	if s == "" {
		return pgtype.Date{Time: time.Now().UTC().Truncate(24 * time.Hour), Valid: true}, nil
	}
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return pgtype.Date{}, fieldErr(field, "invalid", "Use a date like 2026-01-31.")
	}
	return pgtype.Date{Time: t, Valid: true}, nil
}

// ---------- settings ----------

type SettingsView struct {
	PricesIncludeTax    bool   `json:"prices_include_tax"`
	ChargeTaxOnShipping bool   `json:"charge_tax_on_shipping"`
	Rounding            string `json:"rounding"`     // per_line | per_invoice
	DisplayMode         string `json:"display_mode"` // inclusive | exclusive (storefront prices)
	Version             int32  `json:"version"`
}

func settingsView(t taxdb.TaxSetting) SettingsView {
	return SettingsView{PricesIncludeTax: t.PricesIncludeTax, ChargeTaxOnShipping: t.ChargeTaxOnShipping, Rounding: t.Rounding,
		DisplayMode: t.DisplayMode, Version: t.Version}
}

func settingsOf(ctx context.Context, tx db.TenantTx, q *taxdb.Queries) (taxdb.TaxSetting, error) {
	if err := q.EnsureTaxSettings(ctx, tx.StoreID()); err != nil {
		return taxdb.TaxSetting{}, err
	}
	return q.GetTaxSettings(ctx, tx.StoreID())
}

func (s *Service) Settings(ctx context.Context) (SettingsView, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return SettingsView{}, err
	}
	var out SettingsView
	err := s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		t, err := settingsOf(ctx, tx, q)
		out = settingsView(t)
		return err
	})
	return out, err
}

func (s *Service) UpdateSettings(ctx context.Context, in SettingsView) (SettingsView, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return SettingsView{}, err
	}
	if in.Rounding != "per_line" && in.Rounding != "per_invoice" {
		return SettingsView{}, fieldErr("rounding", "invalid", "Choose per line or per invoice.")
	}
	if in.DisplayMode != "inclusive" && in.DisplayMode != "exclusive" {
		return SettingsView{}, fieldErr("display_mode", "invalid", "Choose inclusive or exclusive.")
	}
	var out SettingsView
	err := s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		cur, err := settingsOf(ctx, tx, q)
		if err != nil {
			return err
		}
		t, err := q.UpdateTaxSettings(ctx, taxdb.UpdateTaxSettingsParams{StoreID: tx.StoreID(), PricesIncludeTax: in.PricesIncludeTax,
			ChargeTaxOnShipping: in.ChargeTaxOnShipping, Rounding: in.Rounding, DisplayMode: in.DisplayMode, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "These settings were changed by someone else. Reload to see their changes.")
		}
		if err != nil {
			return err
		}
		out = settingsView(t)
		return audit.Write(ctx, tx, audit.Entry{Action: "tax_settings.updated", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Changes: audit.Diff(settingsView(cur), out)})
	})
	return out, err
}

// ---------- registrations ----------

type Registration struct {
	ID                 uuid.UUID `json:"id"`
	Country            string    `json:"country"`
	Number             string    `json:"number"`
	NameOnRegistration string    `json:"name_on_registration"`
	EffectiveFrom      string    `json:"effective_from"`
	Active             bool      `json:"active"`
}

type RegistrationInput struct {
	Country            string `json:"country"` // create only
	Number             string `json:"number"`
	NameOnRegistration string `json:"name_on_registration"`
	EffectiveFrom      string `json:"effective_from"`
	Active             *bool  `json:"active"`
}

func registrationView(r taxdb.TaxRegistration) Registration {
	return Registration{ID: r.ID, Country: r.Country, Number: r.Number, NameOnRegistration: r.NameOnRegistration,
		EffectiveFrom: dateOf(r.EffectiveFrom), Active: r.Active}
}

func (s *Service) Registrations(ctx context.Context) ([]Registration, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return nil, err
	}
	out := []Registration{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *taxdb.Queries) error {
		rows, err := q.ListRegistrations(ctx)
		for _, r := range rows {
			out = append(out, registrationView(r))
		}
		return err
	})
	return out, err
}

func validRegistration(in *RegistrationInput) (pgtype.Date, error) {
	in.Number = strings.TrimSpace(in.Number)
	in.NameOnRegistration = strings.TrimSpace(in.NameOnRegistration)
	if !numberRe.MatchString(in.Number) {
		return pgtype.Date{}, fieldErr("number", "invalid", "Registration numbers use letters, digits and dashes (up to 64).")
	}
	if utf8.RuneCountInString(in.NameOnRegistration) > 255 {
		return pgtype.Date{}, fieldErr("name_on_registration", "too_long", "The name is too long.")
	}
	return parseDate("effective_from", in.EffectiveFrom)
}

func (s *Service) CreateRegistration(ctx context.Context, in RegistrationInput) (Registration, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return Registration{}, err
	}
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	if !countryRe.MatchString(in.Country) {
		return Registration{}, fieldErr("country", "invalid", "Choose a country.")
	}
	from, err := validRegistration(&in)
	if err != nil {
		return Registration{}, err
	}
	active := in.Active == nil || *in.Active
	var out Registration
	err = s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		r, err := q.InsertRegistration(ctx, taxdb.InsertRegistrationParams{StoreID: tx.StoreID(), ID: ids.New(), Country: in.Country,
			Number: in.Number, NameOnRegistration: in.NameOnRegistration, EffectiveFrom: from, Active: active})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return fieldErr("country", "taken", "This country already has a registration.")
		}
		if err != nil {
			return err
		}
		out = registrationView(r)
		return audit.Write(ctx, tx, audit.Entry{Action: "tax_registration.created", ResourceType: "tax_registration", ResourceID: r.ID.String(),
			Metadata: map[string]any{"country": r.Country, "active": r.Active}})
	})
	return out, err
}

func (s *Service) UpdateRegistration(ctx context.Context, id uuid.UUID, in RegistrationInput) (Registration, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return Registration{}, err
	}
	var out Registration
	err := s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		cur, err := q.GetRegistration(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRegistrationNotFound
		}
		if err != nil {
			return err
		}
		if in.EffectiveFrom == "" {
			in.EffectiveFrom = dateOf(cur.EffectiveFrom)
		}
		from, err := validRegistration(&in)
		if err != nil {
			return err
		}
		active := cur.Active
		if in.Active != nil {
			active = *in.Active
		}
		r, err := q.UpdateRegistration(ctx, taxdb.UpdateRegistrationParams{ID: id, Number: in.Number, NameOnRegistration: in.NameOnRegistration,
			EffectiveFrom: from, Active: active})
		if err != nil {
			return err
		}
		out = registrationView(r)
		return audit.Write(ctx, tx, audit.Entry{Action: "tax_registration.updated", ResourceType: "tax_registration", ResourceID: id.String(),
			Changes: audit.Diff(registrationView(cur), out)})
	})
	return out, err
}

func (s *Service) DeleteRegistration(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		n, err := q.DeleteRegistration(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrRegistrationNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "tax_registration.deleted", ResourceType: "tax_registration", ResourceID: id.String()})
	})
}

// ---------- overrides ----------

type OverrideView struct {
	ID          uuid.UUID  `json:"id"`
	Scope       string     `json:"scope"`
	ScopeID     *uuid.UUID `json:"scope_id"`
	ScopeTitle  string     `json:"scope_title,omitempty"`
	Country     string     `json:"country"`
	Region      string     `json:"region"`
	RatePercent string     `json:"rate_percent"`
	Name        string     `json:"name"`
}

type OverrideInput struct {
	Scope       string     `json:"scope"`    // create only
	ScopeID     *uuid.UUID `json:"scope_id"` // create only
	Country     string     `json:"country"`  // create only
	Region      string     `json:"region"`
	RatePercent string     `json:"rate_percent"`
	Name        string     `json:"name"`
}

func overrideView(o taxdb.StoreTaxOverride) OverrideView {
	return OverrideView{ID: o.ID, Scope: o.Scope, ScopeID: o.ScopeID, Country: o.Country, Region: o.Region,
		RatePercent: numericRate(o.Rate).Percent(), Name: o.Name}
}

func (s *Service) Overrides(ctx context.Context) ([]OverrideView, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return nil, err
	}
	out := []OverrideView{}
	err := s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		rows, err := q.ListOverrides(ctx)
		if err != nil {
			return err
		}
		for _, o := range rows {
			v := overrideView(o)
			if o.ScopeID != nil {
				v.ScopeTitle = scopeTitle(ctx, tx, o.Scope, *o.ScopeID)
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// scopeTitle names the product or collection an override targets.
func scopeTitle(ctx context.Context, tx db.TenantTx, scope string, id uuid.UUID) string {
	table := map[string]string{"product": "products", "collection": "collections"}[scope]
	if table == "" {
		return ""
	}
	var title string
	if err := tx.QueryRow(ctx, "SELECT title FROM "+table+" WHERE id = $1", id).Scan(&title); err != nil {
		return ""
	}
	return title
}

func validOverride(in *OverrideInput) (Rate, error) {
	in.Region = strings.ToUpper(strings.TrimSpace(in.Region))
	in.Name = strings.TrimSpace(in.Name)
	if len(in.Region) > 16 {
		return 0, fieldErr("region", "invalid", "Use a region code.")
	}
	if utf8.RuneCountInString(in.Name) > 100 {
		return 0, fieldErr("name", "too_long", "The name is too long.")
	}
	r, err := ParsePercent(in.RatePercent)
	if err != nil {
		return 0, fieldErr("rate_percent", "invalid", "Enter a rate from 0 to 99.99%.")
	}
	return r, nil
}

func (s *Service) CreateOverride(ctx context.Context, in OverrideInput) (OverrideView, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return OverrideView{}, err
	}
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	if !countryRe.MatchString(in.Country) {
		return OverrideView{}, fieldErr("country", "invalid", "Choose a country.")
	}
	if !slices.Contains([]string{"country", "product", "collection", "shipping"}, in.Scope) {
		return OverrideView{}, fieldErr("scope", "invalid", "Choose what the rate applies to.")
	}
	needsID := in.Scope == "product" || in.Scope == "collection"
	if needsID != (in.ScopeID != nil) {
		return OverrideView{}, fieldErr("scope_id", "required", "Choose a product or collection.")
	}
	rate, err := validOverride(&in)
	if err != nil {
		return OverrideView{}, err
	}
	var out OverrideView
	err = s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		if needsID && scopeTitle(ctx, tx, in.Scope, *in.ScopeID) == "" {
			return fieldErr("scope_id", "not_found", "That "+in.Scope+" doesn't exist.")
		}
		o, err := q.InsertOverride(ctx, taxdb.InsertOverrideParams{StoreID: tx.StoreID(), ID: ids.New(), Scope: in.Scope, ScopeID: in.ScopeID,
			Country: in.Country, Region: in.Region, Rate: rateNumeric(rate), Name: in.Name})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return fieldErr("scope", "taken", "There's already a rate for this in this country and region.")
		}
		if err != nil {
			return err
		}
		out = overrideView(o)
		if o.ScopeID != nil {
			out.ScopeTitle = scopeTitle(ctx, tx, o.Scope, *o.ScopeID)
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "tax_override.created", ResourceType: "tax_override", ResourceID: o.ID.String(),
			Metadata: map[string]any{"scope": o.Scope, "country": o.Country, "region": o.Region, "rate": out.RatePercent}})
	})
	return out, err
}

func (s *Service) UpdateOverride(ctx context.Context, id uuid.UUID, in OverrideInput) (OverrideView, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return OverrideView{}, err
	}
	rate, err := validOverride(&in)
	if err != nil {
		return OverrideView{}, err
	}
	var out OverrideView
	err = s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		cur, err := q.GetOverride(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOverrideNotFound
		}
		if err != nil {
			return err
		}
		o, err := q.UpdateOverride(ctx, taxdb.UpdateOverrideParams{ID: id, Region: in.Region, Rate: rateNumeric(rate), Name: in.Name})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return fieldErr("region", "taken", "There's already a rate for this region.")
		}
		if err != nil {
			return err
		}
		out = overrideView(o)
		if o.ScopeID != nil {
			out.ScopeTitle = scopeTitle(ctx, tx, o.Scope, *o.ScopeID)
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "tax_override.updated", ResourceType: "tax_override", ResourceID: id.String(),
			Changes: audit.Diff(overrideView(cur), out)})
	})
	return out, err
}

func (s *Service) DeleteOverride(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		n, err := q.DeleteOverride(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrOverrideNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "tax_override.deleted", ResourceType: "tax_override", ResourceID: id.String()})
	})
}

// ---------- default rates and the countries list ----------

type RateView struct {
	Country       string            `json:"country"`
	Region        string            `json:"region"`
	RatePercent   string            `json:"rate_percent"`
	Name          string            `json:"name"`  // English
	Names         map[string]string `json:"names"` // translations, by language
	EffectiveFrom string            `json:"effective_from"`
	EffectiveTo   string            `json:"effective_to,omitempty"`
}

func rateView(r taxdb.TaxRate) RateView {
	return RateView{Country: r.Country, Region: r.Region, RatePercent: numericRate(r.Rate).Percent(), Name: r.Name, Names: names(r.Names),
		EffectiveFrom: dateOf(r.EffectiveFrom), EffectiveTo: dateOf(r.EffectiveTo)}
}

// Rates lists the platform's default rates with their history.
func (s *Service) Rates(ctx context.Context) ([]RateView, error) {
	out := []RateView{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *taxdb.Queries) error {
		rows, err := q.AllRates(ctx)
		for _, r := range rows {
			out = append(out, rateView(r))
		}
		return err
	})
	return out, err
}

// CountryView is one row of Settings > Taxes: the rate that applies today,
// whether the store collects there, and its registration.
type CountryView struct {
	Country      string        `json:"country"`
	RatePercent  string        `json:"rate_percent"` // what applies today (store override or default)
	DefaultRate  string        `json:"default_rate"` // platform default, "" when none
	RateSource   string        `json:"rate_source"`  // default | override:country | none
	Name         string        `json:"name"`
	Collecting   bool          `json:"collecting"`
	Registration *Registration `json:"registration"`
	Overrides    int           `json:"overrides"`
}

func (s *Service) Countries(ctx context.Context) ([]CountryView, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return nil, err
	}
	var out []CountryView
	err := s.inStore(ctx, func(tx db.TenantTx, q *taxdb.Queries) error {
		cfg, err := s.config(ctx, tx, q, time.Now())
		if err != nil {
			return err
		}
		regs, err := q.ListRegistrations(ctx)
		if err != nil {
			return err
		}
		countries := slices.Clone(GCC)
		if c := current(ctx).Country; c != "" && !slices.Contains(countries, c) {
			countries = append([]string{c}, countries...)
		}
		byCountry := map[string]*Registration{}
		for _, r := range regs {
			v := registrationView(r)
			byCountry[r.Country] = &v
			if !slices.Contains(countries, r.Country) {
				countries = append(countries, r.Country)
			}
		}
		overrides := map[string]int{}
		for _, o := range cfg.Overrides {
			overrides[o.Country]++
			if !slices.Contains(countries, o.Country) {
				countries = append(countries, o.Country)
			}
		}
		for _, c := range countries {
			v := CountryView{Country: c, Registration: byCountry[c], Collecting: cfg.Collecting[c], Overrides: overrides[c], RateSource: "none"}
			for _, d := range cfg.Defaults {
				if d.Country == c && d.Region == "" {
					v.DefaultRate, v.Name = d.Rate.Percent(), d.Name
				}
			}
			if r, ok := cfg.countryRate(c, ""); ok {
				v.RatePercent, v.RateSource, v.Name = r.rate.Percent(), r.source, r.title
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// ---------- calculation ----------

// config loads the store's tax configuration as of at.
func (s *Service) config(ctx context.Context, tx db.TenantTx, q *taxdb.Queries, at time.Time) (Config, error) {
	st, err := settingsOf(ctx, tx, q)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Settings: Settings{PricesIncludeTax: st.PricesIncludeTax, ChargeTaxOnShipping: st.ChargeTaxOnShipping, Rounding: st.Rounding},
		Collecting: map[string]bool{}}
	day := pgtype.Date{Time: at.UTC().Truncate(24 * time.Hour), Valid: true}
	rates, err := q.RatesOn(ctx, day)
	if err != nil {
		return Config{}, err
	}
	for _, r := range rates {
		cfg.Defaults = append(cfg.Defaults, DefaultRate{Country: r.Country, Region: r.Region, Rate: numericRate(r.Rate), Name: r.Name, Names: names(r.Names)})
	}
	regs, err := q.ListRegistrations(ctx)
	if err != nil {
		return Config{}, err
	}
	for _, r := range regs {
		if r.Active && (!r.EffectiveFrom.Valid || !r.EffectiveFrom.Time.After(day.Time)) {
			cfg.Collecting[r.Country] = true
		}
	}
	overrides, err := q.ListOverrides(ctx)
	if err != nil {
		return Config{}, err
	}
	for _, o := range overrides {
		ov := Override{Scope: o.Scope, Country: o.Country, Region: o.Region, Rate: numericRate(o.Rate), Name: o.Name}
		if o.ScopeID != nil {
			ov.ScopeID = *o.ScopeID
		}
		cfg.Overrides = append(cfg.Overrides, ov)
	}
	return cfg, nil
}

// Calculate computes taxes inside the caller's transaction (checkout and
// orders, modules 11 and 13). at picks the rates in force.
func (s *Service) Calculate(ctx context.Context, tx db.TenantTx, at time.Time, in Input) (Result, error) {
	cfg, err := s.config(ctx, tx, taxdb.New(tx), at)
	if err != nil {
		return Result{}, err
	}
	return cfg.Calculate(in)
}

// PreviewInput is the tax calculator in settings: real variants, a
// destination and optional discount/shipping, in store-currency decimals.
type PreviewInput struct {
	Country string `json:"country"`
	Region  string `json:"region"`
	Lines   []struct {
		VariantID uuid.UUID `json:"variant_id"`
		Quantity  int64     `json:"quantity"`
	} `json:"lines"`
	OrderDiscount  string `json:"order_discount"`
	Shipping       string `json:"shipping"`
	CustomerExempt bool   `json:"customer_exempt"`
}

// PreviewLine adds the product title to a result line.
type PreviewLine struct {
	LineResult
	Title string `json:"title"`
}

type Preview struct {
	Result
	Lines []PreviewLine `json:"lines"`
}

func (s *Service) Preview(ctx context.Context, in PreviewInput) (Preview, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return Preview{}, err
	}
	sc := current(ctx)
	if len(in.Lines) == 0 || len(in.Lines) > 50 {
		return Preview{}, fieldErr("lines", "required", "Add 1 to 50 products.")
	}
	amount := func(field, v string) (int64, error) {
		if strings.TrimSpace(v) == "" {
			return 0, nil
		}
		m, err := money.Parse(v, sc.Currency)
		if err != nil || m.Amount < 0 {
			return 0, fieldErr(field, "invalid", "Enter an amount like 10.00.")
		}
		return m.Amount, nil
	}
	discount, err := amount("order_discount", in.OrderDiscount)
	if err != nil {
		return Preview{}, err
	}
	shipping, err := amount("shipping", in.Shipping)
	if err != nil {
		return Preview{}, err
	}
	var out Preview
	err = s.inStore(ctx, func(tx db.TenantTx, _ *taxdb.Queries) error {
		idList := make([]uuid.UUID, len(in.Lines))
		for i, l := range in.Lines {
			idList[i] = l.VariantID
		}
		info, err := s.catalog.VariantTaxInfo(ctx, tx, idList)
		if err != nil {
			return err
		}
		ci := Input{Currency: sc.Currency, Country: strings.ToUpper(in.Country), Region: in.Region, OrderDiscount: discount,
			CustomerExempt: in.CustomerExempt}
		titles := make([]string, len(in.Lines))
		for i, l := range in.Lines {
			v, ok := info[l.VariantID]
			if !ok {
				return fieldErr("lines", "not_found", "A product in the list no longer exists.")
			}
			if l.Quantity < 1 || l.Quantity > 10000 {
				return fieldErr("lines", "invalid", "Quantities go from 1 to 10,000.")
			}
			titles[i] = v.Title
			ci.Lines = append(ci.Lines, Line{Key: l.VariantID.String(), ProductID: v.ProductID, CollectionIDs: v.CollectionIDs,
				Quantity: l.Quantity, UnitPrice: v.Price, Taxable: v.Taxable, TaxCode: v.TaxCode})
		}
		if shipping > 0 {
			ci.Shipping = []ShippingLine{{Key: "shipping", Title: "Shipping", Amount: shipping}}
		}
		res, err := s.Calculate(ctx, tx, time.Now(), ci)
		if err != nil {
			return err
		}
		out.Result = res
		out.Lines = make([]PreviewLine, len(res.Lines))
		for i, l := range res.Lines {
			out.Lines[i] = PreviewLine{LineResult: l, Title: titles[i]}
		}
		return nil
	})
	return out, err
}

// ---------- provisioning ----------

// ProvisioningStep creates tax settings and, when the home country has VAT,
// a registration so the store collects it (the merchant adds the number).
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "taxes", Run: func(ctx context.Context, st storedb.Store, _ store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			q := taxdb.New(tx)
			if err := q.EnsureTaxSettings(ctx, st.ID); err != nil {
				return err
			}
			regs, err := q.ListRegistrations(ctx)
			if err != nil || len(regs) > 0 {
				return err
			}
			rates, err := q.RatesOn(ctx, pgtype.Date{Time: time.Now().UTC().Truncate(24 * time.Hour), Valid: true})
			if err != nil {
				return err
			}
			for _, r := range rates {
				if r.Country == st.Country && r.Region == "" && numericRate(r.Rate) > 0 {
					_, err := q.InsertRegistration(ctx, taxdb.InsertRegistrationParams{StoreID: st.ID, ID: ids.New(), Country: st.Country,
						EffectiveFrom: pgtype.Date{Time: time.Now().UTC().Truncate(24 * time.Hour), Valid: true}, Active: true})
					return err
				}
			}
			return nil
		})
	}}
}

func names(raw []byte) map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal(raw, &out)
	return out
}

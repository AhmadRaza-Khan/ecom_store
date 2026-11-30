// Package localize is the store's languages and translations (specs 28):
// which languages the storefront offers, translated content with
// "outdated" tracking, CSV export/import, machine translation, and how
// prices, digits and dates are shown per language.
package localize

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Language is one storefront language the platform offers.
type Language struct {
	Code    string `json:"code"`
	Name    string `json:"name"`    // English name
	Endonym string `json:"endonym"` // in itself
	Dir     string `json:"dir"`     // ltr | rtl
}

// Languages a store can add: the Gulf's common shopper languages. Theme
// strings fall back to the theme's default where a theme has no file for
// a language; content translations work for all of them.
var Languages = []Language{
	{"en", "English", "English", "ltr"}, {"ar", "Arabic", "العربية", "rtl"}, {"ur", "Urdu", "اردو", "rtl"},
	{"fa", "Persian", "فارسی", "rtl"}, {"hi", "Hindi", "हिन्दी", "ltr"}, {"ml", "Malayalam", "മലയാളം", "ltr"},
	{"tl", "Filipino", "Filipino", "ltr"}, {"bn", "Bengali", "বাংলা", "ltr"}, {"fr", "French", "Français", "ltr"},
	{"tr", "Turkish", "Türkçe", "ltr"}, {"ru", "Russian", "Русский", "ltr"}, {"zh", "Chinese", "中文", "ltr"},
	{"es", "Spanish", "Español", "ltr"}, {"de", "German", "Deutsch", "ltr"},
}

// LanguageOf returns a language by code (nil when unknown).
func LanguageOf(code string) *Language {
	for i := range Languages {
		if Languages[i].Code == code {
			return &Languages[i]
		}
	}
	return nil
}

// Dir is a language's writing direction (specs 28 §1: rtl for ar, fa, ur, he).
func Dir(code string) string {
	switch strings.SplitN(code, "-", 2)[0] {
	case "ar", "fa", "ur", "he":
		return "rtl"
	}
	return "ltr"
}

// MaxLocales caps published languages whatever the plan (specs 28 §1).
const MaxLocales = 20

var (
	ErrUnknownLocale = errs.Invalid("unknown_locale", "This language isn't available.")
	ErrLocaleLimit   = errs.Conflict("locale_limit", "Your plan's language limit is reached. Upgrade to add more languages.")
	ErrPrimary       = errs.Conflict("locale_is_primary", "The primary language can't be unpublished or removed. Make another language primary first.")
	ErrNotAdded      = errs.NotFound("locale_not_found", "This language hasn't been added.")
)

// Plans tells how many languages a store's plan allows.
type Plans interface {
	Limit(ctx context.Context, storeID uuid.UUID, key string) (int64, error)
}

type Service struct {
	tdb      *db.TenantDB
	platform *pgxpool.Pool
	rc       redis.Cmdable
	stores   *tenancy.Resolver
	plans    Plans
	mt       Translator
	log      *slog.Logger
	seeders  []Seeder
}

func NewService(tdb *db.TenantDB, platform *pgxpool.Pool, rc redis.Cmdable, stores *tenancy.Resolver, plans Plans, mt Translator, log *slog.Logger) *Service {
	return &Service{tdb: tdb, platform: platform, rc: rc, stores: stores, plans: plans, mt: mt, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// ---------- store languages ----------

type StoreLocale struct {
	Language
	Published bool `json:"published"`
	Primary   bool `json:"primary"`
}

type LocalesView struct {
	Locales   []StoreLocale `json:"locales"`
	Available []Language    `json:"available"` // not added yet
	Limit     int           `json:"limit"`     // the plan's language limit
	Settings  Settings      `json:"settings"`
}

func (s *Service) locales(ctx context.Context, tx db.TenantTx) ([]StoreLocale, error) {
	primary := current(ctx).PrimaryLocale
	rows, err := tx.Query(ctx, `SELECT locale, published FROM store_locales ORDER BY created_at, locale`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (StoreLocale, error) {
		var l StoreLocale
		err := r.Scan(&l.Code, &l.Published)
		if lang := LanguageOf(l.Code); lang != nil {
			l.Language = *lang
		} else {
			l.Name, l.Endonym, l.Dir = l.Code, l.Code, Dir(l.Code)
		}
		l.Primary = l.Code == primary
		return l, err
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(list, func(a, b StoreLocale) int {
		switch {
		case a.Primary:
			return -1
		case b.Primary:
			return 1
		}
		return 0
	})
	return list, nil
}

func (s *Service) limit(ctx context.Context) int {
	n, err := s.plans.Limit(ctx, current(ctx).ID, "locales")
	if err != nil || n <= 0 {
		return 2
	}
	return int(min(n, MaxLocales))
}

// Locales lists the store's languages, the ones it can add, and settings.
func (s *Service) Locales(ctx context.Context) (LocalesView, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return LocalesView{}, err
	}
	var out LocalesView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if out.Locales, err = s.locales(ctx, tx); err != nil {
			return err
		}
		out.Settings, err = LoadSettings(ctx, tx)
		return err
	})
	if err != nil {
		return out, err
	}
	out.Available = []Language{}
	for _, l := range Languages {
		if !slices.ContainsFunc(out.Locales, func(x StoreLocale) bool { return x.Code == l.Code }) {
			out.Available = append(out.Available, l)
		}
	}
	out.Limit = s.limit(ctx)
	return out, nil
}

// syncStore mirrors the published languages into stores.enabled_locales
// (and the primary) and drops the cached store context.
func (s *Service) syncStore(ctx context.Context, tx db.TenantTx, primary string) error {
	rows, err := tx.Query(ctx, `SELECT locale FROM store_locales WHERE published ORDER BY created_at, locale`)
	if err != nil {
		return err
	}
	pub, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if i := slices.Index(pub, primary); i > 0 {
		pub = append([]string{primary}, slices.Delete(pub, i, i+1)...)
	}
	_, err = s.platform.Exec(ctx, `UPDATE stores SET enabled_locales = $2, primary_locale = $3, version = version + 1 WHERE id = $1`,
		tx.StoreID(), pub, primary)
	return err
}

func (s *Service) afterChange(ctx context.Context) {
	if s.stores != nil {
		_ = s.stores.InvalidateStore(ctx, current(ctx).ID)
	}
}

// AddLocale adds a language, unpublished (translate first, then publish).
func (s *Service) AddLocale(ctx context.Context, code string) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	if LanguageOf(code) == nil {
		return ErrUnknownLocale
	}
	limit := s.limit(ctx)
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM store_locales`).Scan(&n); err != nil {
			return err
		}
		if n >= limit {
			return ErrLocaleLimit
		}
		if _, err := tx.Exec(ctx, `INSERT INTO store_locales (store_id, locale) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tx.StoreID(), code); err != nil {
			return err
		}
		if err := s.seed(ctx, tx, code, current(ctx).Name); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "locale.added", ResourceType: "locale", ResourceID: code})
	})
	return err
}

// SetPublished shows or hides a language on the storefront.
func (s *Service) SetPublished(ctx context.Context, code string, published bool) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	primary := current(ctx).PrimaryLocale
	if code == primary && !published {
		return ErrPrimary
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE store_locales SET published = $2 WHERE locale = $1`, code, published)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotAdded
		}
		if err := s.syncStore(ctx, tx, primary); err != nil {
			return err
		}
		action := map[bool]string{true: "locale.published", false: "locale.unpublished"}[published]
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "locale", ResourceID: code})
	})
	if err == nil {
		s.afterChange(ctx)
	}
	return err
}

// RemoveLocale removes a language and its translations.
func (s *Service) RemoveLocale(ctx context.Context, code string) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	primary := current(ctx).PrimaryLocale
	if code == primary {
		return ErrPrimary
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM store_locales WHERE locale = $1`, code)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotAdded
		}
		if _, err := tx.Exec(ctx, `DELETE FROM translations WHERE locale = $1`, code); err != nil {
			return err
		}
		if err := s.syncStore(ctx, tx, primary); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "locale.removed", ResourceType: "locale", ResourceID: code})
	})
	if err == nil {
		s.afterChange(ctx)
	}
	return err
}

// SetPrimary makes a published language the primary one (served without
// a URL prefix; content is written in it).
func (s *Service) SetPrimary(ctx context.Context, code string) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var published bool
		err := tx.QueryRow(ctx, `SELECT published FROM store_locales WHERE locale = $1`, code).Scan(&published)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotAdded
		}
		if err != nil {
			return err
		}
		if !published {
			return errs.Conflict("locale_unpublished", "Publish this language before making it primary.")
		}
		if err := s.syncStore(ctx, tx, code); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "locale.primary_changed", ResourceType: "locale", ResourceID: code,
			Metadata: map[string]any{"from": current(ctx).PrimaryLocale}})
	})
	if err == nil {
		s.afterChange(ctx)
	}
	return err
}

// ---------- formats ----------

// MoneyFormat is a currency display pattern; {{amount}} is replaced.
type MoneyFormat struct {
	Money             string `json:"money"`
	MoneyWithCurrency string `json:"money_with_currency"`
}

// Settings: how the storefront shows numbers, dates and handles per language.
type Settings struct {
	ArabicDigits     bool                   `json:"arabic_digits"`     // ٠١٢٣ in Arabic (default: Latin digits)
	HijriDates       bool                   `json:"hijri_dates"`       // Hijri date alongside Gregorian in Arabic
	TranslateHandles bool                   `json:"translate_handles"` // /ar/products/<translated handle>
	MoneyFormats     map[string]MoneyFormat `json:"money_formats"`     // per language
}

// LoadSettings reads the store's localization settings (storefront too).
func LoadSettings(ctx context.Context, tx db.TenantTx) (Settings, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT localization FROM store_settings`).Scan(&raw)
	var out Settings
	if errors.Is(err, pgx.ErrNoRows) {
		return defaults(out), nil
	}
	if err != nil {
		return out, err
	}
	_ = json.Unmarshal(raw, &out)
	return defaults(out), nil
}

func defaults(s Settings) Settings {
	if s.MoneyFormats == nil {
		s.MoneyFormats = map[string]MoneyFormat{}
	}
	return s
}

func validFormat(f string) bool {
	return f == "" || (strings.Contains(f, "{{amount}}") || strings.Contains(f, "{{amount_no_decimals}}")) && len(f) <= 60 && !strings.ContainsAny(f, "<>\"'`")
}

// UpdateSettings saves the localization settings.
func (s *Service) UpdateSettings(ctx context.Context, in Settings) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Settings{}, err
	}
	for code, f := range in.MoneyFormats {
		if LanguageOf(code) == nil {
			return Settings{}, ErrUnknownLocale
		}
		if !validFormat(f.Money) || !validFormat(f.MoneyWithCurrency) {
			return Settings{}, errs.Invalid("invalid_money_format", "A price format must contain {{amount}} and no HTML.",
				errs.FieldError{Field: "money_formats." + code, Code: "invalid"})
		}
	}
	in = defaults(in)
	raw, _ := json.Marshal(in)
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO store_settings (store_id, localization) VALUES ($1, $2)
			ON CONFLICT (store_id) DO UPDATE SET localization = excluded.localization`, tx.StoreID(), raw); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "localization.settings_updated", ResourceType: "store", ResourceID: tx.StoreID().String()})
	})
	return in, err
}

// Published lists the store's published languages, primary first (storefront).
func Published(ctx context.Context, tx db.TenantTx, primary string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT locale FROM store_locales WHERE published ORDER BY created_at, locale`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if i := slices.Index(list, primary); i > 0 {
		list = append([]string{primary}, slices.Delete(list, i, i+1)...)
	} else if i < 0 {
		list = append([]string{primary}, list...)
	}
	return list, nil
}

// ProvisioningStep records a new store's languages (all published, as
// chosen when the store was created).
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "languages", Run: func(ctx context.Context, st storedb.Store, _ store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			locales := append([]string{st.PrimaryLocale}, st.EnabledLocales...)
			for _, l := range locales {
				if l == "" {
					continue
				}
				if _, err := tx.Exec(ctx, `INSERT INTO store_locales (store_id, locale, published) VALUES ($1, $2, true) ON CONFLICT DO NOTHING`, st.ID, l); err != nil {
					return err
				}
				if l != st.PrimaryLocale {
					if err := s.seed(ctx, tx, l, st.Name); err != nil {
						return err
					}
				}
			}
			return nil
		})
	}}
}

// SetTranslator sets the machine-translation provider (tests).
func (s *Service) SetTranslator(t Translator) { s.mt = t }

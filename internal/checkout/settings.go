package checkout

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Settings is Settings > Checkout (specs 11 §4).
type Settings struct {
	ContactMethod      string `json:"contact_method"` // email | phone | email_or_phone
	RequireLogin       bool   `json:"require_login"`
	CompanyField       string `json:"company_field"`        // hidden | optional | required
	Address2Field      string `json:"address2_field"`       // hidden | optional | required
	ShippingPhoneField string `json:"shipping_phone_field"` // hidden | optional | required
	FirstNameField     string `json:"first_name_field"`     // optional | required
	// AddressFields: per country, the regional fields turned on ("zone":
	// "required") and "address1": "optional" when they locate the address.
	AddressFields      map[string]map[string]string `json:"address_fields"`
	EmailMarketing     string                       `json:"email_marketing"` // hidden | unchecked | checked
	SMSMarketing       string                       `json:"sms_marketing"`
	TippingEnabled     bool                         `json:"tipping_enabled"`
	TipPresets         []int32                      `json:"tip_presets"` // percent of the subtotal
	TermsCheckbox      bool                         `json:"terms_checkbox"`
	BillingSameDefault bool                         `json:"billing_same_default"`
	OrderNotes         bool                         `json:"order_notes"`
	LogoAssetID        *uuid.UUID                   `json:"logo_asset_id"`
	LogoURL            string                       `json:"logo_url,omitempty"`
	AccentColor        string                       `json:"accent_color"`
	ButtonRadius       int32                        `json:"button_radius"`
	Version            int32                        `json:"version"`
}

func defaultSettings() Settings {
	return Settings{ContactMethod: "email", CompanyField: "hidden", Address2Field: "optional", ShippingPhoneField: "optional",
		FirstNameField: "optional", EmailMarketing: "unchecked", SMSMarketing: "hidden", TipPresets: []int32{5, 10, 15},
		BillingSameDefault: true, AccentColor: "#171717", ButtonRadius: 6, AddressFields: map[string]map[string]string{}}
}

const settingsCols = `contact_method, require_login, company_field, address2_field, shipping_phone_field, first_name_field, email_marketing,
	sms_marketing, tipping_enabled, tip_presets, terms_checkbox, billing_same_default, order_notes, logo_asset_id, accent_color, button_radius,
	address_fields, version`

func (s *Service) settingsIn(ctx context.Context, tx db.TenantTx) (Settings, error) {
	st := defaultSettings()
	err := tx.QueryRow(ctx, `SELECT `+settingsCols+` FROM checkout_settings`).Scan(&st.ContactMethod, &st.RequireLogin, &st.CompanyField,
		&st.Address2Field, &st.ShippingPhoneField, &st.FirstNameField, &st.EmailMarketing, &st.SMSMarketing, &st.TippingEnabled, &st.TipPresets,
		&st.TermsCheckbox, &st.BillingSameDefault, &st.OrderNotes, &st.LogoAssetID, &st.AccentColor, &st.ButtonRadius, &st.AddressFields, &st.Version)
	if err != nil && !noRows(err) {
		return st, err
	}
	if st.LogoAssetID != nil {
		if assets, err := s.catalog.Media().Views(ctx, tx, []uuid.UUID{*st.LogoAssetID}); err == nil {
			if a, ok := assets[*st.LogoAssetID]; ok {
				st.LogoURL = a.URL
			}
		}
	}
	return st, nil
}

// Branding is the checkout look (logo, accent colour, corner radius) that
// the platform's other buyer pages share (customer accounts).
func (s *Service) Branding(ctx context.Context, tx db.TenantTx) (Settings, error) {
	return s.settingsIn(ctx, tx)
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsCheckout); err != nil {
		return Settings{}, err
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.settingsIn(ctx, tx)
		return err
	})
	return out, err
}

var (
	hexColor    = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	countryCode = regexp.MustCompile(`^(?:[A-Z]{2}|\*)$`)
)

// AddressSchema is the address form for a country with the merchant's
// regional fields applied; "*" holds the choices for every country without
// its own.
func (in Settings) AddressSchema(country string) address.Schema {
	country = strings.ToUpper(country)
	modes, ok := in.AddressFields[country]
	if !ok {
		modes = in.AddressFields["*"]
	}
	return address.SchemaFor(country).With(modes)
}

func (in *Settings) validate() error {
	field := func(name, v string, allowed ...string) error {
		if !slices.Contains(allowed, v) {
			return fieldErr(name, "invalid", "Choose one of the options.")
		}
		return nil
	}
	for _, c := range []error{
		field("contact_method", in.ContactMethod, "email", "phone", "email_or_phone"),
		field("company_field", in.CompanyField, "hidden", "optional", "required"),
		field("address2_field", in.Address2Field, "hidden", "optional", "required"),
		field("shipping_phone_field", in.ShippingPhoneField, "hidden", "optional", "required"),
		field("first_name_field", in.FirstNameField, "optional", "required"),
		field("email_marketing", in.EmailMarketing, "hidden", "unchecked", "checked"),
		field("sms_marketing", in.SMSMarketing, "hidden", "unchecked", "checked"),
	} {
		if c != nil {
			return c
		}
	}
	// Regional address fields: known countries and fields only; hidden ones
	// (the default) aren't stored.
	fields := map[string]map[string]string{}
	for country, modes := range in.AddressFields {
		if !countryCode.MatchString(country) {
			return fieldErr("address_fields", "invalid", "Choose a country.")
		}
		kept := map[string]string{}
		for name, mode := range modes {
			if !address.ValidMode(country, name, mode) {
				return fieldErr("address_fields", "invalid", "Choose hidden, optional or required for each address field.")
			}
			if mode != address.ModeHidden && (name != "address1" || mode != address.ModeRequired) {
				kept[name] = mode
			}
		}
		if len(kept) > 0 {
			fields[country] = kept
		}
	}
	in.AddressFields = fields
	if in.ContactMethod == "phone" && in.ShippingPhoneField == "hidden" {
		in.ShippingPhoneField = "optional"
	}
	if len(in.TipPresets) == 0 {
		in.TipPresets = []int32{5, 10, 15}
	}
	if len(in.TipPresets) > 3 {
		return fieldErr("tip_presets", "invalid", "Offer up to 3 tip amounts.")
	}
	for _, p := range in.TipPresets {
		if p < 1 || p > 100 {
			return fieldErr("tip_presets", "invalid", "Tips are 1% to 100% of the subtotal.")
		}
	}
	if !hexColor.MatchString(in.AccentColor) {
		return fieldErr("accent_color", "invalid", "Use a colour like #1a2b3c.")
	}
	if in.ButtonRadius < 0 || in.ButtonRadius > 24 {
		return fieldErr("button_radius", "invalid", "Corner radius is 0 to 24 px.")
	}
	return nil
}

func (s *Service) UpdateSettings(ctx context.Context, in Settings) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsCheckout); err != nil {
		return Settings{}, err
	}
	if err := in.validate(); err != nil {
		return Settings{}, err
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		before, err := s.settingsIn(ctx, tx)
		if err != nil {
			return err
		}
		if in.Version != before.Version {
			return errVersion
		}
		if _, err := tx.Exec(ctx, `INSERT INTO checkout_settings (store_id, `+settingsCols+`)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, 1)
			ON CONFLICT (store_id) DO UPDATE SET contact_method = $2, require_login = $3, company_field = $4, address2_field = $5,
			  shipping_phone_field = $6, first_name_field = $7, email_marketing = $8, sms_marketing = $9, tipping_enabled = $10,
			  tip_presets = $11, terms_checkbox = $12, billing_same_default = $13, order_notes = $14, logo_asset_id = $15,
			  accent_color = $16, button_radius = $17, address_fields = $18, version = checkout_settings.version + 1`,
			tx.StoreID(), in.ContactMethod, in.RequireLogin, in.CompanyField, in.Address2Field, in.ShippingPhoneField, in.FirstNameField,
			in.EmailMarketing, in.SMSMarketing, in.TippingEnabled, in.TipPresets, in.TermsCheckbox, in.BillingSameDefault, in.OrderNotes,
			in.LogoAssetID, in.AccentColor, in.ButtonRadius, in.AddressFields); err != nil {
			return err
		}
		if out, err = s.settingsIn(ctx, tx); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "checkout_settings.updated", ResourceType: "checkout_settings", ResourceID: tx.StoreID().String(),
			Changes: audit.Diff(before, out)})
	})
	return out, err
}

// Package address holds per-country address schemas: which fields a form
// shows, which are required, how they validate and how an address prints
// (specs 10 §1). Customers, checkout (11) and shipping labels (14) share it.
package address

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ecom-platform/ecom/internal/platform/phone"
)

// Address is the common shape. Country-specific parts live in Extra (Qatar
// zone/street/building, KSA national address, Kuwait block, ...).
type Address struct {
	FirstName    string            `json:"first_name"`
	LastName     string            `json:"last_name"`
	Company      string            `json:"company"`
	Address1     string            `json:"address1"`
	Address2     string            `json:"address2"`
	City         string            `json:"city"`
	ProvinceCode string            `json:"province_code"`
	Zip          string            `json:"zip"`
	CountryCode  string            `json:"country_code"`
	Phone        string            `json:"phone"`
	Extra        map[string]string `json:"extra"`
	Latitude     *float64          `json:"latitude"`
	Longitude    *float64          `json:"longitude"`
}

// Field describes one form field. Key is a common field ("address1", "city",
// "province_code", "zip") or "extra.<name>".
type Field struct {
	Key      string            `json:"key"`
	Label    map[string]string `json:"label"` // locale -> label
	Required bool              `json:"required"`
	Pattern  string            `json:"pattern,omitempty"` // whole-value regexp
	Hint     map[string]string `json:"hint,omitempty"`
	Options  []Option          `json:"options,omitempty"` // provinces
	pattern  *regexp.Regexp
}

type Option struct {
	Code  string            `json:"code"`
	Label map[string]string `json:"label"`
}

// Schema is one country's form and print format.
type Schema struct {
	Country string  `json:"country"`
	Fields  []Field `json:"fields"`
	// Format lines use {field} placeholders; empty lines are dropped.
	Format []string `json:"format"`
}

func l(en, ar string) map[string]string { return map[string]string{"en": en, "ar": ar} }

func opts(pairs ...[3]string) []Option {
	out := make([]Option, len(pairs))
	for i, p := range pairs {
		out[i] = Option{Code: p[0], Label: l(p[1], p[2])}
	}
	return out
}

var (
	address1 = Field{Key: "address1", Label: l("Address", "العنوان"), Required: true}
	address2 = Field{Key: "address2", Label: l("Apartment, suite, etc.", "الشقة، المكتب، إلخ")}
	city     = Field{Key: "city", Label: l("City", "المدينة"), Required: true}
)

var schemas = map[string]Schema{
	// Qatar: blue-plate numbers (zone / street / building) identify a place;
	// there are no postal codes.
	"QA": {Country: "QA", Fields: []Field{
		{Key: "extra.zone", Label: l("Zone", "المنطقة"), Required: true, Pattern: `[0-9]{1,2}`},
		{Key: "extra.street", Label: l("Street", "الشارع"), Required: true, Pattern: `[0-9]{1,4}`},
		{Key: "extra.building", Label: l("Building", "المبنى"), Required: true, Pattern: `[0-9]{1,4}`},
		{Key: "extra.unit", Label: l("Unit / flat", "الوحدة / الشقة")},
		{Key: "address1", Label: l("Area or landmark", "الحي أو معلم قريب")},
		{Key: "city", Label: l("Municipality", "البلدية"), Required: true, Options: opts(
			[3]string{"Doha", "Doha", "الدوحة"}, [3]string{"Al Rayyan", "Al Rayyan", "الريان"}, [3]string{"Al Wakrah", "Al Wakrah", "الوكرة"},
			[3]string{"Umm Salal", "Umm Salal", "أم صلال"}, [3]string{"Al Khor", "Al Khor", "الخور"}, [3]string{"Al Daayen", "Al Daayen", "الضعاين"},
			[3]string{"Al Shamal", "Al Shamal", "الشمال"}, [3]string{"Al Sheehaniya", "Al Sheehaniya", "الشيحانية"})},
	}, Format: []string{"{name}", "{company}", "Building {extra.building}, Street {extra.street}, Zone {extra.zone}", "{extra.unit}", "{address1}", "{city}", "{country}"}},

	// Saudi Arabia: the national address (short code, building and
	// additional numbers, 5-digit postal code).
	"SA": {Country: "SA", Fields: []Field{
		{Key: "extra.short_address", Label: l("Short address", "العنوان المختصر"), Pattern: `[A-Za-z]{4}[0-9]{4}`,
			Hint: l("4 letters and 4 numbers, e.g. RRRD2929", "4 أحرف و4 أرقام، مثل RRRD2929")},
		{Key: "extra.building_number", Label: l("Building number", "رقم المبنى"), Required: true, Pattern: `[0-9]{4}`},
		{Key: "address1", Label: l("Street", "الشارع"), Required: true},
		{Key: "extra.district", Label: l("District", "الحي"), Required: true},
		city,
		{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Required: true, Pattern: `[0-9]{5}`},
		{Key: "extra.additional_number", Label: l("Additional number", "الرقم الإضافي"), Pattern: `[0-9]{4}`},
		address2,
	}, Format: []string{"{name}", "{company}", "{extra.building_number} {address1}", "{extra.district}", "{address2}", "{city} {zip} {extra.additional_number}", "{extra.short_address}", "{country}"}},

	"AE": {Country: "AE", Fields: []Field{
		address1, address2,
		{Key: "city", Label: l("Area", "المنطقة"), Required: true},
		{Key: "province_code", Label: l("Emirate", "الإمارة"), Required: true, Options: opts(
			[3]string{"AZ", "Abu Dhabi", "أبوظبي"}, [3]string{"DU", "Dubai", "دبي"}, [3]string{"SH", "Sharjah", "الشارقة"},
			[3]string{"AJ", "Ajman", "عجمان"}, [3]string{"UQ", "Umm Al Quwain", "أم القيوين"}, [3]string{"RK", "Ras Al Khaimah", "رأس الخيمة"},
			[3]string{"FU", "Fujairah", "الفجيرة"})},
		{Key: "extra.makani", Label: l("Makani number", "رقم مكاني"), Pattern: `[0-9]{10}`},
	}, Format: []string{"{name}", "{company}", "{address1}", "{address2}", "{city}", "{province}", "{country}"}},

	"KW": {Country: "KW", Fields: []Field{
		{Key: "extra.block", Label: l("Block", "القطعة"), Required: true, Pattern: `[0-9A-Za-z]{1,4}`},
		{Key: "address1", Label: l("Street", "الشارع"), Required: true},
		{Key: "extra.avenue", Label: l("Avenue (jadda)", "الجادة")},
		{Key: "extra.house", Label: l("House / building", "المنزل / المبنى"), Required: true},
		address2,
		{Key: "city", Label: l("Area", "المنطقة"), Required: true},
		{Key: "province_code", Label: l("Governorate", "المحافظة"), Required: true, Options: opts(
			[3]string{"KU", "Al Asimah", "العاصمة"}, [3]string{"HA", "Hawalli", "حولي"}, [3]string{"FA", "Al Farwaniyah", "الفروانية"},
			[3]string{"MU", "Mubarak Al-Kabeer", "مبارك الكبير"}, [3]string{"AH", "Al Ahmadi", "الأحمدي"}, [3]string{"JA", "Al Jahra", "الجهراء"})},
		{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Pattern: `[0-9]{5}`},
	}, Format: []string{"{name}", "{company}", "Block {extra.block}, {address1}", "{extra.avenue}", "{extra.house} {address2}", "{city} {zip}", "{province}", "{country}"}},

	"BH": {Country: "BH", Fields: []Field{
		{Key: "extra.building", Label: l("Building / house", "المبنى / المنزل"), Required: true},
		{Key: "extra.road", Label: l("Road", "الطريق"), Required: true, Pattern: `[0-9]{1,5}`},
		{Key: "extra.block", Label: l("Block", "المجمع"), Required: true, Pattern: `[0-9]{3,4}`},
		address2,
		city,
		{Key: "province_code", Label: l("Governorate", "المحافظة"), Options: opts(
			[3]string{"13", "Capital", "العاصمة"}, [3]string{"14", "Southern", "الجنوبية"}, [3]string{"15", "Muharraq", "المحرق"},
			[3]string{"17", "Northern", "الشمالية"})},
	}, Format: []string{"{name}", "{company}", "Building {extra.building}, Road {extra.road}, Block {extra.block}", "{address2}", "{city}", "{country}"}},

	"OM": {Country: "OM", Fields: []Field{
		{Key: "extra.building", Label: l("Building / house", "المبنى / المنزل"), Required: true},
		{Key: "extra.way", Label: l("Way number", "رقم السكة"), Pattern: `[0-9]{1,5}`},
		address1, address2,
		{Key: "city", Label: l("Wilayat", "الولاية"), Required: true},
		{Key: "province_code", Label: l("Governorate", "المحافظة"), Required: true, Options: opts(
			[3]string{"MA", "Muscat", "مسقط"}, [3]string{"DA", "Ad Dakhiliyah", "الداخلية"}, [3]string{"BS", "North Al Batinah", "شمال الباطنة"},
			[3]string{"BJ", "South Al Batinah", "جنوب الباطنة"}, [3]string{"SS", "North Ash Sharqiyah", "شمال الشرقية"},
			[3]string{"SJ", "South Ash Sharqiyah", "جنوب الشرقية"}, [3]string{"ZA", "Ad Dhahirah", "الظاهرة"}, [3]string{"BU", "Al Buraimi", "البريمي"},
			[3]string{"WU", "Al Wusta", "الوسطى"}, [3]string{"ZU", "Dhofar", "ظفار"}, [3]string{"MU", "Musandam", "مسندم"})},
		{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Pattern: `[0-9]{3}`},
	}, Format: []string{"{name}", "{company}", "Building {extra.building}, Way {extra.way}", "{address1}", "{address2}", "{city} {zip}", "{province}", "{country}"}},
}

var generic = Schema{Fields: []Field{
	address1, address2, city,
	{Key: "province_code", Label: l("State / province", "الولاية / المقاطعة")},
	{Key: "zip", Label: l("Postal code", "الرمز البريدي")},
}, Format: []string{"{name}", "{company}", "{address1}", "{address2}", "{city} {province} {zip}", "{country}"}}

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

func init() {
	for code, s := range schemas {
		for i := range s.Fields {
			if p := s.Fields[i].Pattern; p != "" {
				s.Fields[i].pattern = regexp.MustCompile(`^(?:` + p + `)$`)
			}
		}
		schemas[code] = s
	}
}

// SchemaFor returns the form for a country (a generic one for countries
// without a dedicated schema).
func SchemaFor(country string) Schema {
	country = strings.ToUpper(country)
	if s, ok := schemas[country]; ok {
		return s
	}
	s := generic
	s.Country = country
	return s
}

// Countries lists the countries with a dedicated schema.
func Countries() []string { return slices.Sorted(maps.Keys(schemas)) }

// FieldError is a validation problem on one field ("address1", "extra.zone").
type FieldError struct {
	Field   string
	Code    string
	Message string
}

func (a *Address) get(key string) string {
	switch key {
	case "address1":
		return a.Address1
	case "address2":
		return a.Address2
	case "city":
		return a.City
	case "province_code":
		return a.ProvinceCode
	case "zip":
		return a.Zip
	}
	if name, ok := strings.CutPrefix(key, "extra."); ok {
		return a.Extra[name]
	}
	return ""
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Normalize trims every field, upper-cases codes, drops unknown extra keys
// and normalizes the phone (E.164 when it parses, else kept for the
// validator to reject).
func (a *Address) Normalize() {
	a.CountryCode = strings.ToUpper(strings.TrimSpace(a.CountryCode))
	for _, p := range []*string{&a.FirstName, &a.LastName, &a.Company, &a.Address1, &a.Address2, &a.City, &a.Zip, &a.Phone} {
		*p = clean(*p)
	}
	a.ProvinceCode = strings.ToUpper(clean(a.ProvinceCode))
	s := SchemaFor(a.CountryCode)
	extra := map[string]string{}
	for _, f := range s.Fields {
		if name, ok := strings.CutPrefix(f.Key, "extra."); ok {
			if v := clean(a.Extra[name]); v != "" {
				extra[name] = v
			}
		}
	}
	a.Extra = extra
	if v, ok := a.Extra["short_address"]; ok {
		a.Extra["short_address"] = strings.ToUpper(v)
	}
	if p, err := phone.Normalize(a.Phone, a.CountryCode); err == nil {
		a.Phone = p
	}
}

// Validate checks a normalized address against its country's schema.
func (a *Address) Validate() []FieldError {
	var out []FieldError
	if !countryRe.MatchString(a.CountryCode) {
		return []FieldError{{"country_code", "invalid", "Choose a country."}}
	}
	s := SchemaFor(a.CountryCode)
	for _, f := range s.Fields {
		v := a.get(f.Key)
		switch {
		case v == "" && f.Required:
			out = append(out, FieldError{f.Key, "required", f.Label["en"] + " is required."})
		case v != "" && utf8.RuneCountInString(v) > 255:
			out = append(out, FieldError{f.Key, "too_long", f.Label["en"] + " is too long."})
		case v != "" && f.pattern != nil && !f.pattern.MatchString(v):
			out = append(out, FieldError{f.Key, "invalid", fmt.Sprintf("%s doesn't look right.", f.Label["en"])})
		case v != "" && len(f.Options) > 0 && f.Key == "province_code" && !slices.ContainsFunc(f.Options, func(o Option) bool { return o.Code == v }):
			out = append(out, FieldError{f.Key, "invalid", "Choose a " + strings.ToLower(f.Label["en"]) + "."})
		}
	}
	if a.Phone != "" {
		if _, err := phone.Normalize(a.Phone, a.CountryCode); err != nil {
			out = append(out, FieldError{"phone", "invalid", "Enter a valid phone number."})
		}
	}
	if (a.Latitude == nil) != (a.Longitude == nil) {
		out = append(out, FieldError{"latitude", "invalid", "Send both latitude and longitude."})
	}
	return out
}

// Lines prints the address in its country's format (labels, packing slips).
// countryName resolves the country code to a display name.
func (a *Address) Lines(locale string, countryName func(code string) string) []string {
	s := SchemaFor(a.CountryCode)
	province := a.ProvinceCode
	for _, f := range s.Fields {
		if f.Key == "province_code" {
			for _, o := range f.Options {
				if o.Code == a.ProvinceCode {
					province = o.Label[localeOr(locale, o.Label)]
				}
			}
		}
	}
	vals := map[string]string{
		"name": strings.TrimSpace(a.FirstName + " " + a.LastName), "company": a.Company, "address1": a.Address1, "address2": a.Address2,
		"city": a.City, "zip": a.Zip, "province": province, "country": a.CountryCode,
	}
	if countryName != nil {
		vals["country"] = countryName(a.CountryCode)
	}
	for k, v := range a.Extra {
		vals["extra."+k] = v
	}
	var out []string
	for _, line := range s.Format {
		if filled, ok := fill(line, vals); ok {
			out = append(out, filled)
		}
	}
	return out
}

func localeOr(locale string, m map[string]string) string {
	if _, ok := m[locale]; ok {
		return locale
	}
	return "en"
}

var placeholderRe = regexp.MustCompile(`\{([a-z0-9_.]+)\}`)

// fill substitutes placeholders; a line whose placeholders are all empty is
// dropped, and fixed words next to an empty value are removed with it
// ("Building {extra.building}" with no building prints nothing).
func fill(line string, vals map[string]string) (string, bool) {
	has := false
	parts := strings.Split(line, ", ")
	kept := parts[:0]
	for _, p := range parts {
		empty := true
		filled := placeholderRe.ReplaceAllStringFunc(p, func(m string) string {
			v := vals[m[1:len(m)-1]]
			if v != "" {
				empty = false
			}
			return v
		})
		if !empty {
			kept = append(kept, strings.Join(strings.Fields(filled), " "))
			has = true
		}
	}
	return strings.Join(kept, ", "), has
}

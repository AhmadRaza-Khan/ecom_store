// Package address holds per-country address schemas: which fields a form
// shows, which are required, how they validate and how an address prints
// (specs 10 §1). Customers, checkout (11) and shipping labels (14) share it.
package address

import (
	"embed"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/phone"
)

// Labels in languages beyond English and Arabic: locales/<code>.json.
//
//go:embed locales
var localesFS embed.FS

var phrases = i18n.MustLoadPhrases(localesFS, "locales")

// Address is the one shape every country uses. Extra holds the regional
// fields (regional.go) by name: only a country's known ones are kept.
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
	// Short is printed before a regional value ("Zone 56"); Label otherwise.
	Short   map[string]string `json:"short,omitempty"`
	pattern *regexp.Regexp
}

type Option struct {
	Code  string            `json:"code"`
	Label map[string]string `json:"label"`
}

// Schema is one country's form and print format.
type Schema struct {
	Country string  `json:"country"`
	Fields  []Field `json:"fields"`
	// Regional lists the country's extra fields a merchant can turn on
	// (With); Fields has only the ones turned on.
	Regional []Field `json:"regional"`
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

// Every country uses the same standard fields — address line 1 and 2,
// city, state/province, postal code — the shape couriers, payment
// providers and tax services everywhere accept. Countries differ only in
// labels, the list of states and what's required.
var (
	address1 = Field{Key: "address1", Label: l("Address", "العنوان"), Required: true,
		Hint: l("Street and building number", "الشارع ورقم المبنى")}
	address2 = Field{Key: "address2", Label: l("Apartment, suite, floor, etc.", "الشقة، المكتب، الطابق، إلخ")}
	city     = Field{Key: "city", Label: l("City", "المدينة"), Required: true}
	state    = Field{Key: "province_code", Label: l("State / province", "الولاية / المنطقة")}
	zip      = Field{Key: "zip", Label: l("Postal code", "الرمز البريدي")}
)

// standard is the field list with a country's state and postal code.
func standard(st, z Field) []Field { return []Field{address1, address2, city, st, z} }

var standardFormat = []string{"{name}", "{company}", "{address1}", "{address2}", "{city} {province} {zip}", "{country}"}

var schemas = map[string]Schema{
	"QA": {Country: "QA", Fields: standard(state, zip), Format: standardFormat},
	"SA": {Country: "SA", Fields: standard(
		Field{Key: "province_code", Label: l("Region", "المنطقة")},
		Field{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Required: true, Pattern: `[0-9]{5}`}), Format: standardFormat},
	"AE": {Country: "AE", Fields: standard(
		Field{Key: "province_code", Label: l("Emirate", "الإمارة"), Required: true, Options: opts(
			[3]string{"AZ", "Abu Dhabi", "أبوظبي"}, [3]string{"DU", "Dubai", "دبي"}, [3]string{"SH", "Sharjah", "الشارقة"},
			[3]string{"AJ", "Ajman", "عجمان"}, [3]string{"UQ", "Umm Al Quwain", "أم القيوين"}, [3]string{"RK", "Ras Al Khaimah", "رأس الخيمة"},
			[3]string{"FU", "Fujairah", "الفجيرة"})},
		zip), Format: standardFormat},
	"KW": {Country: "KW", Fields: standard(
		Field{Key: "province_code", Label: l("Governorate", "المحافظة"), Required: true, Options: opts(
			[3]string{"KU", "Al Asimah", "العاصمة"}, [3]string{"HA", "Hawalli", "حولي"}, [3]string{"FA", "Al Farwaniyah", "الفروانية"},
			[3]string{"MU", "Mubarak Al-Kabeer", "مبارك الكبير"}, [3]string{"AH", "Al Ahmadi", "الأحمدي"}, [3]string{"JA", "Al Jahra", "الجهراء"})},
		Field{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Pattern: `[0-9]{5}`}), Format: standardFormat},
	"BH": {Country: "BH", Fields: standard(
		Field{Key: "province_code", Label: l("Governorate", "المحافظة"), Options: opts(
			[3]string{"13", "Capital", "العاصمة"}, [3]string{"14", "Southern", "الجنوبية"}, [3]string{"15", "Muharraq", "المحرق"},
			[3]string{"17", "Northern", "الشمالية"})},
		zip), Format: standardFormat},
	"OM": {Country: "OM", Fields: standard(
		Field{Key: "province_code", Label: l("Governorate", "المحافظة"), Required: true, Options: opts(
			[3]string{"MA", "Muscat", "مسقط"}, [3]string{"DA", "Ad Dakhiliyah", "الداخلية"}, [3]string{"BS", "North Al Batinah", "شمال الباطنة"},
			[3]string{"BJ", "South Al Batinah", "جنوب الباطنة"}, [3]string{"SS", "North Ash Sharqiyah", "شمال الشرقية"},
			[3]string{"SJ", "South Ash Sharqiyah", "جنوب الشرقية"}, [3]string{"ZA", "Ad Dhahirah", "الظاهرة"}, [3]string{"BU", "Al Buraimi", "البريمي"},
			[3]string{"WU", "Al Wusta", "الوسطى"}, [3]string{"ZU", "Dhofar", "ظفار"}, [3]string{"MU", "Musandam", "مسندم"})},
		Field{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Pattern: `[0-9]{3}`}), Format: standardFormat},
	"US": {Country: "US", Fields: standard(
		Field{Key: "province_code", Label: l("State", "الولاية"), Required: true, Options: usStates},
		Field{Key: "zip", Label: l("ZIP code", "الرمز البريدي"), Required: true, Pattern: `[0-9]{5}(-[0-9]{4})?`}), Format: standardFormat},
	"CA": {Country: "CA", Fields: standard(
		Field{Key: "province_code", Label: l("Province", "المقاطعة"), Required: true, Options: caProvinces},
		Field{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Required: true, Pattern: `[A-Z][0-9][A-Z] ?[0-9][A-Z][0-9]`}), Format: standardFormat},
	"AU": {Country: "AU", Fields: standard(
		Field{Key: "province_code", Label: l("State / territory", "الولاية / الإقليم"), Required: true, Options: auStates},
		Field{Key: "zip", Label: l("Postcode", "الرمز البريدي"), Required: true, Pattern: `[0-9]{4}`}), Format: standardFormat},
	"GB": {Country: "GB", Fields: standard(
		Field{Key: "province_code", Label: l("County", "المقاطعة")},
		Field{Key: "zip", Label: l("Postcode", "الرمز البريدي"), Required: true, Pattern: `[A-Z]{1,2}[0-9][0-9A-Z]? ?[0-9][A-Z]{2}`}), Format: standardFormat},
	"IN": {Country: "IN", Fields: standard(
		Field{Key: "province_code", Label: l("State", "الولاية"), Required: true},
		Field{Key: "zip", Label: l("PIN code", "الرمز البريدي"), Required: true, Pattern: `[0-9]{6}`}), Format: standardFormat},
	"PK": {Country: "PK", Fields: standard(
		Field{Key: "province_code", Label: l("Province", "المقاطعة")},
		Field{Key: "zip", Label: l("Postal code", "الرمز البريدي"), Pattern: `[0-9]{5}`}), Format: standardFormat},
}

// State lists. Names are the postal ones couriers use, in both languages.
func named(pairs ...string) []Option {
	out := make([]Option, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, Option{Code: pairs[i], Label: l(pairs[i+1], pairs[i+1])})
	}
	return out
}

var (
	usStates = named("AL", "Alabama", "AK", "Alaska", "AZ", "Arizona", "AR", "Arkansas", "CA", "California", "CO", "Colorado", "CT", "Connecticut",
		"DE", "Delaware", "DC", "District of Columbia", "FL", "Florida", "GA", "Georgia", "HI", "Hawaii", "ID", "Idaho", "IL", "Illinois",
		"IN", "Indiana", "IA", "Iowa", "KS", "Kansas", "KY", "Kentucky", "LA", "Louisiana", "ME", "Maine", "MD", "Maryland",
		"MA", "Massachusetts", "MI", "Michigan", "MN", "Minnesota", "MS", "Mississippi", "MO", "Missouri", "MT", "Montana",
		"NE", "Nebraska", "NV", "Nevada", "NH", "New Hampshire", "NJ", "New Jersey", "NM", "New Mexico", "NY", "New York",
		"NC", "North Carolina", "ND", "North Dakota", "OH", "Ohio", "OK", "Oklahoma", "OR", "Oregon", "PA", "Pennsylvania",
		"PR", "Puerto Rico", "RI", "Rhode Island", "SC", "South Carolina", "SD", "South Dakota", "TN", "Tennessee", "TX", "Texas",
		"UT", "Utah", "VT", "Vermont", "VA", "Virginia", "WA", "Washington", "WV", "West Virginia", "WI", "Wisconsin", "WY", "Wyoming")
	caProvinces = named("AB", "Alberta", "BC", "British Columbia", "MB", "Manitoba", "NB", "New Brunswick", "NL", "Newfoundland and Labrador",
		"NS", "Nova Scotia", "NT", "Northwest Territories", "NU", "Nunavut", "ON", "Ontario", "PE", "Prince Edward Island",
		"QC", "Quebec", "SK", "Saskatchewan", "YT", "Yukon")
	auStates = named("ACT", "Australian Capital Territory", "NSW", "New South Wales", "NT", "Northern Territory", "QLD", "Queensland",
		"SA", "South Australia", "TAS", "Tasmania", "VIC", "Victoria", "WA", "Western Australia")
)

var generic = Schema{Fields: standard(state, zip), Format: standardFormat}

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

func init() {
	translate := func(f *Field) {
		phrases.Fill(f.Label)
		if f.Hint != nil {
			phrases.Fill(f.Hint)
		}
		for j := range f.Options {
			phrases.Fill(f.Options[j].Label)
		}
	}
	prepare := func(fs []Field) {
		for i := range fs {
			if p := fs[i].Pattern; p != "" {
				fs[i].pattern = regexp.MustCompile(`^(?:` + p + `)$`)
			}
			translate(&fs[i])
			if fs[i].Short != nil {
				phrases.Fill(fs[i].Short)
			}
		}
	}
	for code, s := range schemas {
		prepare(s.Fields)
		schemas[code] = s
	}
	prepare(generic.Fields)
	for _, fs := range regional {
		prepare(fs)
	}
	prepare(genericRegional)
	// The landmark is shared: copy the prepared one into each country.
	for code, fs := range regional {
		for i := range fs {
			if fs[i].Key == landmark.Key {
				fs[i] = genericRegional[0]
			}
		}
		regional[code] = fs
	}
}

// withRegional attaches a country's regional fields and prints them on
// their own line, after the apartment line.
func withRegional(s Schema) Schema {
	s.Regional = regionalFor(s.Country)
	format := make([]string, 0, len(s.Format)+1)
	for _, line := range s.Format {
		format = append(format, line)
		if line == "{address2}" {
			format = append(format, regionalLine(s.Regional))
		}
	}
	s.Format = format
	return s
}

// SchemaFor returns the form for a country (a generic one for countries
// without a dedicated schema).
func SchemaFor(country string) Schema {
	country = strings.ToUpper(country)
	if s, ok := schemas[country]; ok {
		return withRegional(s)
	}
	s := generic
	s.Country = country
	return withRegional(s)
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

// Normalize trims every field, upper-cases codes, keeps only the country's
// regional fields (codes like Saudi short addresses upper-cased, number
// fields without spaces), upper-cases postal codes and normalizes the phone (E.164 when it parses,
// else kept for the validator to reject).
func (a *Address) Normalize() {
	a.CountryCode = strings.ToUpper(strings.TrimSpace(a.CountryCode))
	for _, p := range []*string{&a.FirstName, &a.LastName, &a.Company, &a.Address1, &a.Address2, &a.City, &a.Zip, &a.Phone} {
		*p = clean(*p)
	}
	a.ProvinceCode = strings.ToUpper(clean(a.ProvinceCode))
	extra := map[string]string{}
	for _, f := range regionalFor(a.CountryCode) {
		name := strings.TrimPrefix(f.Key, "extra.")
		v := clean(a.Extra[name])
		if f.Pattern != "" {
			v = strings.ToUpper(strings.ReplaceAll(v, " ", ""))
		}
		if v != "" {
			extra[name] = v
		}
	}
	a.Extra = extra
	a.Zip = strings.ToUpper(a.Zip) // "sw1a 1aa" → "SW1A 1AA"
	if p, err := phone.Normalize(a.Phone, a.CountryCode); err == nil {
		a.Phone = p
	}
}

// Validate checks a normalized address against its country's schema.
func (a *Address) Validate() []FieldError {
	if !countryRe.MatchString(a.CountryCode) {
		return []FieldError{{"country_code", "invalid", "Choose a country."}}
	}
	return a.ValidateWith(SchemaFor(a.CountryCode))
}

// ValidateWith checks a normalized address against a schema with the
// merchant's choices applied (Schema.With): the regional fields they
// require, and the address line made optional. Regional values given are
// checked whether or not the schema asks for them.
func (a *Address) ValidateWith(s Schema) []FieldError {
	var out []FieldError
	if !countryRe.MatchString(a.CountryCode) {
		return []FieldError{{"country_code", "invalid", "Choose a country."}}
	}
	asked := map[string]bool{}
	for _, f := range s.Fields {
		asked[f.Key] = true
	}
	for _, f := range s.Regional {
		if !asked[f.Key] && a.get(f.Key) != "" {
			if f.pattern != nil && !f.pattern.MatchString(a.get(f.Key)) {
				out = append(out, FieldError{f.Key, "invalid", fmt.Sprintf("%s doesn't look right.", f.Label["en"])})
			}
		}
	}
	// With the address line optional, the regional fields must say where.
	for _, f := range s.Fields {
		if f.Key == "address1" && !f.Required && a.Address1 == "" && len(a.Extra) == 0 {
			out = append(out, FieldError{"address1", "required", "Enter the address."})
		}
	}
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
	for _, f := range regionalFor(a.CountryCode) {
		if v := a.Extra[strings.TrimPrefix(f.Key, "extra.")]; v != "" {
			vals[f.Key] = f.printed(locale, v)
		}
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

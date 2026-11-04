package address

import (
	"maps"
	"slices"
	"strings"
)

// Regional fields: the parts of an address some countries use on top of the
// standard ones (Qatar's zone, street and building numbers, Saudi Arabia's
// national address, Kuwait's block and avenue…). They're stored in
// Address.Extra under their name and are off until the merchant turns them
// on for checkout (Settings > Checkout); the standard fields stay what
// couriers and payment providers read, and RegionalLine adds these to them.
//
// Short is the word printed before the value ("Zone 56", "Near the mall");
// Label is the form's label.
func rf(name, en, ar, shortEn, shortAr, pattern string) Field {
	f := Field{Key: "extra." + name, Label: l(en, ar), Pattern: pattern}
	if shortEn != "" {
		f.Short = l(shortEn, shortAr)
	}
	return f
}

// landmark is offered for every country.
var landmark = rf("landmark", "Nearest landmark", "أقرب معلم", "Near", "بالقرب من", "")

var regional = map[string][]Field{
	// Qatar's national address: the blue plate on every building.
	"QA": {
		rf("zone", "Zone number", "رقم المنطقة", "Zone", "منطقة", `[0-9]{1,3}`),
		rf("street", "Street number", "رقم الشارع", "Street", "شارع", `[0-9]{1,4}`),
		rf("building", "Building number", "رقم المبنى", "Building", "مبنى", `[0-9]{1,4}`),
		rf("unit", "Unit / flat number", "رقم الوحدة / الشقة", "Unit", "وحدة", ""),
		landmark,
	},
	// Saudi Arabia's national address (SPL).
	"SA": {
		rf("short_address", "Short national address", "العنوان الوطني المختصر", "Short address", "العنوان المختصر", `[A-Z]{4}[0-9]{4}`),
		rf("building", "Building number", "رقم المبنى", "Building", "مبنى", `[0-9]{4}`),
		rf("additional_number", "Additional number", "الرقم الإضافي", "Additional no.", "الرقم الإضافي", `[0-9]{4}`),
		rf("district", "District", "الحي", "District", "حي", ""),
		landmark,
	},
	// The UAE: area, and Dubai's Makani number.
	"AE": {
		rf("area", "Area / community", "المنطقة / المجتمع", "Area", "منطقة", ""),
		rf("makani", "Makani number", "رقم مكاني", "Makani", "مكاني", `[0-9]{10}`),
		landmark,
	},
	"KW": {
		rf("block", "Block", "القطعة", "Block", "قطعة", `[0-9A-Za-z]{1,4}`),
		rf("street", "Street", "الشارع", "Street", "شارع", ""),
		rf("avenue", "Avenue (jadda)", "الجادة", "Avenue", "جادة", ""),
		rf("building", "House / building", "المنزل / المبنى", "House", "منزل", ""),
		landmark,
	},
	"BH": {
		rf("block", "Block", "المجمع", "Block", "مجمع", `[0-9]{3,4}`),
		rf("road", "Road", "الطريق", "Road", "طريق", `[0-9]{1,4}`),
		rf("building", "Building", "المبنى", "Building", "مبنى", ""),
		rf("flat", "Flat", "الشقة", "Flat", "شقة", ""),
		landmark,
	},
	"OM": {
		rf("way", "Way number", "رقم السكة", "Way", "سكة", `[0-9]{1,5}`),
		rf("building", "Building / house number", "رقم المبنى / المنزل", "Building", "مبنى", ""),
		landmark,
	},
}

// genericRegional is offered in every other country.
var genericRegional = []Field{landmark}

// RegionalCountries lists the countries with fields of their own (every
// other country has only the landmark).
func RegionalCountries() []string {
	return slices.Sorted(maps.Keys(regional))
}

// regionalFor is a country's regional fields.
func regionalFor(country string) []Field {
	if f, ok := regional[strings.ToUpper(country)]; ok {
		return f
	}
	return genericRegional
}

// Field modes in a merchant's settings.
const (
	ModeHidden   = "hidden"
	ModeOptional = "optional"
	ModeRequired = "required"
)

// With applies a merchant's choices for one country: modes maps a regional
// field's name (without "extra.") to optional or required (anything else,
// or missing, hides it), and "address1" to optional when the regional
// fields already locate the address. Enabled fields go after the
// apartment line, in their list order.
func (s Schema) With(modes map[string]string) Schema {
	out := s
	out.Fields = make([]Field, 0, len(s.Fields)+len(s.Regional))
	var extras []Field
	for _, f := range s.Regional {
		name := strings.TrimPrefix(f.Key, "extra.")
		switch modes[name] {
		case ModeOptional, ModeRequired:
			f.Required = modes[name] == ModeRequired
			extras = append(extras, f)
		}
	}
	for _, f := range s.Fields {
		if f.Key == "address1" && len(extras) > 0 {
			f.Hint = nil // "Street and building number": the regional fields ask for those
			if modes["address1"] == ModeOptional {
				f.Required = false
			}
		}
		out.Fields = append(out.Fields, f)
		if f.Key == "address2" {
			out.Fields = append(out.Fields, extras...)
		}
	}
	return out
}

// WithAllRegional offers every regional field, optional: the admin's and
// other editors' forms, so a value given at checkout can always be seen and
// changed.
func (s Schema) WithAllRegional() Schema {
	modes := map[string]string{}
	for _, f := range s.Regional {
		modes[strings.TrimPrefix(f.Key, "extra.")] = ModeOptional
	}
	return s.With(modes)
}

// ValidMode reports whether mode is allowed for a field in a country's
// settings ("address1" can only be optional or required).
func ValidMode(country, field, mode string) bool {
	if field == "address1" {
		return mode == ModeOptional || mode == ModeRequired
	}
	for _, f := range regionalFor(country) {
		if f.Key == "extra."+field {
			return mode == ModeHidden || mode == ModeOptional || mode == ModeRequired
		}
	}
	return false
}

// RegionalLine prints the regional values in the field order ("Zone 56,
// Street 950, Building 12"), for couriers and one-line displays.
func (a *Address) RegionalLine(locale string) string {
	var parts []string
	for _, f := range regionalFor(a.CountryCode) {
		name := strings.TrimPrefix(f.Key, "extra.")
		if v := a.Extra[name]; v != "" {
			parts = append(parts, f.printed(locale, v))
		}
	}
	return strings.Join(parts, ", ")
}

// printed is "Zone 56": the short label, then the value.
func (f Field) printed(locale, v string) string {
	label := f.Short
	if label == nil {
		label = f.Label
	}
	return label[localeOr(locale, label)] + " " + v
}

// regionalLine is the format line with every regional field.
func regionalLine(fields []Field) string {
	keys := make([]string, len(fields))
	for i, f := range fields {
		keys[i] = "{" + f.Key + "}"
	}
	return strings.Join(keys, ", ")
}

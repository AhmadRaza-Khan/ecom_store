package store

import (
	"strings"
	"unicode"

	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/i18n"

	"golang.org/x/text/unicode/norm"
)

// Handles become {handle}.sooquna.store: DNS labels, 3–63 chars.
const (
	minHandle = 3
	maxHandle = 63
)

// reserved handles (specs 06 §3) plus platform hostnames.
var reserved = map[string]bool{
	"admin": true, "api": true, "www": true, "mail": true, "shop": true, "shops": true, "store": true, "stores": true, "help": true,
	"support": true, "status": true, "cdn": true, "docs": true, "accounts": true, "account": true, "partners": true,
	"partner": true, "app": true, "apps": true, "checkout": true, "billing": true, "ops": true, "static": true,
	"assets": true, "media": true, "s3": true, "smtp": true, "ftp": true, "blog": true, "dev": true, "staging": true,
	"test": true, "demo": true, "login": true, "signup": true, "root": true, "null": true, "undefined": true,
	"sooquna": true, "sooqunacdn": true, "security": true, "abuse": true, "postmaster": true, "webmaster": true,
}

// blocked fragments: sooquna* impersonation and a minimal profanity list (the
// full list is maintained by trust & safety, module 31).
var blockedPrefixes = []string{"sooquna", "xn--"}
var blockedWords = []string{"fuck", "shit", "porn", "nazi"}

// arabicToLatin is a simple, readable transliteration for handle suggestions.
var arabicToLatin = map[rune]string{
	'ا': "a", 'أ': "a", 'إ': "i", 'آ': "a", 'ء': "", 'ؤ': "o", 'ئ': "e", 'ب': "b", 'ت': "t", 'ث': "th", 'ج': "j",
	'ح': "h", 'خ': "kh", 'د': "d", 'ذ': "th", 'ر': "r", 'ز': "z", 'س': "s", 'ش': "sh", 'ص': "s", 'ض': "d",
	'ط': "t", 'ظ': "z", 'ع': "a", 'غ': "gh", 'ف': "f", 'ق': "q", 'ك': "k", 'ل': "l", 'م': "m", 'ن': "n",
	'ه': "h", 'ة': "a", 'و': "w", 'ي': "y", 'ى': "a",
	'٠': "0", '١': "1", '٢': "2", '٣': "3", '٤': "4", '٥': "5", '٦': "6", '٧': "7", '٨': "8", '٩': "9",
}

// handleAlphabet: lowercase letters and digits without look-alikes
// (0/o, 1/l/i), so a handle read aloud or typed from a screenshot works.
const handleAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// NewHandle returns a random store handle like "k4m9tx2p" (specs 06,
// changed: the name stays free-form, the handle is assigned). 8 characters
// starting with a letter: ~8e11 combinations, so collisions are rare and
// retried by the caller.
func NewHandle() string {
	for {
		b := make([]byte, 8)
		raw := crypto.RandomBytes(len(b))
		for i := range b {
			alphabet := handleAlphabet
			if i == 0 {
				alphabet = handleAlphabet[:23] // letters only: DNS-friendly, never all digits
			}
			b[i] = alphabet[int(raw[i])%len(alphabet)]
		}
		if h := string(b); HandleProblem(h) == "" {
			return h
		}
	}
}

// Slugify turns a name (English or Arabic) into a URL handle (products,
// collections, metaobjects).
func Slugify(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFKD.String(strings.ToLower(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case arabicToLatin[r] != "":
			b.WriteString(arabicToLatin[r])
			dash = false
		case unicode.Is(unicode.Mn, r), r == '\'', r == '’': // accents, Arabic diacritics, apostrophes
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > maxHandle {
		s = strings.TrimRight(s[:maxHandle], "-")
	}
	return s
}

// HandleProblem returns why a handle can't be used ("" when it is valid).
// Availability (uniqueness) is checked separately against the database.
func HandleProblem(h string) string {
	if len(h) < minHandle || len(h) > maxHandle {
		return "length"
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return "characters"
		}
	}
	if h[0] == '-' || h[len(h)-1] == '-' || strings.Contains(h, "--") {
		return "characters"
	}
	if reserved[h] {
		return "reserved"
	}
	for _, p := range blockedPrefixes {
		if strings.HasPrefix(h, p) {
			return "reserved"
		}
	}
	for _, w := range blockedWords {
		if strings.Contains(h, w) {
			return "not_allowed"
		}
	}
	return ""
}

// CountryDefaults derives currency, time zone and languages from the country
// (specs 06 §1 step 2: Arabic + English by default for the GCC).
type CountryDefaults struct {
	Currency string
	Timezone string
	Locales  []string
}

var countries = map[string]CountryDefaults{
	"QA": {"QAR", "Asia/Qatar", []string{"en", "ar"}},
	"AE": {"AED", "Asia/Dubai", []string{"en", "ar"}},
	"SA": {"SAR", "Asia/Riyadh", []string{"en", "ar"}},
	"KW": {"KWD", "Asia/Kuwait", []string{"en", "ar"}},
	"BH": {"BHD", "Asia/Bahrain", []string{"en", "ar"}},
	"OM": {"OMR", "Asia/Muscat", []string{"en", "ar"}},
	"JO": {"JOD", "Asia/Amman", []string{"en", "ar"}},
	"EG": {"EGP", "Africa/Cairo", []string{"en", "ar"}},
	"US": {"USD", "America/New_York", []string{"en"}},
	"GB": {"GBP", "Europe/London", []string{"en"}},
}

// DefaultsFor returns a country's defaults. Its languages are the ones the
// platform speaks (languages.json): a country can list a language before
// Sooquna adds it, and gets it the day it's added.
func DefaultsFor(country string) (CountryDefaults, bool) {
	d, ok := countries[strings.ToUpper(country)]
	if !ok {
		return d, false
	}
	var locales []string
	for _, l := range d.Locales {
		if i18n.Known(l) {
			locales = append(locales, l)
		}
	}
	if len(locales) == 0 {
		locales = []string{i18n.Default}
	}
	d.Locales = locales
	return d, true
}

// SupportedCountries lists countries stores can be created in at launch.
func SupportedCountries() []string {
	return []string{"QA", "AE", "SA", "KW", "BH", "OM", "JO", "EG", "US", "GB"}
}

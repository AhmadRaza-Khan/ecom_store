package sample

import (
	"embed"
	"math"
	"strings"

	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Datasets per industry (specs 32 §3): English and Arabic content, prices
// in QAR converted to the store's currency, picture specs per colour.

// T is a text in English and Arabic (written here); other languages come
// from phrasebooks keyed by the English text, locales/<code>.json
// (docs/I18N.md). Untranslated text stays English.
type T struct{ EN, AR string }

//go:embed locales
var localesFS embed.FS

var phrases = i18n.MustLoadPhrases(localesFS, "locales")

// In returns the text in locale.
func (t T) In(locale string) string {
	if i18n.Base(locale) == "ar" && t.AR != "" {
		return t.AR
	}
	if tr := phrases.Translate(t.EN, locale); tr != "" {
		return tr
	}
	return t.EN
}

// Value is an option value; Color (a hex) makes it a swatch and paints the
// variant's picture.
type Value struct {
	Name  T
	Color string
}

type Option struct {
	Name   T
	Values []Value
}

// Stock levels: normal (12–100 per variant), low (1–4), out (0), mixed
// (some variants sold out).
const (
	stockNormal = ""
	stockLow    = "low"
	stockOut    = "out"
	stockMixed  = "mixed"
)

type Product struct {
	Key         string
	Art         string // art kind
	Color       string // picture colour when no option carries one
	Title, Body T
	Type        T
	Vendor      string
	Price       float64 // QAR
	CompareAt   float64 // QAR; 0 = not on sale
	Options     []Option
	Tags        []string
	Grams       int
	Stock       string
	Collections []string // manual collection keys
	Warranty    T        // electronics: specs.warranty metafield
	Notes       [3]T     // fragrance: top, heart and base notes (fragrance.top/heart/base metafields)
	Specs       T        // electronics: "Label: value" lines (specs.table metafield)
	InBox       T        // electronics: what's in the box, one item per line (specs.in_box metafield)
	New         bool     // in "New arrivals"
}

type Collection struct {
	Key         string
	Title, Body T
	Art, Color  string
	UnderQAR    float64 // smart: price below this (QAR, converted)
}

type Article struct {
	Title, Summary T
	Body           T // HTML
	Art, Color     string
	Tags           []string
}

// Dataset is one industry's sample store.
type Dataset struct {
	Industry    string
	Name        T
	Products    []Product
	Collections []Collection
	Articles    []Article
	About, FAQ  T // HTML
	SizeGuide   T // HTML; fashion only
	BlogTitle   T
	FreeShipQAR float64
	Shipping    float64 // QAR flat rate on sample orders
}

// Industries in the wizard's order; fashion is the default.
var Industries = []string{"fashion", "electronics", "grocery", "beauty"}

// For returns the dataset for industry (fashion when unknown).
func For(industry string) Dataset {
	switch industry {
	case "electronics":
		return electronics()
	case "grocery":
		return grocery()
	case "beauty":
		return beauty()
	}
	return fashion()
}

// IndustryOf maps the wizard's free-text industry to a dataset.
func IndustryOf(s string) string {
	s = strings.ToLower(s)
	for _, k := range []struct{ key, words string }{
		{"electronics", "electronic tech phone gadget computer mobile"},
		{"grocery", "grocery food snack date coffee tea bakery sweets spice"},
		{"beauty", "beauty cosmetic skin oud perfume fragrance bakhoor makeup"},
		{"fashion", "fashion cloth apparel abaya wear shoe bag jewel"},
	} {
		for _, w := range strings.Fields(k.words) {
			if strings.Contains(s, w) {
				return k.key
			}
		}
	}
	if s == "electronics" || s == "grocery" || s == "beauty" {
		return s
	}
	return "fashion"
}

// ---------- prices ----------

// qarPer: how many units of a currency one QAR buys (approximate; sample
// prices only need to look right).
var qarPer = map[string]float64{
	"QAR": 1, "AED": 1.01, "SAR": 1.03, "KWD": 0.0845, "BHD": 0.1035, "OMR": 0.1057, "USD": 0.2747, "EUR": 0.253, "GBP": 0.216,
	"EGP": 13.3, "JOD": 0.195, "LBP": 24600, "MAD": 2.72, "TND": 0.85, "DZD": 36.8, "IQD": 360, "PKR": 76.5, "INR": 23.0,
	"BDT": 32.8, "LKR": 82, "NPR": 36.8, "TRY": 9.4, "CAD": 0.375, "AUD": 0.42, "NZD": 0.46, "CHF": 0.24, "SEK": 2.9, "NOK": 2.95,
	"DKK": 1.89, "PLN": 1.09, "CZK": 6.3, "HUF": 101, "RON": 1.26, "JPY": 41, "CNY": 1.98, "HKD": 2.14, "SGD": 0.36, "MYR": 1.22,
	"IDR": 4400, "PHP": 15.9, "THB": 9.5, "VND": 7000, "KRW": 380, "ZAR": 5.0, "NGN": 420, "KES": 35.5, "BRL": 1.53, "MXN": 5.3,
	"ARS": 270, "CLP": 260, "COP": 1100,
}

// Price converts a QAR price to currency and rounds it the way shops price
// (199, 245, 12.50), returning minor units.
func Price(qar float64, currency string) int64 {
	rate, ok := qarPer[currency]
	if !ok {
		rate = qarPer["USD"]
	}
	exp, err := money.Currency(currency).Exponent()
	if err != nil {
		exp = 2
	}
	v := nice(qar * rate)
	return int64(math.Round(v * math.Pow10(exp)))
}

func nice(v float64) float64 {
	switch {
	case v <= 0:
		return 0
	case v < 10:
		return math.Max(0.25, math.Round(v*4)/4)
	case v < 20:
		return math.Round(v*2) / 2
	case v < 10000:
		n := math.Round(v/5) * 5
		if math.Mod(n, 10) == 0 {
			n--
		}
		return n
	default:
		n := math.Round(v/100) * 100
		return n - 1
	}
}

// Decimal formats minor units as the price string the catalog takes.
func Decimal(minor int64, currency string) string {
	m, err := money.New(minor, currency)
	if err != nil {
		return "0"
	}
	return m.Decimal()
}

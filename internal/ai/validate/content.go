package validate

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/catalog"
)

// Facts are what the store really offers, read from its settings. Copy may
// only promise what's here (or what the merchant's own text already says).
type Facts struct {
	Payments     []string // cod, card, apple_pay, google_pay, bank_transfer, bnpl
	Delivery     []string // shipping, local_delivery, same_day, pickup, international
	FreeShipping bool     // a free rate or free-over threshold exists
	Source       string   // the merchant's own text for this item
}

// Value is one content field the AI wants to write.
type Value struct {
	Field  string // title, body_html, seo_title, seo_description, handle, alt, excerpt
	Locale string // en | ar (store language of the value)
	Text   string
	Ref    string // product:<id>, for messages
}

type claim struct {
	code  string
	re    *regexp.Regexp
	allow func(Facts) bool
}

var never = func(Facts) bool { return false }

// offers: the store has this payment or delivery option.
func offers(v string) func(Facts) bool {
	return func(f Facts) bool {
		return slices.Contains(f.Payments, v) || slices.Contains(f.Delivery, v)
	}
}

var claims = []claim{
	{"fake_reviews", regexp.MustCompile(`(?i)\b\d(\.\d)?\s*(stars?|/\s*5|out of 5)\b|\b(5|five)[- ]star\b|★|⭐|\b\d[\d,]*\+?\s*(reviews|ratings)\b|\b(rated|reviewed)\s+\d|تقييم\s*\d|\d+\s*(نجوم|نجمة)|\d+\s*مراجع`), never},
	{"sold_counter", regexp.MustCompile(`(?i)\b\d[\d,.]*\s*k?\+?\s*(sold|orders|happy customers|customers served|units sold)\b|\bover\s+\d[\d,]*\s+(customers|sold)\b|تم بيع\s*\d|بيعت\s*\d|\d+\s*(عميل سعيد|قطعة مباعة)`), never},
	{"urgency", regexp.MustCompile(`(?i)\bonly\s+\d+\s+(left|remaining)\b|\bselling fast\b|\blimited stock\b|\balmost gone\b|\bhurry\b|\bwhile stocks? last\b|لم يتبق سوى|آخر\s*\d+\s*قطع|الكمية محدودة|أسرع قبل نفاد`), never},
	{"certification", regexp.MustCompile(`(?i)\bcertified\b|\baward[- ]winning\b|\bwon\s+(the\s+)?\w+\s+award\b|\biso\s?\d{3,5}\b|\bfda[- ]approved\b|\bdermatologist[- ]tested\b|\bclinically proven\b|حاصل على شهادة|معتمد من|حائز على جائزة|مثبت سريرياً`), never},
	{"free_shipping", regexp.MustCompile(`(?i)\bfree\s+(shipping|delivery)\b|توصيل مجاني|شحن مجاني|التوصيل المجاني|الشحن المجاني`), func(f Facts) bool { return f.FreeShipping }},
	{"same_day", regexp.MustCompile(`(?i)\bsame[- ]day\b|\bwithin\s+(\d+|one|two)\s+hours?\b|نفس اليوم|خلال\s*\d*\s*ساع`), offers("same_day")},
	{"next_day", regexp.MustCompile(`(?i)\bnext[- ]day\b|\bovernight\b|اليوم التالي`), offers("same_day")},
	{"cod", regexp.MustCompile(`(?i)\bcash on delivery\b|\bcod\b|الدفع عند الاستلام`), offers("cod")},
	{"apple_pay", regexp.MustCompile(`(?i)\bapple\s?pay\b|آبل باي|أبل باي`), offers("apple_pay")},
	{"google_pay", regexp.MustCompile(`(?i)\bgoogle\s?pay\b|جوجل باي`), offers("google_pay")},
	{"bnpl", regexp.MustCompile(`(?i)\b(tabby|tamara|installments?|buy now,? pay later|pay in \d)\b|تقسيط|تابي|تمارا|ادفع لاحقاً`), offers("bnpl")},
	{"pickup", regexp.MustCompile(`(?i)\b(in-store|store) pickup\b|\bclick and collect\b|استلام من المتجر`), offers("pickup")},
	{"international", regexp.MustCompile(`(?i)\bworldwide (shipping|delivery)\b|\bwe ship (internationally|worldwide)\b|شحن دولي|نشحن لجميع دول العالم`), offers("international")},
}

// Claims finds promises the store can't keep: invented reviews, sold
// counters, urgency and certifications always; payment and delivery claims
// unless the store has them configured. Anything the merchant's own text
// already says is theirs to say.
func Claims(v Value, f Facts) []Issue {
	var out []Issue
	src := strings.ToLower(f.Source)
	for _, c := range claims {
		for _, m := range c.re.FindAllString(v.Text, -1) {
			if c.allow(f) || src != "" && strings.Contains(src, strings.ToLower(strings.TrimSpace(m))) {
				continue
			}
			out = append(out, Issue{Code: "claim_" + c.code, Severity: Error, Field: v.Ref,
				Message: fmt.Sprintf("%q makes a claim the store can't back (%s): remove it, or say only what the store's settings or the merchant's own text support.", strings.TrimSpace(m), strings.ReplaceAll(c.code, "_", " "))})
			break
		}
	}
	return out
}

// Language checks Arabic fields are Arabic and English fields English.
func Language(v Value) []Issue {
	text := stripTags(v.Text)
	var letters, arabic, latin int
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		switch {
		case unicode.Is(unicode.Arabic, r):
			arabic++
		case unicode.Is(unicode.Latin, r):
			latin++
		}
	}
	if letters < 4 {
		return nil
	}
	switch v.Locale {
	case "ar":
		if float64(arabic)/float64(letters) < 0.5 {
			return []Issue{{Code: "wrong_language", Severity: Error, Field: v.Ref, Message: "This Arabic field isn't written in Arabic."}}
		}
	case "en":
		if float64(latin)/float64(letters) < 0.6 {
			return []Issue{{Code: "wrong_language", Severity: Error, Field: v.Ref, Message: "This English field isn't written in English."}}
		}
	}
	return nil
}

var (
	reTags      = regexp.MustCompile(`<[^>]*>`)
	reHandleEn  = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	reHandleAny = regexp.MustCompile(`^[\p{L}\p{N}]+(-[\p{L}\p{N}]+)*$`)
)

func stripTags(s string) string { return reTags.ReplaceAllString(s, " ") }

// Field checks one value and returns it cleaned (HTML through the
// platform's sanitiser).
func Field(v Value, cfg aiconfig.Content, f Facts) (string, []Issue) {
	var out []Issue
	text := strings.TrimSpace(v.Text)
	if text == "" {
		return text, []Issue{{Code: "empty", Severity: Error, Field: v.Ref, Message: "The value is empty."}}
	}
	length := func(r aiconfig.Range, what string) {
		n := utf8.RuneCountInString(text)
		if r.Max > 0 && n > r.Max {
			out = append(out, Issue{Code: "too_long", Severity: Error, Field: v.Ref, Message: fmt.Sprintf("The %s is %d characters; keep it to %d so search engines show it whole.", what, n, r.Max)})
		} else if n < r.Min {
			out = append(out, Issue{Code: "too_short", Severity: Warning, Field: v.Ref, Message: fmt.Sprintf("The %s is %d characters; %d-%d works best.", what, n, r.Min, r.Max)})
		}
	}
	switch v.Field {
	case "seo_title":
		length(cfg.MetaTitle, "meta title")
	case "seo_description":
		length(cfg.MetaDescription, "meta description")
	case "alt":
		length(cfg.AltText, "alt text")
	case "title":
		if utf8.RuneCountInString(text) > 255 {
			out = append(out, Issue{Code: "too_long", Severity: Error, Field: v.Ref, Message: "Titles are at most 255 characters."})
		}
	case "handle":
		ok := reHandleEn.MatchString(text)
		if v.Locale == "ar" {
			ok = reHandleAny.MatchString(text)
		}
		if !ok || len(text) > 255 {
			out = append(out, Issue{Code: "bad_handle", Severity: Error, Field: v.Ref, Message: "Handles are lowercase words joined by hyphens (Arabic letters allowed in the Arabic handle)."})
		}
	case "body_html", "excerpt":
		if clean := catalog.SanitizeHTML(text); clean != text {
			out = append(out, Issue{Code: "html_sanitized", Severity: Warning, Field: v.Ref, Message: "Some HTML wasn't allowed and was removed."})
			text = clean
		}
	}
	if v.Field != "handle" {
		out = append(out, Language(v)...)
		out = append(out, Claims(Value{Field: v.Field, Locale: v.Locale, Text: text, Ref: v.Ref}, f)...)
	}
	return text, out
}

// Duplicates flags the same value used by different objects (meta titles
// and descriptions should be unique in a store). values: ref -> value.
func Duplicates(what string, values map[string]string) []Issue {
	seen := map[string]string{}
	var out []Issue
	refs := make([]string, 0, len(values))
	for r := range values {
		refs = append(refs, r)
	}
	slices.Sort(refs)
	for _, r := range refs {
		k := strings.ToLower(strings.Join(strings.Fields(values[r]), " "))
		if k == "" {
			continue
		}
		if first, ok := seen[k]; ok {
			out = append(out, Issue{Code: "duplicate", Severity: Error, Field: r, Message: fmt.Sprintf("Same %s as %s: make each one unique.", what, first)})
			continue
		}
		seen[k] = r
	}
	return out
}

// ---------- contrast ----------

// Contrast is the WCAG contrast ratio of two #rrggbb colours.
func Contrast(a, b string) (float64, bool) {
	la, ok1 := luminance(a)
	lb, ok2 := luminance(b)
	if !ok1 || !ok2 {
		return 0, false
	}
	hi, lo := math.Max(la, lb), math.Min(la, lb)
	return (hi + 0.05) / (lo + 0.05), true
}

func luminance(hex string) (float64, bool) {
	hex = strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) != 6 {
		return 0, false
	}
	var c [3]float64
	for i := range 3 {
		v, err := strconv.ParseUint(hex[i*2:i*2+2], 16, 8)
		if err != nil {
			return 0, false
		}
		s := float64(v) / 255
		if s <= 0.03928 {
			c[i] = s / 12.92
		} else {
			c[i] = math.Pow((s+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2], true
}

// SchemeContrast checks each colour scheme's text/background and
// accent-text/accent pairs reach WCAG AA (4.5:1) in theme settings values.
func SchemeContrast(values map[string]any) []Issue {
	var out []Issue
	str := func(k string) string { s, _ := values[k].(string); return s }
	for n := 1; n <= 9; n++ {
		p := "scheme_" + strconv.Itoa(n) + "_"
		for _, pair := range [][2]string{{"text", "background"}, {"accent_text", "accent"}} {
			fg, bg := str(p+pair[0]), str(p+pair[1])
			if fg == "" || bg == "" {
				continue
			}
			if r, ok := Contrast(fg, bg); ok && r < 4.5 {
				out = append(out, Issue{Code: "low_contrast", Severity: Error, Path: "config/settings_data.json",
					Message: fmt.Sprintf("Scheme %d: %s %s on %s %s has contrast %.1f:1; WCAG AA needs 4.5:1.", n, pair[0], fg, pair[1], bg, r)})
			}
		}
	}
	return out
}

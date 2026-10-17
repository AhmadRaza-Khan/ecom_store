// Package i18n holds Sooquna's own translated text: the languages the
// platform speaks (languages.json), message catalogs keyed by stable ids,
// and phrasebooks for data translated by its English source.
//
// Adding a language is files only (docs/I18N.md):
//
//  1. add it to languages.json;
//  2. drop <code>.json next to any catalog or phrasebook you translate.
//
// English and Arabic are "required": their catalogs must be complete. Any
// other language may be partial; a missing message falls back to the base
// language (fr-CA → fr) and then to English, key by key.
package i18n

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"golang.org/x/text/language"
)

const Default = "en"

// Language is one language Sooquna's own text comes in.
type Language struct {
	Code     string `json:"code"`
	Name     string `json:"name"`    // in English
	Endonym  string `json:"endonym"` // in itself
	Dir      string `json:"dir"`     // ltr | rtl
	Required bool   `json:"required"`
}

//go:embed languages.json
var registry []byte

var (
	languages []Language
	// Supported lists the language codes, in preference order.
	Supported []string
	matcher   language.Matcher
)

func init() {
	if err := json.Unmarshal(registry, &languages); err != nil {
		panic("i18n: languages.json: " + err.Error())
	}
	tags := make([]language.Tag, 0, len(languages))
	for _, l := range languages {
		if l.Code == "" || (l.Dir != "ltr" && l.Dir != "rtl") {
			panic(fmt.Sprintf("i18n: languages.json: bad entry %+v", l))
		}
		Supported = append(Supported, l.Code)
		tags = append(tags, language.Make(l.Code))
	}
	if len(Supported) == 0 || Supported[0] != Default {
		panic("i18n: languages.json must list English first")
	}
	matcher = language.NewMatcher(tags)
}

// Languages returns the platform's languages.
func Languages() []Language { return slices.Clone(languages) }

// Base is a locale's language: "fr-CA" → "fr".
func Base(locale string) string {
	locale = strings.ToLower(strings.TrimSpace(locale))
	if i := strings.IndexAny(locale, "-_"); i > 0 {
		return locale[:i]
	}
	return locale
}

// Known reports whether locale (or its base language) is a platform language.
func Known(locale string) bool {
	return slices.Contains(Supported, locale) || slices.Contains(Supported, Base(locale))
}

// rtlBases are right-to-left scripts, for locales outside the registry
// (a store's content languages, module 28).
var rtlBases = map[string]bool{"ar": true, "he": true, "fa": true, "ur": true, "ps": true, "ckb": true, "sd": true, "yi": true, "dv": true}

// Dir returns the text direction for a locale.
func Dir(locale string) string {
	for _, l := range languages {
		if l.Code == locale || l.Code == Base(locale) {
			return l.Dir
		}
	}
	if rtlBases[Base(locale)] {
		return "rtl"
	}
	return "ltr"
}

// Negotiate picks a platform language: an explicit preference (cookie,
// user setting, store language) wins — exactly or by its base language —
// then the Accept-Language header, then English.
func Negotiate(preferred, acceptLanguage string) string {
	if preferred != "" {
		if slices.Contains(Supported, preferred) {
			return preferred
		}
		if b := Base(preferred); slices.Contains(Supported, b) {
			return b
		}
	}
	tags, _, err := language.ParseAcceptLanguage(acceptLanguage)
	if err != nil || len(tags) == 0 {
		return Default
	}
	_, idx, conf := matcher.Match(tags...)
	if conf == language.No {
		return Default
	}
	return Supported[idx]
}

// chain is the lookup order for a locale: itself, its base, English.
func chain(locale string) []string {
	out := []string{locale}
	if b := Base(locale); b != locale {
		out = append(out, b)
	}
	if locale != Default {
		out = append(out, Default)
	}
	return out
}

// ---------- catalogs ----------

// Catalog maps locale -> key -> message.
type Catalog struct {
	msgs map[string]map[string]string
}

// Load reads every <dir>/<code>.json. Required languages must be present
// and complete; other registry languages may be partial; files for
// languages not in languages.json, and keys English doesn't have, are
// errors (catalogs never drift).
func Load(fsys fs.FS, dir string) (*Catalog, error) {
	c := &Catalog{msgs: map[string]map[string]string{}}
	files, err := fs.Glob(fsys, path.Join(dir, "*.json"))
	if err != nil {
		return nil, fmt.Errorf("i18n: %w", err)
	}
	for _, f := range files {
		code := strings.TrimSuffix(path.Base(f), ".json")
		if !slices.Contains(Supported, code) {
			return nil, fmt.Errorf("i18n: %s: %q is not in languages.json", f, code)
		}
		raw, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, fmt.Errorf("i18n: %w", err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("i18n: %s: %w", f, err)
		}
		c.msgs[code] = m
	}
	en, ok := c.msgs[Default]
	if !ok {
		return nil, fmt.Errorf("i18n: %s/%s.json is missing", dir, Default)
	}
	for _, l := range languages {
		m, ok := c.msgs[l.Code]
		if !ok {
			if l.Required {
				return nil, fmt.Errorf("i18n: %s/%s.json is missing", dir, l.Code)
			}
			continue
		}
		for key := range m {
			if _, ok := en[key]; !ok {
				return nil, fmt.Errorf("i18n: %s/%s.json: %q is not an English key", dir, l.Code, key)
			}
		}
		if l.Required {
			for key := range en {
				if _, ok := m[key]; !ok {
					return nil, fmt.Errorf("i18n: %s/%s.json: missing key %q", dir, l.Code, key)
				}
			}
		}
	}
	return c, nil
}

// MustLoad is Load for package-level catalogs embedded at build time.
func MustLoad(fsys fs.FS, dir string) *Catalog {
	c, err := Load(fsys, dir)
	if err != nil {
		panic(err)
	}
	return c
}

// T translates key into locale, replacing {name} placeholders from args
// (alternating name, value). Missing messages fall back (locale → base →
// English); unknown keys return the key itself so they're visible.
func (c *Catalog) T(locale, key string, args ...string) string {
	msg, ok := "", false
	for _, l := range chain(locale) {
		if msg, ok = c.msgs[l][key]; ok {
			break
		}
	}
	if !ok {
		return key
	}
	if len(args) == 0 {
		return msg
	}
	pairs := make([]string, 0, len(args))
	for i := 0; i+1 < len(args); i += 2 {
		pairs = append(pairs, "{"+args[i]+"}", args[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(msg)
}

// Has reports whether key is translated into locale (or its base
// language) itself, not by falling back to English.
func (c *Catalog) Has(locale, key string) bool {
	for _, l := range chain(locale) {
		if l == Default && Base(locale) != Default {
			return false
		}
		if _, ok := c.msgs[l][key]; ok {
			return true
		}
	}
	return false
}

// Coverage is the share of English keys each language translates (0–1).
func (c *Catalog) Coverage() map[string]float64 {
	out := map[string]float64{}
	n := float64(len(c.msgs[Default]))
	for l, m := range c.msgs {
		if n > 0 {
			out[l] = float64(len(m)) / n
		}
	}
	return out
}

// ---------- text in several languages ----------

// Text is one text in several languages (labels sent to clients, seeded
// data). Get falls back like catalogs.
type Text map[string]string

// Get returns the text in locale (base language, then English, then any).
func (t Text) Get(locale string) string {
	for _, l := range chain(locale) {
		if v := t[l]; v != "" {
			return v
		}
	}
	for _, v := range t {
		return v
	}
	return ""
}

// ---------- phrasebooks ----------

// Phrasebook translates data by its English source text (taxonomy names,
// address labels, sample products): <dir>/<code>.json is {"English": "…"}.
// A phrase without a translation stays English.
type Phrasebook struct {
	phrases map[string]map[string]string // locale -> English -> text
}

// LoadPhrases reads every <dir>/<code>.json for registry languages.
func LoadPhrases(fsys fs.FS, dir string) (*Phrasebook, error) {
	p := &Phrasebook{phrases: map[string]map[string]string{}}
	files, err := fs.Glob(fsys, path.Join(dir, "*.json"))
	if err != nil {
		return nil, fmt.Errorf("i18n: %w", err)
	}
	for _, f := range files {
		code := strings.TrimSuffix(path.Base(f), ".json")
		if !slices.Contains(Supported, code) {
			return nil, fmt.Errorf("i18n: %s: %q is not in languages.json", f, code)
		}
		raw, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, fmt.Errorf("i18n: %w", err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("i18n: %s: %w", f, err)
		}
		p.phrases[code] = m
	}
	return p, nil
}

// MustLoadPhrases is LoadPhrases for embedded phrasebooks.
func MustLoadPhrases(fsys fs.FS, dir string) *Phrasebook {
	p, err := LoadPhrases(fsys, dir)
	if err != nil {
		panic(err)
	}
	return p
}

// Translate returns english in locale (base language next), or "" when
// the phrasebook has no translation.
func (p *Phrasebook) Translate(english, locale string) string {
	if p == nil {
		return ""
	}
	for _, l := range chain(locale) {
		if l == Default {
			break
		}
		if v := p.phrases[l][english]; v != "" {
			return v
		}
	}
	return ""
}

// Languages lists the languages the phrasebook has (besides English).
func (p *Phrasebook) Languages() []string {
	if p == nil {
		return nil
	}
	out := make([]string, 0, len(p.phrases))
	for l := range p.phrases {
		out = append(out, l)
	}
	slices.Sort(out)
	return out
}

// Fill adds the phrasebook's languages to t (keyed by t's English), never
// overwriting a translation t already has.
func (p *Phrasebook) Fill(t Text) Text {
	en := t[Default]
	if en == "" || p == nil {
		return t
	}
	for l := range p.phrases {
		if t[l] == "" {
			if v := p.phrases[l][en]; v != "" {
				t[l] = v
			}
		}
	}
	return t
}

// ---------- request locale ----------

type pathLocaleKey struct{}

// WithPathLocale records the language a storefront URL asked for (/ar/…),
// so every handler behind the prefix — pages, the cart API — follows it.
func WithPathLocale(ctx context.Context, locale string) context.Context {
	return context.WithValue(ctx, pathLocaleKey{}, locale)
}

// PathLocale is the URL's language ("" without a prefix).
func PathLocale(ctx context.Context) string {
	l, _ := ctx.Value(pathLocaleKey{}).(string)
	return l
}

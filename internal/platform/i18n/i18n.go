// Package i18n holds translated strings keyed by stable ids (never concatenated
// sentences). English and Arabic ship from day one; English is the fallback.
//
// Catalogs are JSON objects {"key": "text with {placeholders}"}, one file per
// locale named <locale>.json, embedded by the package that owns the strings.
package i18n

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"golang.org/x/text/language"
)

const Default = "en"

// Supported locales, in preference order for negotiation.
var Supported = []string{"en", "ar"}

var matcher = language.NewMatcher([]language.Tag{language.English, language.Arabic})

// Dir returns the text direction for a locale.
func Dir(locale string) string {
	if locale == "ar" || strings.HasPrefix(locale, "ar-") {
		return "rtl"
	}
	return "ltr"
}

// Negotiate picks a supported locale: an explicit preference (cookie, user
// setting) wins, then the Accept-Language header, then English.
func Negotiate(preferred, acceptLanguage string) string {
	for _, l := range Supported {
		if preferred == l {
			return l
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

// Catalog maps locale -> key -> message.
type Catalog struct {
	msgs map[string]map[string]string
}

// Load reads <dir>/<locale>.json for every supported locale. Every key in the
// default catalog must exist in all others (missing-key check, specs 37).
func Load(fsys fs.FS, dir string) (*Catalog, error) {
	c := &Catalog{msgs: map[string]map[string]string{}}
	for _, l := range Supported {
		raw, err := fs.ReadFile(fsys, path.Join(dir, l+".json"))
		if err != nil {
			return nil, fmt.Errorf("i18n: %w", err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("i18n: %s/%s.json: %w", dir, l, err)
		}
		c.msgs[l] = m
	}
	for key := range c.msgs[Default] {
		for _, l := range Supported {
			if _, ok := c.msgs[l][key]; !ok {
				return nil, fmt.Errorf("i18n: %s/%s.json: missing key %q", dir, l, key)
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
// (alternating name, value). Unknown keys return the key itself so missing
// strings are visible rather than blank.
func (c *Catalog) T(locale, key string, args ...string) string {
	msg, ok := c.msgs[locale][key]
	if !ok {
		if msg, ok = c.msgs[Default][key]; !ok {
			return key
		}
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

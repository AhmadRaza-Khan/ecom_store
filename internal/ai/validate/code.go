package validate

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sooquna/sooquna/internal/render"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Size budgets for an AI-written section (the theme's own JS budget is not
// touched: AI sections carry no JavaScript at all in v1).
const (
	MaxSectionBytes = 64 << 10
	MaxSectionCSS   = 8 << 10
)

// Locales are a theme's storefront strings, flattened ("sections.x.title").
type Locales map[string]map[string]string // locale -> key -> value

// Flatten turns a locale JSON document into dotted keys.
func Flatten(doc map[string]any) map[string]string {
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, c := range t {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				walk(p, c)
			}
		case string:
			out[prefix] = t
		}
	}
	walk("", doc)
	return out
}

var (
	reSchema     = regexp.MustCompile(`(?s)\{%-?\s*schema\s*-?%\}.*?\{%-?\s*endschema\s*-?%\}`)
	reStylesheet = regexp.MustCompile(`(?s)\{%-?\s*stylesheet\s*-?%\}(.*?)\{%-?\s*endstylesheet\s*-?%\}`)
	reStyleTag   = regexp.MustCompile(`(?is)<style[^>]*>(.*?)</style>`)
	reStyleAttr  = regexp.MustCompile(`(?is)\bstyle\s*=\s*"([^"]*)"|\bstyle\s*=\s*'([^']*)'`)
	reComment    = regexp.MustCompile(`(?s)\{%-?\s*comment\s*-?%\}.*?\{%-?\s*endcomment\s*-?%\}|<!--.*?-->`)
	reLiquidTag  = regexp.MustCompile(`(?s)\{%.*?%\}`)
	reLiquidOut  = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	reHTMLTag    = regexp.MustCompile(`(?s)<[^>]*>`)
	reEntity     = regexp.MustCompile(`&[a-zA-Z#0-9]+;`)
	reLetter     = regexp.MustCompile(`\p{L}{2,}`)
	reTextAttr   = regexp.MustCompile(`(?i)\b(alt|title|placeholder|aria-label|aria-description|value)\s*=\s*"([^"{]*\p{L}[^"{]*)"`)

	reScript     = regexp.MustCompile(`(?i)<\s*(script|iframe|object|embed|link|meta|base|frame)\b`)
	reJSBlock    = regexp.MustCompile(`(?i)\{%-?\s*javascript\s*-?%\}`)
	reHandler    = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	reJSURL      = regexp.MustCompile(`(?i)javascript\s*:`)
	reExternal   = regexp.MustCompile(`(?i)(https?:)?//[a-z0-9-]+(\.[a-z0-9-]+)+`)
	reImport     = regexp.MustCompile(`(?i)@import|@font-face`)
	reHexColor   = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	reFuncColor  = regexp.MustCompile(`(?i)\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\s*\(`)
	reNamedColor = regexp.MustCompile(`(?i)(?:^|[\s:,(])(white|black|red|green|blue|yellow|orange|purple|pink|gray|grey|brown|navy|maroon|gold|silver|beige|teal|olive|lime|aqua|fuchsia)\b`)
	rePhysical   = regexp.MustCompile(`(?i)\b(margin|padding|border|inset|scroll-margin|scroll-padding)-(left|right)\b|(?:^|[\s;{])(left|right)\s*:|\bfloat\s*:\s*(left|right)\b|\bclear\s*:\s*(left|right)\b|\btext-align\s*:\s*(left|right)\b|\bborder-(top|bottom)-(left|right)-radius\b`)
	reBigWidth   = regexp.MustCompile(`(?i)\b(min-)?width\s*:\s*(\d{3,})px`)
	reTKey       = regexp.MustCompile(`'([a-z0-9_.-]+)'\s*\|\s*t\b|"([a-z0-9_.-]+)"\s*\|\s*t\b`)
	rePriceOut   = regexp.MustCompile(`(?s)\{\{(.*?)\}\}`)
	rePriceWord  = regexp.MustCompile(`\b[a-z_.]*(price|amount|compare_at)[a-z_]*\b`)
	reCurrency   = regexp.MustCompile(`(?i)\bQAR\b|ر\.ق|\bSAR\b|\bAED\b|\bKWD\b|\bBHD\b|\bOMR\b|\bUSD\b|\$\s?\d`)
	reSettingRef = regexp.MustCompile(`\b(section|block)\.settings\.([a-z0-9_]+)`)
)

// CSS checks a stylesheet (or a style attribute): colours come from theme
// settings / CSS variables, layout uses logical properties only, nothing is
// loaded from elsewhere.
func CSS(path, css string, base int, src string) []Issue {
	var out []Issue
	line := func(off int) int { return lineOf(src, base+off) }
	clean := reLiquidOut.ReplaceAllStringFunc(css, func(s string) string { return strings.Repeat(" ", len(s)) })
	for _, m := range reHexColor.FindAllStringIndex(clean, -1) {
		out = append(out, errf("raw_color", path, line(m[0]), "Colour %s is a raw value: use the theme's colour settings (CSS variables such as var(--color-foreground)).", clean[m[0]:m[1]]))
	}
	for _, m := range reFuncColor.FindAllStringIndex(clean, -1) {
		if strings.HasPrefix(strings.ToLower(clean[m[0]:]), "color-mix") {
			continue
		}
		out = append(out, errf("raw_color", path, line(m[0]), "Colour functions with literal values aren't allowed: use the theme's colour settings."))
	}
	for _, m := range reNamedColor.FindAllStringSubmatchIndex(clean, -1) {
		out = append(out, errf("raw_color", path, line(m[2]), "Named colour %q: use the theme's colour settings.", clean[m[2]:m[3]]))
	}
	for _, m := range rePhysical.FindAllStringIndex(clean, -1) {
		out = append(out, errf("physical_property", path, line(m[0]), "%q is a physical direction: use logical properties (margin-inline-start, inset-inline-end, text-align: start) so the section works right to left.", strings.TrimSpace(clean[m[0]:m[1]])))
	}
	for _, m := range reImport.FindAllStringIndex(clean, -1) {
		out = append(out, errf("external_resource", path, line(m[0]), "@import and @font-face aren't allowed: the theme's fonts are already loaded."))
	}
	for _, m := range reExternal.FindAllStringIndex(clean, -1) {
		out = append(out, errf("external_resource", path, line(m[0]), "External URLs aren't allowed in a section's CSS."))
	}
	for _, m := range reBigWidth.FindAllStringSubmatchIndex(clean, -1) {
		if px, _ := strconv.Atoi(clean[m[4]:m[5]]); px > 360 {
			out = append(out, warnf("fixed_width", path, line(m[0]), "A fixed width of %dpx scrolls sideways on a 360px phone: use max-width or a percentage.", px))
		}
	}
	return out
}

// Markup checks scripts, handlers and external resources in Liquid/HTML.
func Markup(path, src string) []Issue {
	var out []Issue
	body := reSchema.ReplaceAllString(src, "")
	for _, m := range reScript.FindAllStringSubmatchIndex(body, -1) {
		out = append(out, errf("forbidden_tag", path, lineOf(body, m[0]), "<%s> isn't allowed in a section: no scripts, frames, external styles or meta tags.", strings.ToLower(body[m[2]:m[3]])))
	}
	if m := reJSBlock.FindStringIndex(body); m != nil {
		out = append(out, errf("forbidden_tag", path, lineOf(body, m[0]), "{%% javascript %%} isn't allowed in AI sections: they carry no JavaScript."))
	}
	for _, m := range reHandler.FindAllStringIndex(body, -1) {
		out = append(out, errf("inline_handler", path, lineOf(body, m[0]), "Inline event handlers (onclick=…) break the storefront's security policy."))
	}
	for _, m := range reJSURL.FindAllStringIndex(body, -1) {
		out = append(out, errf("inline_handler", path, lineOf(body, m[0]), "javascript: URLs aren't allowed."))
	}
	noOut := reLiquidOut.ReplaceAllStringFunc(reLiquidTag.ReplaceAllStringFunc(body, blank), blank)
	for _, m := range reExternal.FindAllStringIndex(noOut, -1) {
		out = append(out, errf("external_resource", path, lineOf(body, m[0]), "External URLs aren't allowed: link store pages with routes, images with image_url, assets with asset_url."))
	}
	return out
}

func blank(s string) string { return strings.Repeat(" ", len(s)) }

// Strings finds copy written into the template instead of a locale key or
// a setting, and locale keys missing in English or Arabic.
func Strings(path, src string, locales Locales) []Issue {
	var out []Issue
	body := reSchema.ReplaceAllStringFunc(src, blank)
	body = reStylesheet.ReplaceAllStringFunc(body, blank)
	body = reStyleTag.ReplaceAllStringFunc(body, blank)
	body = reComment.ReplaceAllStringFunc(body, blank)
	for _, m := range reTextAttr.FindAllStringSubmatchIndex(body, -1) {
		out = append(out, errf("hardcoded_string", path, lineOf(body, m[0]), "The %s text %q is written into the template: use a locale key (en + ar) or a setting.", body[m[2]:m[3]], body[m[4]:m[5]]))
	}
	text := reHTMLTag.ReplaceAllStringFunc(reLiquidOut.ReplaceAllStringFunc(reLiquidTag.ReplaceAllStringFunc(body, blank), blank), blank)
	text = reEntity.ReplaceAllStringFunc(text, blank)
	for _, m := range reLetter.FindAllStringIndex(text, -1) {
		out = append(out, errf("hardcoded_string", path, lineOf(text, m[0]), "%q is written into the template: use a locale key (en + ar) or a setting.", strings.TrimSpace(text[m[0]:m[1]])))
		break // one is enough to say it; the model fixes the template as a whole
	}
	for _, m := range reTKey.FindAllStringSubmatch(body, -1) {
		key := m[1] + m[2]
		for _, loc := range []string{"en", "ar"} {
			if _, ok := locales[loc][key]; !ok {
				out = append(out, errf("missing_locale_key", path, 0, "Locale key %q is missing in %s.", key, loc))
			}
		}
	}
	return out
}

// Money: prices only through the money filters; no currency written in.
func Money(path, src string) []Issue {
	var out []Issue
	body := reSchema.ReplaceAllStringFunc(src, blank)
	for _, m := range rePriceOut.FindAllStringSubmatchIndex(body, -1) {
		expr := body[m[2]:m[3]]
		if rePriceWord.MatchString(expr) && !strings.Contains(expr, "money") && !strings.Contains(expr, "| t") {
			out = append(out, errf("price_format", path, lineOf(body, m[0]), "Prices go through the money filter ({{ product.price | money }}), never printed raw."))
		}
	}
	text := reLiquidOut.ReplaceAllStringFunc(reLiquidTag.ReplaceAllStringFunc(body, blank), blank)
	for _, m := range reCurrency.FindAllStringIndex(text, -1) {
		out = append(out, errf("hardcoded_currency", path, lineOf(text, m[0]), "Don't write a currency: the money filter shows the store's currency."))
	}
	return out
}

// Section runs every code check on a section file the AI wrote.
func Section(path, src string, locales Locales) []Issue {
	var out []Issue
	if !strings.HasPrefix(path, "sections/") || !strings.HasSuffix(path, ".liquid") || !themepkg.ValidPath(path) {
		return []Issue{errf("bad_path", path, 0, "New sections live at sections/<name>.liquid.")}
	}
	if len(src) > MaxSectionBytes {
		out = append(out, errf("too_large", path, 0, "The section is %d KB; the limit is %d KB.", len(src)>>10, MaxSectionBytes>>10))
	}
	if _, err := render.Parse(path, []byte(src)); err != nil {
		out = append(out, errf("liquid_syntax", path, 0, "Liquid doesn't parse: %v", err))
	}
	sch, probs := themepkg.ParseSchema(path, []byte(src))
	for _, p := range themepkg.Errors(probs) {
		out = append(out, errf("schema", path, p.Line, "%s", p.Message))
	}
	if sch == nil {
		out = append(out, errf("schema", path, 0, "The section needs a {%% schema %%} with a name, settings and a preset."))
	} else {
		out = append(out, deadSettings(path, src, sch)...)
		if len(sch.Presets) == 0 {
			out = append(out, errf("schema", path, 0, "Add a preset so the section can be added from the editor."))
		}
	}
	css := 0
	for _, m := range reStylesheet.FindAllStringSubmatchIndex(src, -1) {
		css += m[3] - m[2]
		out = append(out, CSS(path, src[m[2]:m[3]], m[2], src)...)
	}
	for _, m := range reStyleTag.FindAllStringSubmatchIndex(src, -1) {
		css += m[3] - m[2]
		out = append(out, CSS(path, src[m[2]:m[3]], m[2], src)...)
	}
	for _, m := range reStyleAttr.FindAllStringSubmatchIndex(src, -1) {
		if m[2] >= 0 {
			out = append(out, CSS(path, src[m[2]:m[3]], m[2], src)...)
		} else {
			out = append(out, CSS(path, src[m[4]:m[5]], m[4], src)...)
		}
	}
	if css > MaxSectionCSS {
		out = append(out, errf("too_large", path, 0, "The section's CSS is %d KB; the limit is %d KB.", css>>10, MaxSectionCSS>>10))
	}
	out = append(out, Markup(path, src)...)
	out = append(out, Strings(path, src, locales)...)
	out = append(out, Money(path, src)...)
	return out
}

// deadSettings: every setting is used, and every used setting exists.
func deadSettings(path, src string, sch *themepkg.Schema) []Issue {
	var out []Issue
	body := reSchema.ReplaceAllString(src, "")
	used := map[string]bool{}
	for _, m := range reSettingRef.FindAllStringSubmatch(body, -1) {
		used[m[1]+"."+m[2]] = true
	}
	declared := map[string]bool{}
	for _, s := range sch.Settings {
		if s.ID == "" || s.Type == "header" || s.Type == "paragraph" {
			continue
		}
		declared["section."+s.ID] = true
		if !used["section."+s.ID] {
			out = append(out, errf("dead_setting", path, 0, "Setting %q is never used in the template: remove it or use it.", s.ID))
		}
	}
	for _, b := range sch.Blocks {
		for _, s := range b.Settings {
			if s.ID != "" {
				declared["block."+s.ID] = true
			}
		}
	}
	var undef []string
	for k := range used {
		// Theme blocks (@theme) declare their own settings in blocks/*.liquid.
		if !declared[k] && (strings.HasPrefix(k, "section.") || !hasThemeBlocks(sch)) {
			undef = append(undef, k)
		}
	}
	slices.Sort(undef)
	for _, k := range undef {
		out = append(out, errf("undefined_setting", path, 0, "%s isn't declared in the schema.", k))
	}
	return out
}

func hasThemeBlocks(sch *themepkg.Schema) bool {
	for _, b := range sch.Blocks {
		if b.Type == "@theme" || b.Type == "@app" {
			return true
		}
	}
	return false
}

// ThemeFiles checks the JSON documents the AI changed (templates, section
// groups, settings_data) with the theme's own value rules.
func ThemeFiles(files themepkg.Files, paths []string) []Issue {
	var out []Issue
	for _, p := range paths {
		for _, pr := range themepkg.CheckFile(files, p) {
			sev := Warning
			if pr.Severity == "error" {
				sev = Error
			}
			out = append(out, Issue{Code: "theme_check", Severity: sev, Path: p, Line: pr.Line, Message: pr.Message})
		}
		if strings.HasSuffix(p, ".json") && (strings.HasPrefix(p, "templates/") || strings.HasPrefix(p, "sections/") || p == "config/settings_data.json") {
			for _, pr := range themepkg.CheckValues(files, p) {
				out = append(out, Issue{Code: "setting_value", Severity: Error, Path: p, Line: pr.Line, Message: pr.Message})
			}
		}
	}
	return out
}

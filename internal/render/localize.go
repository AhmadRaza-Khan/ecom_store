package render

import (
	"embed"
	"fmt"
	"slices"
	"strings"

	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/platform/i18n"
)

// Storefront languages and translated content (specs 28): the published
// languages, the store's formats, and translations loaded once per page
// and cached by resource.

// noDB: a render without a database (engine unit tests).
func (st *state) noDB() bool { return st.r == nil || st.r.tdb == nil }

// translating: the page is in a language other than the primary one.
func (st *state) translating() bool { return st.lang != "" && st.lang != st.primaryLang() }

// published: the store's published languages, primary first.
func (st *state) published() []string {
	if st.locales == nil && st.noDB() { // unit tests: no database
		return []string{st.primaryLang()}
	}
	if st.locales == nil {
		list, err := localize.Published(st.ctx, st.tx, strings.ToLower(st.sc.PrimaryLocale))
		if err != nil || len(list) == 0 {
			list = []string{strings.ToLower(st.sc.PrimaryLocale)}
		}
		st.locales = list
	}
	return st.locales
}

// locSettings: digits, Hijri dates, money formats, translated handles.
func (st *state) locSettings() localize.Settings {
	if st.locSet == nil && st.noDB() {
		return localize.Settings{}
	}
	if st.locSet == nil {
		s, _ := localize.LoadSettings(st.ctx, st.tx)
		st.locSet = &s
	}
	return *st.locSet
}

// tr returns translations (id → key → value) of resources of one type in
// the page's language, loading only ids not cached yet.
func (l *loader) tr(typ string, ids ...string) map[string]map[string]string {
	st := l.st
	if st == nil || st.noDB() || !st.translating() {
		return nil
	}
	if st.trCache == nil {
		st.trCache = map[string]map[string]map[string]string{}
	}
	cache := st.trCache[typ]
	if cache == nil {
		cache = map[string]map[string]string{}
		st.trCache[typ] = cache
	}
	var missing []string
	for _, id := range ids {
		if _, ok := cache[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		got, err := localize.Lookup(st.ctx, st.tx, typ, st.lang, missing)
		if err == nil {
			for _, id := range missing {
				cache[id] = got[id] // nil when untranslated: cached as such
			}
		}
	}
	return cache
}

// one returns a resource's translations (nil when none).
func (l *loader) one(typ, id string) map[string]string {
	return l.tr(typ, id)[id]
}

func or(m map[string]string, key, fallback string) string {
	if v, ok := m[key]; ok && v != "" {
		return v
	}
	return fallback
}

// handleFor: the translated handle when the store translates URLs.
func (l *loader) handleFor(m map[string]string, handle string) string {
	if l.st != nil && l.st.locSettings().TranslateHandles {
		return or(m, "handle", handle)
	}
	return handle
}

// resourceByHandle resolves a translated handle in the page's language.
func (l *loader) resourceByHandle(typ, handle string) (string, bool) {
	if l.st == nil || !l.st.translating() || !l.st.locSettings().TranslateHandles {
		return "", false
	}
	return localize.ByHandle(l.ctx, l.tx, typ, l.st.lang, handle)
}

// translateProduct applies a product's translations to its row, options
// and variants (option values keep variant pickers consistent).
func (l *loader) translateProduct(p *productRow, options []productOption, vs []variantRow, t map[string]string) {
	if t == nil {
		return
	}
	p.Title, p.Body = or(t, "title", p.Title), or(t, "body_html", p.Body)
	p.SEOTitle, p.SEODesc = or(t, "seo_title", p.SEOTitle), or(t, "seo_description", p.SEODesc)
	p.Handle = l.handleFor(t, p.Handle)
	values := map[int]map[string]string{}
	for i := range options {
		pos := options[i].Position
		options[i].Name = or(t, fmt.Sprintf("option%d.name", pos), options[i].Name)
		values[pos] = map[string]string{}
		for j, v := range options[i].Values {
			tv := or(t, fmt.Sprintf("option%d.value:%s", pos, v), v)
			values[pos][v] = tv
			options[i].Values[j] = tv
		}
	}
	for i := range vs {
		v := &vs[i]
		var parts, orig []string
		for pos, o := range []*string{v.O1, v.O2, v.O3} {
			if o == nil {
				continue
			}
			orig = append(orig, *o)
			tv := or(values[pos+1], *o, *o)
			parts = append(parts, tv)
			n := tv
			switch pos {
			case 0:
				v.O1 = &n
			case 1:
				v.O2 = &n
			case 2:
				v.O3 = &n
			}
		}
		if v.Title == strings.Join(orig, " / ") && len(parts) > 0 {
			v.Title = strings.Join(parts, " / ")
		}
	}
}

// ---------- theme content ----------

// themeTr: the theme's translated section text, by key prefix
// ("templates/index.json/sections/hero[/blocks/b1]") then setting id.
func (st *state) themeTr() map[string]map[string]string {
	if !st.translating() || st.noDB() {
		return nil
	}
	if st.themeContent == nil {
		st.themeContent = map[string]map[string]string{}
		got, err := localize.Lookup(st.ctx, st.tx, "theme", st.lang, []string{st.c.id.String()})
		if err == nil {
			for k, v := range got[st.c.id.String()] {
				prefix, id, ok := strings.Cut(k, "/settings/")
				if !ok || strings.Contains(id, "/") {
					continue
				}
				if st.themeContent[prefix] == nil {
					st.themeContent[prefix] = map[string]string{}
				}
				st.themeContent[prefix][id] = v
			}
		}
	}
	return st.themeContent
}

// trSettings overlays translated text settings for the current section
// or block (st.trPrefix).
func (st *state) trSettings(raw map[string]any) map[string]any {
	if st.trPrefix == "" {
		return raw
	}
	t := st.themeTr()[st.trPrefix]
	if len(t) == 0 {
		return raw
	}
	out := make(map[string]any, len(raw)+len(t))
	for k, v := range raw {
		out[k] = v
	}
	for k, v := range t {
		out[k] = v
	}
	return out
}

// sectionTrPrefix: the translation key prefix of a rendered section id.
func (st *state) sectionTrPrefix(id string) string {
	if !st.translating() {
		return ""
	}
	switch {
	case strings.HasPrefix(id, "template--"):
		if p := st.templatePath(st.templateName, st.templateSuffix); strings.HasSuffix(p, ".json") {
			return p + "/sections/" + strings.TrimPrefix(id, "template--")
		}
	case strings.HasPrefix(id, "sections--"):
		if g, key, ok := strings.Cut(strings.TrimPrefix(id, "sections--"), "__"); ok {
			return "sections/" + g + ".json/sections/" + key
		}
	}
	return ""
}

// themeString: a theme text the merchant overrode for this language
// (Translate › Theme texts), else "".
func (st *state) themeString(key string) (string, bool) {
	if st.noDB() {
		return "", false
	}
	if st.themeStrings == nil {
		st.themeStrings = map[string]string{}
		got, err := localize.Lookup(st.ctx, st.tx, "theme_strings", st.lang, []string{st.c.id.String()})
		if err == nil && got[st.c.id.String()] != nil {
			st.themeStrings = got[st.c.id.String()]
		}
	}
	v, ok := st.themeStrings[key]
	return v, ok && v != ""
}

// ---------- languages on the page ----------

// alternates: hreflang links for every published language (+ x-default).
func (st *state) alternates(origin string) string {
	langs := st.published()
	if len(langs) < 2 {
		return ""
	}
	path := st.req.URL.Path
	q := st.req.URL.Query()
	for _, k := range []string{"design_token", "preview_theme", "preview_launch", "section_id", "sections"} {
		q.Del(k)
	}
	query := ""
	if enc := q.Encode(); enc != "" {
		query = "?" + enc
	}
	var b strings.Builder
	primary := st.primaryLang()
	for _, l := range langs {
		prefix := ""
		if l != primary {
			prefix = "/" + l
		}
		p := prefix + path
		if p != "/" && strings.HasSuffix(p, "/") {
			p = strings.TrimSuffix(p, "/")
		}
		if p == "" {
			p = "/"
		}
		fmt.Fprintf(&b, `<link rel="alternate" hreflang="%s" href="%s">`, esc(l), esc(origin+p+query))
	}
	fmt.Fprintf(&b, `<link rel="alternate" hreflang="x-default" href="%s">`, esc(origin+path+query))
	return b.String()
}

// languageSuggestion: on a first visit, offer the shopper's browser
// language when the store has it (a banner, never a redirect; bots and an
// explicit choice — the localization cookie — never see it).
func (st *state) languageSuggestion() string {
	langs := st.published()
	if len(langs) < 2 || st.design || st.preview {
		return ""
	}
	type opt struct {
		Code, Name, Text, Yes, No, URL string
	}
	path := st.req.URL.Path
	var opts []opt
	for _, l := range langs {
		if l == st.lang {
			continue
		}
		prefix := ""
		if l != st.primaryLang() {
			prefix = "/" + l
		}
		lang := localize.LanguageOf(l)
		name := l
		if lang != nil {
			name = lang.Endonym
		}
		// In the offered language itself (locales/<code>.json; English otherwise).
		text, yes, no := msgs.T(l, "language_offer.text", "name", name), msgs.T(l, "language_offer.yes", "name", name), msgs.T(l, "language_offer.no")
		opts = append(opts, opt{l, name, text, yes, no, prefix + path})
	}
	if len(opts) == 0 {
		return ""
	}
	var js strings.Builder
	js.WriteString("{")
	for i, o := range opts {
		if i > 0 {
			js.WriteString(",")
		}
		fmt.Fprintf(&js, "%q:{t:%q,y:%q,n:%q,u:%q,d:%q}", o.Code, o.Text, o.Yes, o.No, o.URL, localize.Dir(o.Code))
	}
	js.WriteString("}")
	return `<script>(function(o){try{if(/(^|; )localization=/.test(document.cookie)||/bot|crawl|spider|slurp/i.test(navigator.userAgent))return;` +
		`var w=(navigator.languages||[navigator.language||""]).map(function(x){return x.toLowerCase().split("-")[0]});var c=null;` +
		`for(var i=0;i<w.length;i++){if(w[i]===document.documentElement.lang)return;if(o[w[i]]){c=w[i];break}}if(!c)return;var x=o[c];` +
		`var set=function(v){document.cookie="localization="+v+";path=/;max-age=31536000;samesite=lax"};` +
		`addEventListener("DOMContentLoaded",function(){var b=document.createElement("div");b.dir=x.d;b.lang=c;b.setAttribute("role","region");` +
		`b.style.cssText="position:fixed;inset-inline:12px;bottom:12px;z-index:2147483000;display:flex;flex-wrap:wrap;gap:8px 12px;align-items:center;justify-content:space-between;padding:12px 14px;border-radius:12px;background:#fff;color:#111;font:14px/1.4 system-ui,sans-serif;box-shadow:0 8px 30px rgba(0,0,0,.15)";` +
		`var p=document.createElement("span");p.textContent=x.t;var y=document.createElement("a");y.href=x.u+location.search;y.textContent=x.y;` +
		`y.style.cssText="padding:8px 14px;border-radius:999px;background:#111;color:#fff;text-decoration:none;font-weight:600";y.onclick=function(){set(c)};` +
		`var n=document.createElement("button");n.type="button";n.textContent=x.n;n.style.cssText="all:unset;cursor:pointer;padding:8px 6px;text-decoration:underline";` +
		`n.onclick=function(){set(document.documentElement.lang);b.remove()};var a=document.createElement("span");a.style.cssText="display:flex;gap:8px;align-items:center";` +
		`a.append(y,n);b.append(p,a);document.body.appendChild(b)})}catch(e){}})(` + js.String() + `);</script>`
}

// localeAllowed: a /xx prefix is served only for a published language.
func (st *state) localeAllowed(l string) bool {
	return slices.Contains(st.published(), l)
}

// translateCartItems shows cart lines in the page's language.
func (st *state) translateCartItems(items []any) {
	if !st.translating() {
		return
	}
	var ids []string
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			ids = append(ids, fmt.Sprint(m["product_id"]))
		}
	}
	trs := st.l.tr("product", ids...)
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		t := trs[fmt.Sprint(m["product_id"])]
		if t == nil {
			continue
		}
		title, _ := m["product_title"].(string)
		title = or(t, "title", title)
		m["product_title"] = title
		vt, _ := m["variant_title"].(string)
		if vt != "" && vt != "Default Title" {
			parts := strings.Split(vt, " / ")
			for j, p := range parts {
				for pos := 1; pos <= 3; pos++ {
					if v := t[fmt.Sprintf("option%d.value:%s", pos, p)]; v != "" {
						parts[j] = v
						break
					}
				}
			}
			vt = strings.Join(parts, " / ")
			m["variant_title"] = vt
			m["title"] = title + " - " + vt
		} else {
			m["title"] = title
		}
	}
}

// The storefront's own text (the language offer) in every platform
// language that has it: locales/<code>.json (docs/I18N.md).
//
//go:embed locales
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

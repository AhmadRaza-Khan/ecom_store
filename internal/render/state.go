package render

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// state is one page render: the theme, the request, data access and limits.
// Templates reach it through the hidden __state binding (it prints as "").
type state struct {
	r *Renderer
	// The signed-in customer (set by customerObj) and the rewards
	// launcher for content_for_header (specs-v2/50).
	customerID  *uuid.UUID
	loyaltyHead string
	modelLoader bool // the <model-viewer> loader is on the page (specs-v2/68)
	ctx         context.Context
	tx          db.TenantTx
	req         *http.Request
	c           *compiled
	l           *loader
	filters     []search.FilterSpec // storefront filters (search.go), loaded once
	captured    map[string]bool     // text produced by {% capture %} in this render
	sc          tenancy.StoreContext
	role        string // the theme's role (main / unpublished)
	// A launch preview (specs-v2/57): its changes live in this savepoint,
	// rolled back by close.
	launchSP   pgx.Tx
	launchName string
	lang       string
	layout     string

	globals         map[string]any
	pageType        string
	templateName    string
	templateSuffix  string
	selectedVariant string
	preview         bool   // errors are shown inline (theme preview)
	design          bool   // the visual editor's preview (draft overlay, inspector)
	appAssets       string // inside an app block or embed: its assets base (specs-v2/43)
	designToken     string
	badLocale       string // a /xx prefix for a language the store doesn't publish

	// languages & translations (localize.go)
	locales      []string
	locSet       *localize.Settings
	trCache      map[string]map[string]map[string]string
	themeContent map[string]map[string]string
	themeStrings map[string]string
	trPrefix     string // the section/block being rendered, for theme content translations

	feat *features.Set // the store's features (specs 39), loaded on first use

	depth       int
	sections    int
	styles      map[string]bool
	counters    map[string]int
	stack       []*Obj
	menus       map[string]any
	closest     map[string]any
	policyHTML  string
	prefsLoaded *content.StorefrontPrefs
	logged      int
	loops       int  // loop iterations so far (limits.go)
	loopsCut    bool // a loop hit the limit
}

func (st *state) String() string { return "" }

// problem records a theme error: logged, and kept per theme (7 days, one
// entry per file and message) for the admin's "Theme errors" panel.
func (st *state) problem(path string, err error) {
	st.logErr(path, err)
	if st.r.rc == nil || errors.Is(err, context.Canceled) {
		return
	}
	msg := err.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	key := theme.ErrorsKey(st.sc.ID, st.c.id)
	raw, _ := json.Marshal(theme.RenderError{Path: path, Message: msg, URL: st.req.URL.Path, At: time.Now().UTC()})
	ctx := st.ctx
	if n, _ := st.r.rc.HLen(ctx, key).Result(); n >= 100 {
		return
	}
	pipe := st.r.rc.Pipeline()
	pipe.HSet(ctx, key, path+"|"+msg, raw)
	pipe.Expire(ctx, key, 7*24*time.Hour)
	_, _ = pipe.Exec(ctx)
}

func (st *state) logErr(what string, err error) {
	if st.logged > 20 || errors.Is(err, context.Canceled) {
		return
	}
	st.logged++
	st.r.log.WarnContext(st.ctx, "storefront render", slog.String("part", what), slog.String("store", st.sc.Handle), slog.Any("error", err))
}

func (st *state) query(k string) string { return st.req.URL.Query().Get(k) }
func (st *state) path() string          { return st.req.URL.Path }

func (st *state) linklists() map[string]any {
	if st.menus == nil {
		st.menus = st.l.contentLinklists()
	}
	return st.menus
}

// bindings: the theme's globals plus the hidden state.
func (st *state) bindings(extra map[string]any) map[string]any {
	b := make(map[string]any, len(st.globals)+len(extra)+1)
	for k, v := range st.globals {
		b[k] = v
	}
	for k, v := range extra {
		b[k] = v
	}
	b["__state"] = st
	b["__kw"] = kwMark
	return b
}

func stateOf(b map[string]any) *state {
	st, _ := b["__state"].(*state)
	return st
}

// ---------- translations ----------

func (st *state) lookup(lang, key string) (any, bool) {
	var cur any = st.c.locales[lang]
	for _, part := range strings.Split(key, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[part]; !ok {
			return nil, false
		}
	}
	return cur, cur != nil
}

// translate returns a storefront string (current language, its base
// language — fr-CA → fr — then the theme's default), or fallback.
func (st *state) translate(key, fallback string) string {
	for _, lang := range []string{st.lang, i18n.Base(st.lang), st.c.defaultLang} {
		if v, ok := st.lookup(lang, key); ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return fallback
}

// ---------- rendering ----------

const maxDepth = 10

func (st *state) errorHTML(path string, err error) string {
	st.problem(path, err)
	if st.preview {
		return `<div style="padding:8px 12px;margin:8px;border:1px solid #f87171;background:#fef2f2;color:#991b1b;font:13px/1.4 monospace;border-radius:6px">` +
			template.HTMLEscapeString(fmt.Sprintf("Liquid error (%s): %v", path, err)) + `</div>`
	}
	return "<!-- Liquid error -->"
}

// renderFile renders a theme file with extra bindings.
func (st *state) renderFile(path string, extra map[string]any) (string, error) {
	if st.depth >= maxDepth {
		return "", fmt.Errorf("templates are nested more than %d deep", maxDepth)
	}
	if err := st.ctx.Err(); err != nil {
		return "", err
	}
	t, err := st.c.template(path)
	if err != nil {
		return "", err
	}
	if t == nil {
		return "", fmt.Errorf("%s doesn't exist", path)
	}
	st.depth++
	defer func() { st.depth-- }()
	var buf bytes.Buffer
	if ferr := t.FRender(&limitWriter{w: &buf}, st.bindings(extra)); ferr != nil {
		return buf.String(), ferr
	}
	return buf.String(), nil
}

// ---------- sections & blocks ----------

// blockObjs builds block objects in order, with their settings resolved
// against the section's (or theme block's) schema.
func (st *state) blockObjs(parent *themepkg.Schema, blocks map[string]themepkg.BlockData, order []string, section *Obj) []any {
	if len(order) == 0 {
		for id := range blocks {
			order = append(order, id)
		}
		sort.Strings(order)
	}
	out := []any{}
	for _, id := range order {
		bd, ok := blocks[id]
		if !ok || bd.Disabled || bd.Static || !st.blockAllowed(parent, bd.Type) {
			continue
		}
		out = append(out, st.blockObj(parent, id, bd, section))
	}
	return out
}

func (st *state) blockObj(parent *themepkg.Schema, id string, bd themepkg.BlockData, section *Obj) *Obj {
	var defs []themepkg.Setting
	themeBlock := st.c.has("blocks/" + bd.Type + ".liquid")
	if themeBlock {
		defs = st.c.schema("blocks/" + bd.Type + ".liquid").Settings
	} else if parent != nil {
		for _, b := range parent.Blocks {
			if b.Type == bd.Type {
				defs = b.Settings
			}
		}
	}
	attrs := html("")
	switch {
	case st.design:
		sid, _ := section.fields["id"].(string)
		attrs = html(fmt.Sprintf(`data-block-id="%s" data-block-type="%s" data-block-section="%s"`,
			template.HTMLEscapeString(id), template.HTMLEscapeString(bd.Type), template.HTMLEscapeString(sid)))
	case st.preview:
		attrs = html(fmt.Sprintf(`data-block-id="%s"`, template.HTMLEscapeString(id)))
	}
	o := newObj("block", bd.Type, map[string]any{"id": id, "type": bd.Type, "sooquna_attributes": attrs, "__theme_block": themeBlock})
	parentPrefix := st.trPrefix
	if parentPrefix != "" {
		st.trPrefix = parentPrefix + "/blocks/" + id
	}
	o.Set("settings", st.l.settingsObj(defs, st.trSettings(bd.Settings)))
	var schema *themepkg.Schema
	if themeBlock {
		schema = st.c.schema("blocks/" + bd.Type + ".liquid")
	}
	o.Set("blocks", st.blockObjs(schema, bd.Blocks, bd.BlockOrder, section))
	st.trPrefix = parentPrefix
	o.fields["__static"] = bd.Blocks
	return o
}

var cssClass = func(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, s)
}

// renderSection renders one section with its wrapper element.
func (st *state) renderSection(id string, sd themepkg.SectionData, groupClass string) string {
	if st.sections >= 200 {
		return st.errorHTML(id, fmt.Errorf("a page can render at most 200 sections"))
	}
	st.sections++
	path := "sections/" + sd.Type + ".liquid"
	if !st.c.has(path) {
		return st.errorHTML(path, fmt.Errorf("section type %q doesn't exist", sd.Type))
	}
	schema := st.c.schema(path)
	if !st.featureOn(schema.Capability) {
		return "" // the feature is off: no markup, no script
	}
	sec := newObj("section", id, map[string]any{"id": id, "index": st.sections, "location": groupClass})
	outerPrefix := st.trPrefix
	st.trPrefix = st.sectionTrPrefix(id)
	sec.Set("settings", st.l.settingsObj(schema.Settings, st.trSettings(sd.Settings)))
	sec.Set("blocks", st.blockObjs(schema, sd.Blocks, sd.BlockOrder, sec))
	sec.fields["__static"] = sd.Blocks
	st.stack = append(st.stack, sec)
	body, err := st.renderFile(path, map[string]any{"section": sec})
	st.stack = st.stack[:len(st.stack)-1]
	st.trPrefix = outerPrefix
	if err != nil {
		body += st.errorHTML(path, err)
	}
	tag := schema.Tag
	switch tag {
	case "article", "aside", "div", "footer", "header", "section":
	default:
		tag = "div"
	}
	class := strings.Join(strings.Fields("sooquna-section "+groupClass+" "+cssClass(schema.Class)), " ")
	design := ""
	if st.design {
		design = fmt.Sprintf(` data-section-id="%s" data-section-type="%s" data-section-name="%s"`, template.HTMLEscapeString(id),
			template.HTMLEscapeString(sd.Type), template.HTMLEscapeString(cmp.Or(schema.Name, sd.Type)))
	}
	return fmt.Sprintf(`<%s id="sooquna-section-%s" class="%s"%s>%s</%s>`, tag, template.HTMLEscapeString(id), class, design, body, tag)
}

// renderGroup renders a section group (sections/header-group.json).
func (st *state) renderGroup(name string) string {
	g := st.c.jsonTemplate("sections/" + name + ".json")
	if g == nil {
		return st.errorHTML(name, fmt.Errorf("section group %q doesn't exist", name))
	}
	var b strings.Builder
	for _, key := range g.Order {
		sd := g.Sections[key]
		if sd.Disabled {
			continue
		}
		b.WriteString(st.renderSection("sections--"+name+"__"+key, sd, "sooquna-section-group-"+name))
	}
	return b.String()
}

// templatePath finds templates/<name>[.<suffix>].(json|liquid).
func (st *state) templatePath(name, suffix string) string {
	var tries []string
	if suffix != "" {
		tries = append(tries, "templates/"+name+"."+suffix+".json", "templates/"+name+"."+suffix+".liquid")
	}
	tries = append(tries, "templates/"+name+".json", "templates/"+name+".liquid")
	for _, p := range tries {
		if st.c.has(p) {
			return p
		}
	}
	return ""
}

// renderTemplate renders the page body for content_for_layout.
func (st *state) renderTemplate(path string) string {
	st.layout = "theme"
	if strings.HasSuffix(path, ".liquid") {
		out, err := st.renderFile(path, nil)
		if err != nil {
			out += st.errorHTML(path, err)
		}
		return out
	}
	t := st.c.jsonTemplate(path)
	if t == nil {
		return st.errorHTML(path, fmt.Errorf("invalid template"))
	}
	switch l := t.Layout.(type) {
	case bool:
		if !l {
			st.layout = ""
		}
	case string:
		st.layout = l
	}
	var b strings.Builder
	for _, key := range t.Order {
		sd, ok := t.Sections[key]
		if !ok || sd.Disabled {
			continue
		}
		b.WriteString(st.renderSection("template--"+key, sd, ""))
	}
	return wrap(t.Wrapper, b.String())
}

// wrap applies a JSON template's "wrapper": "div.class#id[attr=value]".
func wrap(spec, inner string) string {
	if spec == "" {
		return inner
	}
	tag, rest := spec, ""
	if i := strings.IndexAny(spec, ".#["); i >= 0 {
		tag, rest = spec[:i], spec[i:]
	}
	switch tag {
	case "div", "main", "section":
	default:
		return inner
	}
	var classes []string
	attrs := ""
	for rest != "" {
		switch rest[0] {
		case '.', '#':
			j := strings.IndexAny(rest[1:], ".#[")
			val := rest[1:]
			if j >= 0 {
				val = rest[1 : j+1]
			}
			if rest[0] == '.' {
				classes = append(classes, cssClass(val))
			} else {
				attrs += ` id="` + template.HTMLEscapeString(val) + `"`
			}
			rest = rest[len(val)+1:]
		case '[':
			j := strings.IndexByte(rest, ']')
			if j < 0 {
				rest = ""
				break
			}
			k, v, _ := strings.Cut(rest[1:j], "=")
			attrs += " " + cssClass(k) + `="` + template.HTMLEscapeString(strings.Trim(v, `"'`)) + `"`
			rest = rest[j+1:]
		default:
			rest = ""
		}
	}
	if len(classes) > 0 {
		attrs = ` class="` + strings.Join(classes, " ") + `"` + attrs
	}
	return "<" + tag + attrs + ">" + inner + "</" + tag + ">"
}

// renderLayout puts the page into layout/<st.layout>.liquid.
func (st *state) renderLayout(content string) string {
	if st.layout == "" || st.layout == "none" {
		return content
	}
	path := "layout/" + st.layout + ".liquid"
	out, err := st.renderFile(path, map[string]any{"content_for_layout": html(content), "content_for_header": html(st.header())})
	if err != nil {
		out += st.errorHTML(path, err)
	}
	return st.withBodyEmbeds(out)
}

// header is content_for_header: what the platform needs on every page.
func (st *state) header() string {
	cfg, _ := json.Marshal(map[string]any{"shop": st.sc.Handle, "locale": st.lang, "currency": st.sc.Currency,
		"theme": map[string]any{"id": st.c.id, "name": st.c.name, "role": st.role}, "routes": map[string]string{"cart_add_url": "/cart/add",
			"cart_change_url": "/cart/change", "cart_update_url": "/cart/update", "cart_url": "/cart", "predictive_search_url": "/search/suggest"},
		"design_mode": st.design, "page_type": st.pageType})
	var b strings.Builder
	b.WriteString(`<meta name="generator" content="Sooquna">`)
	if st.role != "main" || st.sc.StorefrontMode() != tenancy.StorefrontOpen {
		b.WriteString(`<meta name="robots" content="noindex,nofollow">`)
	}
	b.WriteString(`<script>window.Sooquna=` + safeJSON(cfg) + `;</script>`)
	b.WriteString(st.alternates(st.origin()))
	if st.pageType == "index" {
		b.WriteString(st.verificationTags())
	}
	b.WriteString(st.analyticsTags())
	if !st.design {
		b.WriteString(st.loyaltyHead)
	}
	b.WriteString(st.languageSuggestion())
	b.WriteString(st.embeds("head"))
	if st.design {
		b.WriteString(st.designBridge())
	}
	return b.String()
}

// safeJSON makes JSON safe inside <script> (no "</script>" breakouts).
func safeJSON(b []byte) string {
	return strings.NewReplacer("<", `<`, ">", `>`, "&", `&`, " ", ` `, " ", ` `).Replace(string(b))
}

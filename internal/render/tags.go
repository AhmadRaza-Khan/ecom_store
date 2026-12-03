package render

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/osteele/liquid"
	"github.com/osteele/liquid/render"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// splitArgs splits on top-level commas (not inside quotes).
func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	depth := 0
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '(' || r == '[':
			depth++
		case r == ')' || r == ']':
			depth--
		case r == ',' && depth == 0:
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	if t := strings.TrimSpace(cur.String()); t != "" {
		out = append(out, t)
	}
	return out
}

var keyArgRe = regexp.MustCompile(`^([A-Za-z_][\w.-]*)\s*:\s*(.+)$`)

// evalParams evaluates "key: expr" arguments.
func evalParams(ctx render.Context, parts []string) (map[string]any, []string, error) {
	params := map[string]any{}
	var positional []string
	for _, p := range parts {
		if m := keyArgRe.FindStringSubmatch(p); m != nil {
			v, err := ctx.EvaluateString(m[2])
			if err != nil {
				return nil, nil, err
			}
			params[m[1]] = v
			continue
		}
		positional = append(positional, p)
	}
	return params, positional, nil
}

var quotedRe = regexp.MustCompile(`^\s*(?:'([^']*)'|"([^"]*)")\s*,?\s*(.*)$`)

func quoted(s string) (name, rest string, ok bool) {
	m := quotedRe.FindStringSubmatch(s)
	if m == nil {
		return "", s, false
	}
	return m[1] + m[2], m[3], true
}

func stateFrom(ctx render.Context) (*state, error) {
	st := stateOf(ctx.Bindings())
	if st == nil {
		return nil, fmt.Errorf("this tag only works in a storefront render")
	}
	return st, nil
}

var renderWithRe = regexp.MustCompile(`^(with|for)\s+(.+?)(?:\s+as\s+(\w+))?\s*(?:,\s*(.*))?$`)

func addTags(e *liquid.Engine) {
	// {% render 'snippet', key: value %} | with x as y | for list as item
	// Isolated scope: the snippet sees globals and its parameters only.
	registerTag(e, "render", func(ctx render.Context) (string, error) {
		st, err := stateFrom(ctx)
		if err != nil {
			return "", err
		}
		name, rest, ok := quoted(ctx.TagArgs())
		if !ok || !snippetName.MatchString(name) {
			return "", ctx.Errorf("render needs a snippet name in quotes")
		}
		path := "snippets/" + name + ".liquid"
		var mode, alias string
		var subject any
		if m := renderWithRe.FindStringSubmatch(rest); m != nil {
			mode = m[1]
			if subject, err = ctx.EvaluateString(m[2]); err != nil {
				return "", err
			}
			alias, rest = m[3], m[4]
			if alias == "" {
				alias = name
			}
		}
		params, _, err := evalParams(ctx, splitArgs(rest))
		if err != nil {
			return "", err
		}
		if mode == "for" {
			items, _ := unsafe(subject).([]any)
			var b strings.Builder
			for i, it := range items {
				p := map[string]any{}
				for k, v := range params {
					p[k] = v
				}
				p[alias] = it
				p["forloop"] = map[string]any{"index": i + 1, "index0": i, "first": i == 0, "last": i == len(items)-1, "length": len(items),
					"rindex": len(items) - i, "rindex0": len(items) - i - 1}
				out, err := st.renderFile(path, p)
				if err != nil {
					return b.String() + st.errorHTML(path, err), nil
				}
				b.WriteString(out)
			}
			return b.String(), nil
		}
		if mode == "with" {
			params[alias] = subject
		}
		out, err := st.renderFile(path, params)
		if err != nil {
			return out + st.errorHTML(path, err), nil
		}
		return out, nil
	})

	// {% section 'name' %}: a static section (settings from its defaults or
	// the theme's settings_data "sections" entry).
	registerTag(e, "section", func(ctx render.Context) (string, error) {
		st, err := stateFrom(ctx)
		if err != nil {
			return "", err
		}
		name, _, ok := quoted(ctx.TagArgs())
		if !ok || !snippetName.MatchString(name) {
			return "", ctx.Errorf("section needs a section name in quotes")
		}
		return st.renderSection(name, themepkg.SectionData{Type: name}, ""), nil
	})

	// {% sections 'header-group' %}
	registerTag(e, "sections", func(ctx render.Context) (string, error) {
		st, err := stateFrom(ctx)
		if err != nil {
			return "", err
		}
		name, _, ok := quoted(ctx.TagArgs())
		if !ok || !snippetName.MatchString(name) {
			return "", ctx.Errorf("sections needs a group name in quotes")
		}
		return st.renderGroup(name), nil
	})

	// {% content_for 'blocks' %} renders the current section's (or block's)
	// theme blocks; {% content_for 'block', type: 'x', id: 'y' %} a static one.
	registerTag(e, "content_for", func(ctx render.Context) (string, error) {
		st, err := stateFrom(ctx)
		if err != nil {
			return "", err
		}
		kind, rest, ok := quoted(ctx.TagArgs())
		if !ok || len(st.stack) == 0 {
			return "", nil
		}
		parent := st.stack[len(st.stack)-1]
		section := st.stack[0]
		switch kind {
		case "blocks":
			// closest.product: … hands an object to every block below.
			params, _, err := evalParams(ctx, splitArgs(rest))
			if err != nil {
				return "", err
			}
			saved := st.closest
			for k, v := range params {
				if name, ok := strings.CutPrefix(k, "closest."); ok {
					c := map[string]any{}
					for ck, cv := range st.closest {
						c[ck] = cv
					}
					c[name] = v
					st.closest = c
				}
			}
			defer func() { st.closest = saved }()
			blocks, _ := parent.Get("blocks").([]any)
			var b strings.Builder
			for _, bl := range blocks {
				bo := bl.(*Obj)
				if tb, _ := bo.fields["__theme_block"].(bool); !tb {
					if appOf(bo.Str("type")) != "" {
						b.WriteString(st.appPlaceholder(bo))
					}
					continue
				}
				b.WriteString(st.renderBlock(bo, section))
			}
			return b.String(), nil
		case "block":
			params, _, err := evalParams(ctx, splitArgs(rest))
			if err != nil {
				return "", err
			}
			typ, id := str(params["type"]), str(params["id"])
			if typ == "" || id == "" || !snippetName.MatchString(typ) {
				return "", ctx.Errorf("content_for 'block' needs type and id")
			}
			static, _ := parent.fields["__static"].(map[string]themepkg.BlockData)
			bd, ok := static[id]
			if !ok {
				bd = themepkg.BlockData{Type: typ}
			}
			bd.Type = typ
			if !st.blockAllowed(nil, typ) {
				return "", nil
			}
			var schema *themepkg.Schema
			if parent.kind == "section" {
				schema = nil
			}
			bo := st.blockObj(schema, id, bd, section)
			for k, v := range params {
				if k != "type" && k != "id" {
					bo.Set(k, v)
				}
			}
			return st.renderBlock(bo, section), nil
		}
		return "", ctx.Errorf("content_for supports 'blocks' and 'block'")
	})

	// {% form 'product', product, class: 'x' %}…{% endform %}
	// capture: as the standard tag, and remember the text as this render's
	// own output (see __captured).
	registerBlock(e, "__capture", func(ctx render.Context) (string, error) {
		name := strings.TrimSpace(ctx.TagArgs())
		s, err := ctx.InnerString()
		if err != nil {
			return "", err
		}
		ctx.Set(name, s)
		if st, ok := ctx.Get("__state").(*state); ok && st != nil {
			if st.captured == nil {
				st.captured = map[string]bool{}
			}
			st.captured[s] = true
		}
		return "", nil
	})
	registerBlock(e, "form", func(ctx render.Context) (string, error) {
		args := splitArgs(ctx.TagArgs())
		if len(args) == 0 {
			return "", ctx.Errorf("form needs a type")
		}
		typ, _, ok := quoted(args[0])
		if !ok {
			return "", ctx.Errorf("form needs a type in quotes")
		}
		params, positional, err := evalParams(ctx, args[1:])
		if err != nil {
			return "", err
		}
		action, ok := formActions[typ]
		var subject any
		if len(positional) > 0 {
			subject, _ = ctx.EvaluateString(positional[0])
		}
		if typ == "new_comment" {
			if a, isObj := unsafe(subject).(*Obj); isObj && a.Str("comment_post_url") != "" {
				action, ok = a.Str("comment_post_url"), true
			}
		}
		if !ok {
			return "", ctx.Errorf("unknown form type %q", typ)
		}
		id := str(params["id"])
		if id == "" {
			id = "form-" + typ
			if o, ok := unsafe(subject).(*Obj); ok {
				id += "-" + o.Str("id")
			}
		}
		st := stateOf(ctx.Bindings())
		posted := st != nil && st.query("form_type") == typ
		var formErrors any
		if posted && (st.query("contact_error") != "" || st.query("comment_error") != "") {
			msg := st.translate("general.form.error", "Check your details and try again.")
			if st.query("comment_error") == "rate" {
				msg = st.translate("general.form.too_many", "Too many attempts. Try again in a minute.")
			}
			formErrors = map[string]any{"messages": map[string]any{"form": msg}, "form": msg, "size": 1}
		}
		ctx.Set("form", newObj("form", "", map[string]any{"id": id, "errors": formErrors, "posted_successfully?": posted && st.query("contact_posted") == "true",
			"moderated?": st.query("comment_status") == "pending", "email": "", "body": "", "name": "", "author": ""}))
		inner, err := ctx.InnerString()
		if err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString(`<form method="post" action="` + action + `" id="` + esc(id) + `" accept-charset="UTF-8"`)
		if typ == "product" {
			b.WriteString(` enctype="multipart/form-data"`)
		}
		for k, v := range params {
			if k == "id" || k == "return_to" {
				continue
			}
			if !attrName.MatchString(k) {
				continue
			}
			b.WriteString(` ` + k + `="` + esc(str(v)) + `"`)
		}
		b.WriteString(`><input type="hidden" name="form_type" value="` + esc(typ) + `"><input type="hidden" name="utf8" value="✓">`)
		if rt := str(params["return_to"]); rt != "" {
			b.WriteString(`<input type="hidden" name="return_to" value="` + esc(safeHref(rt)) + `">`)
		}
		b.WriteString(inner)
		b.WriteString(`</form>`)
		return b.String(), nil
	})

	// {% paginate collection.products by 12 %}…{% endpaginate %}
	registerBlock(e, "paginate", func(ctx render.Context) (string, error) {
		st, err := stateFrom(ctx)
		if err != nil {
			return "", err
		}
		m := paginateRe.FindStringSubmatch(ctx.TagArgs())
		if m == nil {
			return "", ctx.Errorf("use {%% paginate list by size %%}")
		}
		base, err := ctx.EvaluateString(m[1])
		if err != nil {
			return "", err
		}
		sizeV, err := ctx.EvaluateString(m[3])
		if err != nil {
			return "", err
		}
		size := int(toInt(sizeV))
		size = max(1, min(size, 250))
		page, _ := strconv.Atoi(st.query("page"))
		page = max(page, 1)
		total := 0
		if o, ok := unsafe(base).(*Obj); ok && o.page != nil {
			var items []any
			items, total = o.page(m[2], (page-1)*size, size)
			o.fields[m[2]] = items
		}
		ctx.Set("paginate", st.paginateObj(page, size, total))
		return ctx.InnerString()
	})

	// {% style %}: section-scoped CSS that stays live in the editor.
	registerBlock(e, "style", func(ctx render.Context) (string, error) {
		inner, err := ctx.InnerString()
		return `<style data-sooquna>` + strings.ReplaceAll(inner, "</style", `<\/style`) + `</style>`, err
	})
	// {% stylesheet %} / {% javascript %}: once per page, whatever renders them.
	once := func(open, close string) func(ctx render.Context) (string, error) {
		return func(ctx render.Context) (string, error) {
			st := stateOf(ctx.Bindings())
			inner, err := ctx.InnerString()
			if err != nil || st == nil {
				return "", err
			}
			key := open + ctx.SourceFile() + strconv.Itoa(len(inner))
			if st.styles[key] {
				return "", nil
			}
			st.styles[key] = true
			return open + strings.ReplaceAll(inner, "</", `<\/`) + close, nil
		}
	}
	registerBlock(e, "stylesheet", once("<style>", "</style>"))
	registerBlock(e, "javascript", once(`<script>`, "</script>"))

	// {% layout none %} / {% layout 'alternate' %}
	registerTag(e, "layout", func(ctx render.Context) (string, error) {
		st, err := stateFrom(ctx)
		if err != nil {
			return "", err
		}
		arg := strings.TrimSpace(ctx.TagArgs())
		if arg == "none" {
			st.layout = ""
			return "", nil
		}
		if name, _, ok := quoted(arg); ok && snippetName.MatchString(name) {
			st.layout = name
		}
		return "", nil
	})

	counter := func(delta int) func(ctx render.Context) (string, error) {
		return func(ctx render.Context) (string, error) {
			st, err := stateFrom(ctx)
			if err != nil {
				return "", err
			}
			name := strings.TrimSpace(ctx.TagArgs())
			v := st.counters[name]
			if delta < 0 {
				v--
				st.counters[name] = v
				return strconv.Itoa(v), nil
			}
			st.counters[name] = v + 1
			return strconv.Itoa(v), nil
		}
	}
	registerTag(e, "increment", counter(1))
	registerTag(e, "decrement", counter(-1))
}

var (
	snippetName = regexp.MustCompile(`^[a-z0-9_-]{1,100}$`)
	attrName    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)
	paginateRe  = regexp.MustCompile(`^\s*(.+)\.(\w+)\s+by\s+(.+?)\s*(?:window_size:\s*\d+)?\s*$`)
)

var formActions = map[string]string{
	"product": "/cart/add", "cart": "/cart", "contact": "/contact", "customer": "/contact#contact_form", "newsletter": "/contact#newsletter",
	"customer_login": "/account/login", "create_customer": "/account", "recover_customer_password": "/account/recover",
	"reset_customer_password": "/account/reset", "activate_customer_password": "/account/activate", "customer_address": "/account/addresses",
	"localization": "/localization", "guest_login": "/account/login", "storefront_password": "/password", "currency": "/cart/update",
}

// renderBlock renders a theme block file.
func (st *state) renderBlock(b *Obj, section *Obj) string {
	if app := appOf(b.Str("type")); app != "" && st.appAssets == "" {
		return st.inApp(app, func() string { return st.renderBlock(b, section) })
	}
	path := "blocks/" + b.Str("type") + ".liquid"
	st.stack = append(st.stack, b)
	defer func() { st.stack = st.stack[:len(st.stack)-1] }()
	out, err := st.renderFile(path, map[string]any{"block": b, "section": section, "closest": st.closest})
	if err != nil {
		return out + st.errorHTML(path, err)
	}
	return out
}

func (st *state) pageURL(page int) string {
	u := *st.req.URL
	q := u.Query()
	if page <= 1 {
		q.Del("page")
	} else {
		q.Set("page", strconv.Itoa(page))
	}
	u.RawQuery = q.Encode()
	if u.RawQuery == "" {
		return u.Path
	}
	return u.Path + "?" + u.RawQuery
}

func (st *state) paginateObj(page, size, total int) *Obj {
	pages := int(math.Ceil(float64(total) / float64(size)))
	p := newObj("paginate", "", map[string]any{"current_page": page, "current_offset": (page - 1) * size, "items": total, "page_size": size,
		"pages": pages, "page_param": "page"})
	if page > 1 {
		p.Set("previous", map[string]any{"title": "« Previous", "url": st.pageURL(page - 1), "is_link": true})
	}
	if page < pages {
		p.Set("next", map[string]any{"title": "Next »", "url": st.pageURL(page + 1), "is_link": true})
	}
	var parts []any
	for i := 1; i <= pages; i++ {
		if pages > 7 && i != 1 && i != pages && (i < page-2 || i > page+2) {
			if len(parts) > 0 && parts[len(parts)-1].(map[string]any)["title"] != "…" {
				parts = append(parts, map[string]any{"title": "…", "is_link": false})
			}
			continue
		}
		parts = append(parts, map[string]any{"title": strconv.Itoa(i), "url": st.pageURL(i), "is_link": i != page})
	}
	p.Set("parts", nonNil(parts))
	return p
}

// resolveURL turns a url setting into an href (internal targets, custom
// pages by reference; javascript: and the like are dropped).
func (st *state) resolveURL(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return ""
	case strings.HasPrefix(s, "custom:"):
		name := strings.TrimPrefix(s, "custom:")
		if st.c.has("custom_pages/" + name + ".liquid") {
			return "/custom/" + name
		}
		return "#"
	case strings.HasPrefix(s, "/") || strings.HasPrefix(s, "#"):
		return s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "mailto" && u.Scheme != "tel") {
		return "#"
	}
	return s
}

var _ sync.Mutex

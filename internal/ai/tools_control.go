package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

func init() {
	register(&tool{kind: controlTool, def: def("validate_changeset",
		"Check everything changed so far against the rules (theme checks, CSS and copy rules, contrast, content lengths, languages, claims). Fix every error it lists.",
		obj(map[string]any{})),
		run: validateTool})
	register(&tool{kind: controlTool, theme: true, def: def("render_preview",
		"Render a template with the draft in English and Arabic to check it shows without errors. Returns the preview link.",
		obj(map[string]any{"template": str("Template to render (default templates/index.json)")})),
		run: renderPreview})
	register(&tool{kind: controlTool, def: def("ask_merchant",
		"Ask the merchant one short clarifying question and stop until they answer. Only when the answer changes the result.",
		obj(map[string]any{"question": str("The question, in the merchant's language")}, "question")),
		run: func(tc *toolCtx, raw json.RawMessage) (any, error) {
			in, err := decode[struct {
				Question string `json:"question"`
			}](raw)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(in.Question) == "" {
				return nil, badInput("Ask a question.")
			}
			tc.asked = truncate(in.Question, 1000)
			return "Asked. Stop here; the merchant's answer comes as the next message.", nil
		}})
	register(&tool{kind: controlTool, def: def("finish",
		"End the job with a short summary for the merchant of what changed (plain words, their language). Validate first if you changed anything.",
		obj(map[string]any{"summary": str("What changed, for the merchant")}, "summary")),
		run: func(tc *toolCtx, raw json.RawMessage) (any, error) {
			in, err := decode[struct {
				Summary string `json:"summary"`
			}](raw)
			if err != nil {
				return nil, err
			}
			tc.finished = truncate(in.Summary, 4000)
			return "Done.", nil
		}})
	register(&tool{kind: readTool, def: def("run_seo_audit",
		"Store-wide SEO check: missing or badly sized meta titles and descriptions, duplicates, thin descriptions, images without alt text, oversized images, missing Arabic versions, the home page's meta. Returns a ranked list of problems with the items affected.",
		obj(map[string]any{})),
		run: func(tc *toolCtx, _ json.RawMessage) (any, error) { return tc.s.seoAudit(tc.ctx, tc.profile) }})
}

func validateTool(tc *toolCtx, _ json.RawMessage) (any, error) {
	var c Changeset
	if err := tc.s.inStore(tc.ctx, func(tx db.TenantTx) error {
		var err error
		c, err = loadChangeset(tc.ctx, tx, tc.csID, false)
		return err
	}); err != nil {
		return nil, err
	}
	issues := tc.s.validateChangeset(tc.ctx, c)
	tc.lastValidationFailed = len(validate.Errors(issues)) > 0
	return issuesText(issues), nil
}

// validateChangeset runs every check on a changeset (before preview and
// again before apply; brief section 6). Only errors are returned when
// called from Apply; the model also sees warnings.
func (s *Service) validateChangeset(ctx context.Context, c Changeset) []validate.Issue {
	var out []validate.Issue
	var themePaths []string
	for _, it := range c.Items {
		if it.Kind == "theme_file" {
			themePaths = append(themePaths, it.Path)
		}
	}
	if c.ThemeID != nil && (len(themePaths) > 0 || hasKind(c.Items, "new_file")) {
		var files themepkg.Files
		err := s.inStore(ctx, func(tx db.TenantTx) error {
			snap, err := s.Themes.LoadSnapshot(ctx, tx, *c.ThemeID)
			if err != nil {
				return err
			}
			files = snap.Files
			draft, _, err := s.Themes.DraftFiles(ctx, tx, *c.ThemeID)
			for p, b := range draft {
				files[p] = b
			}
			return err
		})
		if err != nil {
			return []validate.Issue{{Code: "internal", Severity: validate.Error, Message: "The theme couldn't be read for checking."}}
		}
		out = append(out, validate.ThemeFiles(files, themePaths)...)
		if raw, ok := files["config/settings_data.json"]; ok && contains(themePaths, "config/settings_data.json") {
			out = append(out, validate.SchemeContrast(effectiveSettings(files["config/settings_schema.json"], raw))...)
		}
		locales := validate.Locales{"en": {}, "ar": {}}
		for p, b := range files {
			var m map[string]any
			switch {
			case strings.HasPrefix(p, "locales/") && strings.HasSuffix(p, ".default.json"):
				if json.Unmarshal(b, &m) == nil {
					locales["en"] = validate.Flatten(m)
				}
			case p == "locales/ar.json":
				if json.Unmarshal(b, &m) == nil {
					locales["ar"] = validate.Flatten(m)
				}
			}
		}
		for _, it := range c.Items {
			if it.Kind != "new_file" {
				continue
			}
			src := string(files[it.Path])
			if src == "" {
				_ = json.Unmarshal(it.After, &src)
			}
			out = append(out, validate.Section(it.Path, src, locales)...)
		}
	}
	// Content values, again (they were checked when written; facts and
	// duplicates may have changed since).
	p, err := s.profile(ctx)
	if err != nil {
		return append(out, validate.Issue{Code: "internal", Severity: validate.Error, Message: "The store's settings couldn't be read."})
	}
	metas := map[string]map[string]string{"seo_title": {}, "seo_description": {}}
	for _, it := range c.Items {
		if it.Kind != "content" || !it.Accepted {
			continue
		}
		var before, after string
		_ = json.Unmarshal(it.Before, &before)
		_ = json.Unmarshal(it.After, &after)
		t := *it.Target
		loc := langOf(p.PrimaryLocale)
		if t.Locale != "" {
			loc = "ar"
		}
		field := t.Field
		switch t.Resource {
		case "theme_locale", "theme_strings":
			out = append(out, validate.Language(validate.Value{Field: "title", Locale: loc, Text: after, Ref: t.Ref()})...)
			continue
		case "shop":
			field = map[string]string{"home_title": "seo_title", "home_description": "seo_description"}[field]
		}
		_, is := validate.Field(validate.Value{Field: field, Locale: loc, Text: after, Ref: t.Ref()}, s.Config.Content, p.facts(before))
		out = append(out, is...)
		if m, ok := metas[field]; ok && t.Locale == "" {
			m[t.Ref()] = after
		}
	}
	out = append(out, validate.Duplicates("meta title", metas["seo_title"])...)
	out = append(out, validate.Duplicates("meta description", metas["seo_description"])...)
	return out
}

func hasKind(items []Item, kind string) bool {
	for _, it := range items {
		if it.Kind == kind {
			return true
		}
	}
	return false
}

var previewClient = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func renderPreview(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template string `json:"template"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if in.Template == "" {
		in.Template = "templates/index.json"
	}
	st, err := tc.s.Themes.State(tc.ctx, *tc.themeID, in.Template)
	if err != nil {
		return nil, err
	}
	base := ""
	if tc.s.StorefrontURL != nil {
		base = tc.s.StorefrontURL(current(tc.ctx).Handle)
	}
	if base == "" {
		return map[string]any{"rendered": false, "note": "No storefront address is configured here; the merchant checks the preview."}, nil
	}
	path := tc.s.previewPath(tc, in.Template)
	results := map[string]any{}
	ok := true
	for _, lang := range []string{"en", "ar"} {
		if lang == "ar" && !contains(tc.profile.Languages, "ar") {
			continue
		}
		p := path
		if lang != langOf(tc.profile.PrimaryLocale) {
			p = "/" + lang + path
		}
		u := strings.TrimRight(base, "/") + p
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "design_token=" + url.QueryEscape(st.DesignToken)
		res := checkRender(tc.ctx, u)
		results[lang] = res
		if res["ok"] != true {
			ok = false
		}
	}
	if !ok {
		tc.lastValidationFailed = true
	}
	return map[string]any{"rendered": ok, "pages": results, "preview": strings.TrimRight(base, "/") + path}, nil
}

func checkRender(ctx context.Context, u string) map[string]any {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return map[string]any{"ok": false, "error": "bad preview address"}
	}
	resp, err := previewClient.Do(req)
	if err != nil {
		return map[string]any{"ok": true, "note": "The storefront couldn't be reached from here; the merchant checks the preview."}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	html := string(body)
	switch {
	case resp.StatusCode >= 500:
		return map[string]any{"ok": false, "error": fmt.Sprintf("The page failed to render (HTTP %d).", resp.StatusCode)}
	case strings.Contains(html, "Liquid error") || strings.Contains(html, "Liquid syntax error"):
		i := strings.Index(html, "Liquid")
		return map[string]any{"ok": false, "error": "The page shows a Liquid error: " + truncate(stripHTML(html[i:min(len(html), i+300)]), 200)}
	}
	return map[string]any{"ok": true, "status": resp.StatusCode}
}

func stripHTML(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// previewPath is a storefront path that uses a template.
func (s *Service) previewPath(tc *toolCtx, tpl string) string {
	name := strings.TrimSuffix(strings.TrimPrefix(tpl, "templates/"), ".json")
	typ, suffix, _ := strings.Cut(name, ".")
	var handle string
	q := map[string]string{
		"product":    `SELECT handle FROM products WHERE deleted_at IS NULL AND status = 'active' ORDER BY updated_at DESC LIMIT 1`,
		"collection": `SELECT handle FROM collections ORDER BY updated_at DESC LIMIT 1`,
		"page":       `SELECT handle FROM pages WHERE deleted_at IS NULL ORDER BY updated_at DESC LIMIT 1`,
	}[typ]
	if q != "" {
		_ = s.inStore(tc.ctx, func(tx db.TenantTx) error { return tx.QueryRow(tc.ctx, q).Scan(&handle) })
	}
	p := map[string]string{"index": "/", "cart": "/cart", "search": "/search?q=a", "list-collections": "/collections",
		"blog": "/blogs/news", "404": "/this-page-does-not-exist"}[typ]
	switch typ {
	case "product":
		p = storelinks.ProductPath(handle)
	case "collection":
		p = storelinks.CollectionPath(handle)
		if handle == "" {
			p = "/collections/all"
		}
	case "page":
		p = storelinks.PagePath(handle)
	}
	if p == "" {
		p = "/"
	}
	if suffix != "" {
		sep := "?"
		if strings.Contains(p, "?") {
			sep = "&"
		}
		p += sep + "view=" + url.QueryEscape(suffix)
	}
	return p
}

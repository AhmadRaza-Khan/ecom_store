package ai

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Read tools: free to call, never change anything. Merchant text comes back
// wrapped as data.

func init() {
	register(&tool{kind: readTool, def: def("get_store_profile",
		"The store's name, languages, currency, payment methods, delivery methods and whether free shipping is offered. Read this before writing about payment or delivery.",
		obj(map[string]any{})),
		run: func(tc *toolCtx, _ json.RawMessage) (any, error) { return tc.profile, nil }})

	register(&tool{kind: readTool, theme: true, def: def("get_theme_contract",
		"Without section_type: the theme summary again. With section_type: that section type's full schema (settings with defaults and options, blocks, presets).",
		obj(map[string]any{"section_type": str("A section type, e.g. image-banner")})),
		run: getThemeContract})

	register(&tool{kind: readTool, theme: true, def: def("list_template_sections",
		"The sections on a template or section group as they are now in the draft: ids in order, type, settings, blocks, hidden or not.",
		obj(map[string]any{"template": str("templates/index.json, templates/product.json, sections/header-group.json, …")}, "template")),
		run: listTemplateSections})

	register(&tool{kind: readTool, theme: true, def: def("read_theme_file",
		"Read a theme file: templates/*.json, sections/*.json, sections/*.liquid, blocks/*.liquid, snippets/*.liquid, config/settings_schema.json, config/settings_data.json, locales/*.json.",
		obj(map[string]any{"path": str("Theme file path")}, "path")),
		run: readThemeFile})

	register(&tool{kind: readTool, theme: true, def: def("get_locale_strings",
		"The theme's storefront strings in the default language and in Arabic, as dotted keys. Filter with prefix (e.g. products.product).",
		obj(map[string]any{"prefix": str("Key prefix to filter by")})),
		run: getLocaleStrings})

	missing := enum("Only items missing this", "description", "seo_title", "seo_description", "arabic_description", "arabic_title", "alt_text", "any_seo")
	register(&tool{kind: readTool, def: def("list_products",
		"Products, 50 per page: id, title, handle, status and which content fields are missing. Filter by text or by a missing field.",
		obj(map[string]any{"query": str("Words in the title"), "missing": missing, "status": enum("Product status", "active", "draft", "archived"),
			"page": integer("Page number, from 1")})),
		run: listProducts})

	register(&tool{kind: readTool, def: def("get_product",
		"One product: title, description, SEO fields, handle, type, vendor, tags, options, images (id, alt, url) and its Arabic translation.",
		obj(map[string]any{"id": str("Product id")}, "id")),
		run: getProduct})

	register(&tool{kind: readTool, def: def("list_collections",
		"Collections, 50 per page: id, title, handle, product count and missing fields.",
		obj(map[string]any{"query": str("Words in the title"), "missing": enum("Only items missing this", "description", "seo_title", "seo_description", "arabic_description", "any_seo"),
			"page": integer("Page number, from 1")})),
		run: listCollections})

	register(&tool{kind: readTool, def: def("get_collection",
		"One collection: title, description, SEO fields, handle and its Arabic translation.",
		obj(map[string]any{"id": str("Collection id")}, "id")),
		run: getCollection})

	register(&tool{kind: readTool, def: def("list_pages",
		"The store's pages (About, FAQ, Contact…): id, title, handle, visible.",
		obj(map[string]any{"query": str("Words in the title")})),
		run: listPages})

	register(&tool{kind: readTool, def: def("get_page",
		"One page: title, content, SEO fields, handle and its Arabic translation.",
		obj(map[string]any{"id": str("Page id")}, "id")),
		run: getPage})

	register(&tool{kind: readTool, def: def("analyze_image",
		"Look at a product image (you see it with the result): use it for alt text, to read product attributes, or to judge whether it fits the store.",
		obj(map[string]any{"product_id": str("Product id"), "media_id": str("Image id from get_product")}, "product_id", "media_id")),
		run: analyzeImage})
}

func def(name, desc string, schema map[string]any) llmTool {
	return llmTool{Name: name, Description: desc, Schema: schema}
}

func getThemeContract(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		SectionType string `json:"section_type"`
	}](raw)
	if err != nil {
		return nil, err
	}
	summary, st, err := tc.s.contract(tc.ctx, *tc.themeID)
	if err != nil {
		return nil, err
	}
	if in.SectionType == "" {
		return summary, nil
	}
	if sch := st.Sections[in.SectionType]; sch != nil {
		return sch, nil
	}
	if sch := st.Blocks[in.SectionType]; sch != nil {
		return sch, nil
	}
	return nil, badInput("There is no section type %q in this theme.", in.SectionType)
}

func editorPath(p string) bool { return themepkg.IsEditorFile(p) }

func listTemplateSections(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template string `json:"template"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if !editorPath(in.Template) || in.Template == "config/settings_data.json" {
		return nil, badInput("Use a JSON template (templates/….json) or section group (sections/…-group.json).")
	}
	docs, _, err := tc.s.draftDocs(tc.ctx, *tc.themeID, []string{in.Template})
	if err != nil {
		return nil, err
	}
	raw2, ok := docs[in.Template]
	if !ok {
		return nil, badInput("%s doesn't exist or isn't a JSON template. Templates: see the theme summary.", in.Template)
	}
	return asData("template "+in.Template, json.RawMessage(raw2)), nil
}

var readable = []string{"templates/", "sections/", "blocks/", "snippets/", "config/settings_schema.json", "config/settings_data.json", "locales/"}

func readThemeFile(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Path string `json:"path"`
	}](raw)
	if err != nil {
		return nil, err
	}
	ok := themepkg.ValidPath(in.Path) && !strings.Contains(in.Path, "..")
	if ok {
		ok = false
		for _, p := range readable {
			if strings.HasPrefix(in.Path, p) {
				ok = true
			}
		}
	}
	if !ok || themepkg.IsBinary(in.Path) {
		return nil, badInput("You can't read %q. Allowed: templates, sections, blocks, snippets, config and locale files.", in.Path)
	}
	if editorPath(in.Path) { // the draft's version
		docs, _, err := tc.s.draftDocs(tc.ctx, *tc.themeID, []string{in.Path})
		if err == nil {
			if b, ok := docs[in.Path]; ok {
				return asData("theme file "+in.Path, json.RawMessage(b)), nil
			}
		}
	}
	b, err := tc.s.Themes.ReadFile(tc.ctx, *tc.themeID, in.Path)
	if err != nil {
		return nil, err
	}
	if len(b) > 64<<10 {
		b = b[:64<<10]
	}
	return asData("theme file "+in.Path, string(b)), nil
}

func getLocaleStrings(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Prefix string `json:"prefix"`
	}](raw)
	if err != nil {
		return nil, err
	}
	locs, err := tc.s.themeLocales(tc)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for loc, m := range locs {
		out[loc] = map[string]string{}
		for k, v := range m {
			if strings.HasPrefix(k, in.Prefix) {
				out[loc][k] = v
			}
		}
		if len(out[loc]) > 300 {
			return nil, badInput("%d strings match; use a longer prefix.", len(out[loc]))
		}
	}
	return asData("theme strings", out), nil
}

// themeLocales is the theme's strings (en default + ar file, with the
// store's Arabic overrides applied).
func (s *Service) themeLocales(tc *toolCtx) (validate.Locales, error) {
	out := validate.Locales{"en": {}, "ar": {}}
	if tc.themeID == nil {
		return out, nil
	}
	doc, _, err := s.defaultLocale(tc.ctx, tc.themeID.String())
	if err != nil {
		return nil, err
	}
	out["en"] = validate.Flatten(doc)
	if raw, err := s.Themes.ReadFile(tc.ctx, *tc.themeID, "locales/ar.json"); err == nil {
		var ar map[string]any
		if json.Unmarshal(raw, &ar) == nil {
			out["ar"] = validate.Flatten(ar)
		}
	}
	if rt, err := s.Localize.Get(tc.ctx, "theme_strings", tc.themeID.String(), "ar"); err == nil {
		for _, f := range rt.Fields {
			if f.Value != "" {
				out["ar"][f.Key] = f.Value
			}
		}
	}
	return out, nil
}

// ---------- products, collections, pages ----------

type contentRow struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Handle  string   `json:"handle"`
	Status  string   `json:"status,omitempty"`
	Missing []string `json:"missing"`
}

func page(n int) int {
	if n < 1 {
		return 0
	}
	return (n - 1) * 50
}

var missingSQL = map[string]string{
	"description":        `coalesce(btrim(regexp_replace(t.body_html, '<[^>]*>', '', 'g')), '') = ''`,
	"seo_title":          `t.seo_title = ''`,
	"seo_description":    `t.seo_description = ''`,
	"any_seo":            `(t.seo_title = '' OR t.seo_description = '')`,
	"arabic_description": `NOT EXISTS (SELECT 1 FROM translations tr WHERE tr.resource_type = $3 AND tr.resource_id = t.id::text AND tr.locale = 'ar' AND tr.key = 'body_html')`,
	"arabic_title":       `NOT EXISTS (SELECT 1 FROM translations tr WHERE tr.resource_type = $3 AND tr.resource_id = t.id::text AND tr.locale = 'ar' AND tr.key = 'title')`,
	"alt_text":           `EXISTS (SELECT 1 FROM product_media m WHERE m.store_id = t.store_id AND m.product_id = t.id AND m.kind = 'image' AND m.alt = '')`,
}

func (s *Service) listContent(tc *toolCtx, table, resource, query, missing, status string, pageNo int) (any, error) {
	where := []string{"true"}
	if table != "collections" {
		where = append(where, "t.deleted_at IS NULL")
	}
	if missing != "" {
		cond, ok := missingSQL[missing]
		if !ok || missing == "alt_text" && table != "products" {
			return nil, badInput("Unknown filter %q.", missing)
		}
		where = append(where, cond)
	}
	if status != "" && table == "products" {
		where = append(where, "t.status::text = $4")
	} else {
		where = append(where, "$4 = $4")
	}
	statusCol := `''`
	if table == "products" {
		statusCol = `t.status::text`
	}
	q := fmt.Sprintf(`SELECT t.id::text, t.title, t.handle, %s,
		coalesce(btrim(regexp_replace(t.body_html, '<[^>]*>', '', 'g')), '') = '', t.seo_title = '', t.seo_description = '',
		NOT EXISTS (SELECT 1 FROM translations tr WHERE tr.resource_type = $3 AND tr.resource_id = t.id::text AND tr.locale = 'ar' AND tr.key = 'body_html')
		FROM %s t WHERE %s AND ($1 = '' OR lower(t.title) LIKE '%%' || lower($1) || '%%')
		ORDER BY t.title LIMIT 50 OFFSET $2`, statusCol, table, strings.Join(where, " AND "))
	var out []contentRow
	err := s.inStore(tc.ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(tc.ctx, q, query, page(pageNo), resource, status)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (contentRow, error) {
			var c contentRow
			var noDesc, noTitle, noMeta, noAr bool
			if err := r.Scan(&c.ID, &c.Title, &c.Handle, &c.Status, &noDesc, &noTitle, &noMeta, &noAr); err != nil {
				return c, err
			}
			c.Missing = []string{}
			for _, m := range []struct {
				on   bool
				name string
			}{{noDesc, "description"}, {noTitle, "seo_title"}, {noMeta, "seo_description"}, {noAr && contains(tc.profile.Languages, "ar"), "arabic_description"}} {
				if m.on {
					c.Missing = append(c.Missing, m.name)
				}
			}
			return c, nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []contentRow{}
	}
	return asData(resource+" list", map[string]any{"items": out, "page": max(pageNo, 1), "more": len(out) == 50}), nil
}

type listInput struct {
	Query   string `json:"query"`
	Missing string `json:"missing"`
	Status  string `json:"status"`
	Page    int    `json:"page"`
}

func listProducts(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[listInput](raw)
	if err != nil {
		return nil, err
	}
	return tc.s.listContent(tc, "products", "product", in.Query, in.Missing, in.Status, in.Page)
}

func listCollections(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[listInput](raw)
	if err != nil {
		return nil, err
	}
	return tc.s.listContent(tc, "collections", "collection", in.Query, in.Missing, "", in.Page)
}

func idInput(raw json.RawMessage) (uuid.UUID, error) {
	in, err := decode[struct {
		ID string `json:"id"`
	}](raw)
	if err != nil {
		return uuid.Nil, err
	}
	id, err := uuid.Parse(in.ID)
	if err != nil {
		return uuid.Nil, badInput("%q isn't an id.", in.ID)
	}
	return id, nil
}

func (s *Service) arabic(tc *toolCtx, resource, id string) map[string]string {
	out := map[string]string{}
	if !contains(tc.profile.Languages, "ar") {
		return out
	}
	if rt, err := s.Localize.Get(tc.ctx, resource, id, "ar"); err == nil {
		for _, f := range rt.Fields {
			if f.Value != "" {
				out[f.Key] = f.Value
			}
		}
	}
	return out
}

func getProduct(tc *toolCtx, raw json.RawMessage) (any, error) {
	id, err := idInput(raw)
	if err != nil {
		return nil, err
	}
	p, err := tc.s.Catalog.Get(tc.ctx, id)
	if err != nil {
		return nil, err
	}
	var media []map[string]any
	for _, m := range p.Media {
		if m.Kind == "image" {
			media = append(media, map[string]any{"id": m.ID, "alt": m.Alt, "url": m.URL})
		}
	}
	var options []string
	for _, o := range p.Options {
		vals := make([]string, 0, len(o.Values))
		for _, v := range o.Values {
			vals = append(vals, v.Value)
		}
		options = append(options, o.Name+": "+strings.Join(vals, ", "))
	}
	return asData("product", map[string]any{"id": p.ID, "title": p.Title, "handle": p.Handle, "status": p.Status,
		"body_html": p.BodyHTML, "seo_title": p.SEOTitle, "seo_description": p.SEODescription, "product_type": p.ProductType,
		"vendor": p.Vendor, "tags": p.Tags, "options": options, "images": media, "arabic": tc.s.arabic(tc, "product", p.ID.String())}), nil
}

func getCollection(tc *toolCtx, raw json.RawMessage) (any, error) {
	id, err := idInput(raw)
	if err != nil {
		return nil, err
	}
	c, err := tc.s.Catalog.GetCollection(tc.ctx, id)
	if err != nil {
		return nil, err
	}
	return asData("collection", map[string]any{"id": c.ID, "title": c.Title, "handle": c.Handle, "body_html": c.BodyHTML,
		"seo_title": c.SEOTitle, "seo_description": c.SEODescription, "products_count": c.ProductsCount,
		"arabic": tc.s.arabic(tc, "collection", c.ID.String())}), nil
}

func listPages(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Query string `json:"query"`
	}](raw)
	if err != nil {
		return nil, err
	}
	list, err := tc.s.Content.Pages(tc.ctx, content.PageFilter{Query: in.Query, Limit: 50})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list.Data))
	for _, p := range list.Data {
		out = append(out, map[string]any{"id": p.ID, "title": p.Title, "handle": p.Handle, "visible": p.Visible,
			"missing_seo": p.SEOTitle == "" || p.SEODescription == ""})
	}
	return asData("pages", out), nil
}

func getPage(tc *toolCtx, raw json.RawMessage) (any, error) {
	id, err := idInput(raw)
	if err != nil {
		return nil, err
	}
	p, err := tc.s.Content.Page(tc.ctx, id)
	if err != nil {
		return nil, err
	}
	return asData("page", map[string]any{"id": p.ID, "title": p.Title, "handle": p.Handle, "body_html": p.BodyHTML,
		"seo_title": p.SEOTitle, "seo_description": p.SEODescription, "arabic": tc.s.arabic(tc, "page", p.ID.String())}), nil
}

func analyzeImage(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		ProductID string `json:"product_id"`
		MediaID   string `json:"media_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	pid, err1 := uuid.Parse(in.ProductID)
	mid, err2 := uuid.Parse(in.MediaID)
	if err1 != nil || err2 != nil {
		return nil, badInput("Give the product id and the image id from get_product.")
	}
	p, err := tc.s.Catalog.Get(tc.ctx, pid)
	if err != nil {
		return nil, err
	}
	for _, m := range p.Media {
		if m.ID == mid && m.Kind == "image" {
			if m.URL == "" || m.Status != "" && m.Status != "ready" {
				return nil, badInput("That image is still processing; try another one.")
			}
			tc.images = append(tc.images, imageRef{URL: m.URL, Note: "Image of " + p.Title})
			return asData("image", map[string]any{"product": p.Title, "current_alt": m.Alt, "position": m.Position,
				"note": "The image is attached below."}), nil
		}
	}
	return nil, badInput("That product has no image with id %s.", in.MediaID)
}

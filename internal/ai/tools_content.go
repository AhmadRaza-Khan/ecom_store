package ai

import (
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Content write tools: values are checked (length, language, claims the
// store can't back, HTML) and held in the changeset with the value they
// replace; nothing is written to the object until the merchant applies.

type fieldsInput struct {
	Title          *string `json:"title"`
	BodyHTML       *string `json:"body_html"`
	SEOTitle       *string `json:"seo_title"`
	SEODescription *string `json:"seo_description"`
	Handle         *string `json:"handle"`
}

func (f fieldsInput) values() map[string]string {
	out := map[string]string{}
	for k, v := range map[string]*string{"title": f.Title, "body_html": f.BodyHTML, "seo_title": f.SEOTitle, "seo_description": f.SEODescription, "handle": f.Handle} {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

func fieldsSchema(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc, "additionalProperties": false, "properties": map[string]any{
		"title": str("Title"), "body_html": str("Description as simple HTML (<p>, <ul>, <strong>)"),
		"seo_title": str("Meta title, 30-60 characters"), "seo_description": str("Meta description, 70-160 characters"),
		"handle": str("URL handle: lowercase words with hyphens (Arabic letters in the Arabic one)"),
	}}
}

func init() {
	for _, r := range []struct{ name, resource, what string }{
		{"update_product_content", "product", "a product"},
		{"update_collection_content", "collection", "a collection"},
		{"update_page_content", "page", "a page"},
	} {
		resource := r.resource
		register(&tool{kind: writeTool, def: def(r.name,
			"Write the content of "+r.what+": fields in the store's primary language, and arabic for the Arabic version (only when the store publishes Arabic). Only the fields you give change.",
			obj(map[string]any{"id": str("Id"), "fields": fieldsSchema("Primary-language fields"), "arabic": fieldsSchema("Arabic fields")}, "id")),
			run: func(tc *toolCtx, raw json.RawMessage) (any, error) { return updateContent(tc, resource, raw) }})
	}
	register(&tool{kind: writeTool, def: def("update_image_alt",
		"Set a product image's alt text: what the image shows, in a short phrase in the store's primary language. Look at the image first (analyze_image).",
		obj(map[string]any{"product_id": str("Product id"), "media_id": str("Image id"), "alt": str("Alt text")}, "product_id", "media_id", "alt")),
		run: updateImageAlt})
}

type contentRec struct {
	t             Target
	label         string
	before, after string
}

// record holds checked values in the changeset with what they replace.
func (tc *toolCtx) record(recs []contentRec) error {
	return tc.s.inStore(tc.ctx, func(tx db.TenantTx) error {
		for _, r := range recs {
			if err := recordContent(tc.ctx, tx, tc.csID, r.t, r.label, r.before, r.after, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

func updateContent(tc *toolCtx, resource string, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		ID     string      `json:"id"`
		Fields fieldsInput `json:"fields"`
		Arabic fieldsInput `json:"arabic"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(in.ID); err != nil {
		return nil, badInput("%q isn't an id.", in.ID)
	}
	primary, arabic := in.Fields.values(), in.Arabic.values()
	if len(primary) == 0 && len(arabic) == 0 {
		return nil, badInput("Give at least one field to change.")
	}
	if len(arabic) > 0 && !contains(tc.profile.Languages, "ar") {
		return nil, badInput("The store doesn't publish Arabic: write only the primary-language fields.")
	}
	// What the object says now: the merchant's own words, which may make
	// claims the AI may repeat.
	cur := map[string]string{}
	title := ""
	for _, f := range contentFields[resource] {
		v, _, err := tc.s.readField(tc.ctx, Target{Resource: resource, ID: in.ID, Field: f})
		if err != nil {
			return nil, err
		}
		cur[f] = v
		if f == "title" {
			title = v
		}
	}
	facts := tc.profile.facts(strings.Join([]string{cur["title"], cur["body_html"]}, "\n"))
	cfg := tc.s.Config.Content
	var issues []validate.Issue
	var recs []contentRec
	add := func(locale string, vals map[string]string) error {
		for _, f := range sortedKeys(vals) {
			t := Target{Resource: resource, ID: in.ID, Field: f, Locale: locale}
			loc := tc.profile.PrimaryLocale
			if locale != "" {
				loc = locale
			}
			clean, is := validate.Field(validate.Value{Field: f, Locale: langOf(loc), Text: vals[f], Ref: t.Ref()}, cfg, facts)
			issues = append(issues, is...)
			before := cur[f]
			if locale != "" {
				b, _, err := tc.s.readField(tc.ctx, t)
				if err != nil {
					return err
				}
				before = b
			}
			recs = append(recs, contentRec{t, labelOf(resource, title) + ": " + fieldName(f), before, clean})
		}
		return nil
	}
	if err := add("", primary); err != nil {
		return nil, err
	}
	if err := add("ar", arabic); err != nil {
		return nil, err
	}
	issues = append(issues, tc.s.duplicateMeta(tc, resource, in.ID, primary)...)
	if len(validate.Errors(issues)) > 0 {
		tc.lastValidationFailed = true
		return map[string]any{"saved": false, "check": issuesText(issues)}, nil
	}
	if err := tc.record(recs); err != nil {
		return nil, err
	}
	out := map[string]any{"saved": true, "fields": len(recs), "note": "Held in the changes for the merchant to review and apply."}
	if len(issues) > 0 {
		out["warnings"] = issues
	}
	return out, nil
}

// langOf is the language part of a locale (en-GB -> en); anything but
// Arabic is checked as Latin script.
func langOf(locale string) string {
	if strings.HasPrefix(locale, "ar") {
		return "ar"
	}
	return "en"
}

// duplicateMeta: meta titles and descriptions must be unique in the store.
func (s *Service) duplicateMeta(tc *toolCtx, resource, id string, vals map[string]string) []validate.Issue {
	table := map[string]string{"product": "products", "collection": "collections", "page": "pages"}[resource]
	var out []validate.Issue
	for _, f := range []string{"seo_title", "seo_description"} {
		v, ok := vals[f]
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		var other string
		_ = s.inStore(tc.ctx, func(tx db.TenantTx) error {
			return tx.QueryRow(tc.ctx, `SELECT coalesce((SELECT title FROM `+table+` WHERE id::text <> $1 AND lower(`+f+`) = lower($2) LIMIT 1), '')`, id, strings.TrimSpace(v)).Scan(&other)
		})
		if other == "" {
			// another field in this job's changeset already uses it
			_ = s.inStore(tc.ctx, func(tx db.TenantTx) error {
				return tx.QueryRow(tc.ctx, `SELECT coalesce((SELECT label FROM ai_changeset_items WHERE changeset_id = $1 AND kind = 'content'
					AND field = $2 AND locale = '' AND resource_id <> $3 AND lower(after #>> '{}') = lower($4) LIMIT 1), '')`,
					tc.csID, f, id, strings.TrimSpace(v)).Scan(&other)
			})
		}
		if other != "" {
			out = append(out, validate.Issue{Code: "duplicate", Severity: validate.Error, Field: resource + ":" + id + "." + f,
				Message: "Same " + fieldName(f) + " as " + truncate(other, 60) + ": make each one unique."})
		}
	}
	return out
}

func updateImageAlt(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		ProductID string `json:"product_id"`
		MediaID   string `json:"media_id"`
		Alt       string `json:"alt"`
	}](raw)
	if err != nil {
		return nil, err
	}
	t := Target{Resource: "media", ID: in.ProductID + "/" + in.MediaID, Field: "alt"}
	before, _, err := tc.s.readField(tc.ctx, t)
	if err != nil {
		return nil, err
	}
	clean, issues := validate.Field(validate.Value{Field: "alt", Locale: langOf(tc.profile.PrimaryLocale), Text: in.Alt, Ref: t.Ref()},
		tc.s.Config.Content, tc.profile.facts(""))
	if len(validate.Errors(issues)) > 0 {
		tc.lastValidationFailed = true
		return map[string]any{"saved": false, "check": issuesText(issues)}, nil
	}
	pid, _ := uuid.Parse(in.ProductID)
	p, err := tc.s.Catalog.Get(tc.ctx, pid)
	if err != nil {
		return nil, err
	}
	if err := tc.record([]contentRec{{t, labelOf("product", p.Title) + ": image", before, clean}}); err != nil {
		return nil, err
	}
	return map[string]any{"saved": true}, nil
}

func init() {
	register(&tool{kind: writeTool, def: def("update_home_seo",
		"Set the home page's meta title and description (what search engines show for the store), and their Arabic versions.",
		obj(map[string]any{
			"seo_title": str("Meta title, 30-60 characters"), "seo_description": str("Meta description, 70-160 characters"),
			"arabic_seo_title": str("Arabic meta title"), "arabic_seo_description": str("Arabic meta description")})),
		run: updateHomeSEO})
}

func updateHomeSEO(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		SEOTitle         *string `json:"seo_title"`
		SEODescription   *string `json:"seo_description"`
		ArSEOTitle       *string `json:"arabic_seo_title"`
		ArSEODescription *string `json:"arabic_seo_description"`
	}](raw)
	if err != nil {
		return nil, err
	}
	type v struct {
		field, locale string
		val           *string
		kind          string
	}
	vals := []v{{"home_title", "", in.SEOTitle, "seo_title"}, {"home_description", "", in.SEODescription, "seo_description"},
		{"home_title", "ar", in.ArSEOTitle, "seo_title"}, {"home_description", "ar", in.ArSEODescription, "seo_description"}}
	var issues []validate.Issue
	var recs []contentRec
	for _, x := range vals {
		if x.val == nil {
			continue
		}
		if x.locale == "ar" && !contains(tc.profile.Languages, "ar") {
			return nil, badInput("The store doesn't publish Arabic.")
		}
		t := Target{Resource: "shop", ID: "shop", Field: x.field, Locale: x.locale}
		loc := langOf(tc.profile.PrimaryLocale)
		if x.locale != "" {
			loc = "ar"
		}
		clean, is := validate.Field(validate.Value{Field: x.kind, Locale: loc, Text: *x.val, Ref: t.Ref()}, tc.s.Config.Content, tc.profile.facts(""))
		issues = append(issues, is...)
		before, _, err := tc.s.readField(tc.ctx, t)
		if err != nil {
			return nil, err
		}
		recs = append(recs, contentRec{t, "Home page: " + fieldName(x.field), before, clean})
	}
	if len(recs) == 0 {
		return nil, badInput("Give at least one field.")
	}
	if len(validate.Errors(issues)) > 0 {
		tc.lastValidationFailed = true
		return map[string]any{"saved": false, "check": issuesText(issues)}, nil
	}
	if err := tc.record(recs); err != nil {
		return nil, err
	}
	return map[string]any{"saved": true, "fields": len(recs)}, nil
}

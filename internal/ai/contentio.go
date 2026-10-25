package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// One content field of one object, read and written only through the
// platform's own services (catalog, content, localize), so their rules,
// versions, audit and events apply exactly as for a person's edit.

// Target names a field: resource product|collection|page|media, id (media:
// "<product id>/<media id>"), field, locale ("" = primary language, "ar" =
// the Arabic translation).
type Target struct {
	Resource string `json:"resource"`
	ID       string `json:"id"`
	Field    string `json:"field"`
	Locale   string `json:"locale,omitempty"`
}

func (t Target) Ref() string {
	r := t.Resource + ":" + t.ID + "." + t.Field
	if t.Locale != "" {
		r += "@" + t.Locale
	}
	return r
}

var contentFields = map[string][]string{
	"product":    {"title", "body_html", "seo_title", "seo_description", "handle"},
	"collection": {"title", "body_html", "seo_title", "seo_description", "handle"},
	"page":       {"title", "body_html", "seo_title", "seo_description", "handle"},
	"media":      {"alt"},                            // product images' alt text has no translations on the platform
	"shop":       {"home_title", "home_description"}, // id "shop": the home page's meta title and description
}

var ErrBadTarget = errs.Invalid("ai_bad_target", "That field can't be changed by the AI.")

// Theme strings: theme_locale is the theme's default-language file (id =
// theme id, field = dotted key), theme_strings its translations (locale ar).
var reLocaleKey = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+){1,6}$`)

func (t Target) check() error {
	switch t.Resource {
	case "theme_locale":
		if t.Locale != "" || !reLocaleKey.MatchString(t.Field) {
			return ErrBadTarget
		}
		return nil
	case "theme_strings":
		if t.Locale != "ar" || !reLocaleKey.MatchString(t.Field) {
			return ErrBadTarget
		}
		return nil
	}
	fs, ok := contentFields[t.Resource]
	if !ok || !contains(fs, t.Field) || t.Locale != "" && t.Locale != "ar" || t.Resource == "media" && t.Locale != "" {
		return ErrBadTarget
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// readField returns the field's current value and the object's version.
func (s *Service) readField(ctx context.Context, t Target) (string, int, error) {
	if err := t.check(); err != nil {
		return "", 0, err
	}
	if t.Resource == "theme_locale" {
		doc, _, err := s.defaultLocale(ctx, t.ID)
		if err != nil {
			return "", 0, err
		}
		v, _ := lookupKey(doc, t.Field).(string)
		return v, 0, nil
	}
	if t.Locale != "" {
		rt, err := s.Localize.Get(ctx, t.Resource, t.ID, t.Locale)
		if err != nil {
			return "", 0, err
		}
		for _, f := range rt.Fields {
			if f.Key == t.Field {
				return f.Value, 0, nil
			}
		}
		return "", 0, nil
	}
	switch t.Resource {
	case "product":
		id, err := uuid.Parse(t.ID)
		if err != nil {
			return "", 0, ErrBadTarget
		}
		p, err := s.Catalog.Get(ctx, id)
		if err != nil {
			return "", 0, err
		}
		return pick(t.Field, p.Title, p.BodyHTML, p.SEOTitle, p.SEODescription, p.Handle), int(p.Version), nil
	case "collection":
		id, err := uuid.Parse(t.ID)
		if err != nil {
			return "", 0, ErrBadTarget
		}
		c, err := s.Catalog.GetCollection(ctx, id)
		if err != nil {
			return "", 0, err
		}
		return pick(t.Field, c.Title, c.BodyHTML, c.SEOTitle, c.SEODescription, c.Handle), int(c.Version), nil
	case "page":
		id, err := uuid.Parse(t.ID)
		if err != nil {
			return "", 0, ErrBadTarget
		}
		p, err := s.Content.Page(ctx, id)
		if err != nil {
			return "", 0, err
		}
		return pick(t.Field, p.Title, p.BodyHTML, p.SEOTitle, p.SEODescription, p.Handle), p.Version, nil
	case "shop":
		p, err := s.Content.Preferences(ctx)
		if err != nil {
			return "", 0, err
		}
		if t.Field == "home_title" {
			return p.HomeTitle, p.Version, nil
		}
		return p.HomeDescription, p.Version, nil
	case "media":
		pid, mid, err := mediaIDs(t.ID)
		if err != nil {
			return "", 0, err
		}
		p, err := s.Catalog.Get(ctx, pid)
		if err != nil {
			return "", 0, err
		}
		for _, m := range p.Media {
			if m.ID == mid {
				return m.Alt, int(p.Version), nil
			}
		}
		return "", 0, errs.NotFound("media_not_found", "Image not found.")
	}
	return "", 0, ErrBadTarget
}

func pick(field, title, body, seoTitle, seoDesc, handle string) string {
	switch field {
	case "title":
		return title
	case "body_html":
		return body
	case "seo_title":
		return seoTitle
	case "seo_description":
		return seoDesc
	case "handle":
		return handle
	}
	return ""
}

func mediaIDs(id string) (uuid.UUID, uuid.UUID, error) {
	a, b, ok := strings.Cut(id, "/")
	pid, err1 := uuid.Parse(a)
	mid, err2 := uuid.Parse(b)
	if !ok || err1 != nil || err2 != nil {
		return uuid.Nil, uuid.Nil, ErrBadTarget
	}
	return pid, mid, nil
}

// writeFields writes values to one object at once (fields of the same
// object and locale), through the owning service.
func (s *Service) writeFields(ctx context.Context, resource, id, locale string, values map[string]string) error {
	if resource == "theme_locale" {
		return s.writeDefaultLocale(ctx, id, values)
	}
	if locale != "" {
		_, err := s.Localize.Put(ctx, resource, id, locale, values)
		return err
	}
	set := func(dst *string, field string) {
		if v, ok := values[field]; ok {
			*dst = v
		}
	}
	switch resource {
	case "product":
		pid, err := uuid.Parse(id)
		if err != nil {
			return ErrBadTarget
		}
		p, err := s.Catalog.Get(ctx, pid)
		if err != nil {
			return err
		}
		in := productInput(p)
		set(&in.Title, "title")
		set(&in.BodyHTML, "body_html")
		set(&in.SEOTitle, "seo_title")
		set(&in.SEODescription, "seo_description")
		set(&in.Handle, "handle")
		_, err = s.Catalog.Update(ctx, pid, in)
		return err
	case "collection":
		cid, err := uuid.Parse(id)
		if err != nil {
			return ErrBadTarget
		}
		c, err := s.Catalog.GetCollection(ctx, cid)
		if err != nil {
			return err
		}
		in := collectionInput(c)
		set(&in.Title, "title")
		set(&in.BodyHTML, "body_html")
		set(&in.SEOTitle, "seo_title")
		set(&in.SEODescription, "seo_description")
		set(&in.Handle, "handle")
		_, err = s.Catalog.UpdateCollection(ctx, cid, in)
		return err
	case "page":
		pid, err := uuid.Parse(id)
		if err != nil {
			return ErrBadTarget
		}
		p, err := s.Content.Page(ctx, pid)
		if err != nil {
			return err
		}
		in := content.PageInput{Version: p.Version, Title: p.Title, Handle: p.Handle, BodyHTML: p.BodyHTML, TemplateSuffix: p.TemplateSuffix,
			CustomPage: p.CustomPage, Visible: p.Visible, PublishAt: p.PublishAt, SEOTitle: p.SEOTitle, SEODescription: p.SEODescription}
		set(&in.Title, "title")
		set(&in.BodyHTML, "body_html")
		set(&in.SEOTitle, "seo_title")
		set(&in.SEODescription, "seo_description")
		set(&in.Handle, "handle")
		_, err = s.Content.SavePage(ctx, &pid, in)
		return err
	case "shop":
		p, err := s.Content.Preferences(ctx)
		if err != nil {
			return err
		}
		in := content.PreferencesInput{Version: p.Version, HomeTitle: p.HomeTitle, HomeDescription: p.HomeDescription,
			ShareImageAssetID: p.ShareImageAssetID, PasswordEnabled: p.PasswordEnabled, PasswordMessage: p.PasswordMessage,
			SpamProtection: p.SpamProtection, BlockedCountries: p.BlockedCountries, VerificationTags: p.VerificationTags}
		set(&in.HomeTitle, "home_title")
		set(&in.HomeDescription, "home_description")
		_, err = s.Content.UpdatePreferences(ctx, in)
		return err
	case "media":
		pid, mid, err := mediaIDs(id)
		if err != nil {
			return err
		}
		return s.Catalog.UpdateMedia(ctx, pid, mid, values["alt"])
	}
	return fmt.Errorf("ai: unknown resource %q", resource)
}

// productInput is the update input that leaves a product as it is (the
// same mapping the catalog's own single-variant endpoints use; kept in
// step by TestProductRoundTrip).
func productInput(p catalog.Product) catalog.ProductInput {
	pub := p.Published
	in := catalog.ProductInput{Title: p.Title, Handle: p.Handle, BodyHTML: p.BodyHTML, Status: p.Status, ProductType: p.ProductType,
		Vendor: p.Vendor, CategoryID: p.CategoryID, TemplateSuffix: p.TemplateSuffix, SEOTitle: p.SEOTitle,
		SEODescription: p.SEODescription, Published: &pub, PublishAt: p.PublishAt, GiftCard: p.GiftCard,
		Tags: p.Tags, Version: p.Version}
	for _, o := range p.Options {
		in.Options = append(in.Options, catalog.OptionInput{Name: o.Name, Values: o.Values})
	}
	for _, v := range p.Variants {
		id, taxable, ship := v.ID, v.Taxable, v.RequiresShipping
		in.Variants = append(in.Variants, catalog.VariantInput{ID: &id, Options: v.Options, SKU: v.SKU, Barcode: v.Barcode, Price: v.Price,
			CompareAtPrice: v.CompareAtPrice, Cost: v.Cost, Taxable: &taxable, TaxCode: v.TaxCode, RequiresShipping: &ship,
			Weight: v.Weight, WeightUnit: v.WeightUnit, InventoryPolicy: v.InventoryPolicy, ImageMediaID: v.ImageMediaID,
			HSCode: v.HSCode, CountryOfOrigin: v.CountryOfOrigin})
	}
	return in
}

func collectionInput(c catalog.Collection) catalog.CollectionInput {
	pub := c.Published
	return catalog.CollectionInput{Kind: c.Kind, Title: c.Title, Handle: c.Handle, BodyHTML: c.BodyHTML, ImageAssetID: c.ImageAssetID,
		SortOrder: c.SortOrder, Rules: c.Rules, Disjunctive: c.Disjunctive, TemplateSuffix: c.TemplateSuffix,
		SEOTitle: c.SEOTitle, SEODescription: c.SEODescription, Published: &pub, Version: c.Version}
}

// defaultLocale is the theme's default-language strings file.
func (s *Service) defaultLocale(ctx context.Context, themeID string) (map[string]any, string, error) {
	id, err := uuid.Parse(themeID)
	if err != nil {
		return nil, "", ErrBadTarget
	}
	files, err := s.Themes.Files(ctx, id)
	if err != nil {
		return nil, "", err
	}
	path := ""
	for _, f := range files {
		if strings.HasPrefix(f.Path, "locales/") && strings.HasSuffix(f.Path, ".default.json") {
			path = f.Path
			break
		}
	}
	if path == "" {
		return nil, "", errs.NotFound("ai_no_locale", "The theme has no default strings file.")
	}
	raw, err := s.Themes.ReadFile(ctx, id, path)
	if err != nil {
		return nil, "", err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, "", errs.Invalid("ai_bad_locale", path+" isn't valid JSON.")
	}
	return doc, path, nil
}

func (s *Service) writeDefaultLocale(ctx context.Context, themeID string, values map[string]string) error {
	doc, path, err := s.defaultLocale(ctx, themeID)
	if err != nil {
		return err
	}
	for k, v := range values {
		if lookupKey(doc, k) == nil {
			return errs.Invalid("ai_unknown_string", fmt.Sprintf("The theme has no string %q.", k))
		}
		setKey(doc, k, v)
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	id, _ := uuid.Parse(themeID)
	_, err = s.Themes.WriteFile(ctx, id, path, raw)
	return err
}

func lookupKey(doc map[string]any, key string) any {
	var cur any = doc
	for _, part := range strings.Split(key, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

func setKey(doc map[string]any, key string, v string) {
	parts := strings.Split(key, ".")
	cur := doc
	for _, p := range parts[:len(parts)-1] {
		next, ok := cur[p].(map[string]any)
		if !ok {
			return
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = v
}

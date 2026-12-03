package themepkg

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Setting values (specs 20 §4): what the visual editor saves into JSON
// templates, section groups and settings_data must match the schemas —
// known ids, block types the section accepts, values of the right type and
// range, and links that can't run script.

var (
	hexColor   = regexp.MustCompile(`^#([0-9a-fA-F]{3,4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$`)
	refValue   = regexp.MustCompile(`^[A-Za-z0-9_:/.\-]{0,255}$`)
	safeCSSVal = regexp.MustCompile(`^[A-Za-z0-9#%(),.\s/+-]{0,500}$`)
)

// LinkTypes are the typed link references the link picker writes:
// {"type": "product", "id": "…"}, {"type": "custom_page", "name": "…"},
// {"type": "url", "value": "…"}, …
var LinkTypes = map[string]string{
	"home": "", "catalog": "", "collections": "", "search": "", "account": "", "cart": "",
	"product": "id", "collection": "id", "page": "id", "blog": "id", "article": "id",
	"policy": "name", "custom_page": "name", "anchor": "value", "url": "value",
}

// SafeURL reports whether a url setting's string value is allowed: a path,
// an anchor, a custom page, or an http(s)/mailto/tel URL.
func SafeURL(s string) bool {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return true
	case strings.HasPrefix(s, "//"):
		return false
	case strings.HasPrefix(s, "/") || strings.HasPrefix(s, "#"):
		return !strings.ContainsAny(s, "<>\"'` \n")
	case strings.HasPrefix(s, "custom:"):
		return refValue.MatchString(strings.TrimPrefix(s, "custom:"))
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto" || u.Scheme == "tel") && !strings.ContainsAny(s, "<>\"` \n")
}

// ValidLink checks a url setting value: a safe string or a typed reference.
func ValidLink(v any) error {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		if !SafeURL(x) {
			return fmt.Errorf("isn't a safe link")
		}
		return nil
	case map[string]any:
		typ, _ := x["type"].(string)
		field, ok := LinkTypes[typ]
		if !ok {
			return fmt.Errorf("has an unknown link type %q", typ)
		}
		if field == "" {
			return nil
		}
		s, _ := x[field].(string)
		switch {
		case field == "id" && uuid.Validate(s) != nil:
			return fmt.Errorf("needs a valid %s id", typ)
		case field == "name" && (s == "" || !refValue.MatchString(s)):
			return fmt.Errorf("needs a %s name", typ)
		case typ == "anchor" && (s == "" || !refValue.MatchString(strings.TrimPrefix(s, "#"))):
			return fmt.Errorf("needs a section anchor")
		case typ == "url" && (s == "" || !SafeURL(s) || strings.HasPrefix(s, "custom:")):
			return fmt.Errorf("isn't a safe link")
		}
		return nil
	}
	return fmt.Errorf("must be a link")
}

// CheckValue validates one value against its setting definition.
func CheckValue(def Setting, v any) error {
	if v == nil {
		return nil
	}
	str := func(max int) (string, error) {
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("must be text")
		}
		if utf8.RuneCountInString(s) > max {
			return "", fmt.Errorf("is longer than %d characters", max)
		}
		return s, nil
	}
	switch def.Type {
	case "text", "textarea", "inline_richtext":
		_, err := str(5000)
		return err
	case "richtext":
		_, err := str(50000)
		return err
	case "html", "liquid":
		_, err := str(50000)
		return err
	case "number", "range":
		n, ok := v.(float64)
		if !ok {
			return fmt.Errorf("must be a number")
		}
		if def.Min != nil && n < *def.Min || def.Max != nil && n > *def.Max {
			return fmt.Errorf("must be between %v and %v", ptr(def.Min), ptr(def.Max))
		}
		return nil
	case "checkbox":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("must be true or false")
		}
		return nil
	case "select", "radio":
		s, err := str(255)
		if err != nil {
			return err
		}
		if len(def.Options) > 0 && !slices.ContainsFunc(def.Options, func(o SettingOption) bool { return o.Value == s }) {
			return fmt.Errorf("must be one of the listed options")
		}
		return nil
	case "text_alignment":
		s, err := str(10)
		if err != nil || (s != "left" && s != "center" && s != "right" && s != "") {
			return fmt.Errorf("must be left, center or right")
		}
		return nil
	case "color":
		s, err := str(9)
		if err != nil || (s != "" && !hexColor.MatchString(s)) {
			return fmt.Errorf("must be a hex colour like #8A1538")
		}
		return nil
	case "color_background":
		s, err := str(500)
		if err != nil || !safeCSSVal.MatchString(s) {
			return fmt.Errorf("must be a colour or gradient")
		}
		return nil
	case "url":
		return ValidLink(v)
	case "image_picker", "video":
		s, err := str(80)
		if err != nil {
			return err
		}
		if s != "" && uuid.Validate(strings.TrimPrefix(s, "asset:")) != nil {
			return fmt.Errorf("must be a file from the library")
		}
		return nil
	case "video_url":
		s, err := str(500)
		if err != nil {
			return err
		}
		if s == "" {
			return nil
		}
		u, perr := url.Parse(s)
		if perr != nil || u.Scheme != "https" {
			return fmt.Errorf("must be an https video link")
		}
		return nil
	case "product", "collection", "blog", "page", "article", "link_list", "custom_page", "metaobject", "font_picker", "color_scheme":
		s, err := str(255)
		if err != nil || !refValue.MatchString(s) {
			return fmt.Errorf("must be a handle or id")
		}
		return nil
	case "product_list", "collection_list", "metaobject_list":
		arr, ok := v.([]any)
		if !ok || len(arr) > 50 {
			return fmt.Errorf("must be a list of at most 50 items")
		}
		for _, it := range arr {
			if s, ok := it.(string); !ok || !refValue.MatchString(s) {
				return fmt.Errorf("must be a list of handles or ids")
			}
		}
		return nil
	case "header", "paragraph":
		return fmt.Errorf("has no value")
	}
	raw, _ := json.Marshal(v)
	if len(raw) > 10<<10 {
		return fmt.Errorf("is too large")
	}
	return nil
}

func ptr(f *float64) any {
	if f == nil {
		return "…"
	}
	return *f
}

func checkSettings(p, where string, defs []Setting, vals map[string]any) []Problem {
	byID := map[string]Setting{}
	for _, d := range defs {
		if d.ID != "" {
			byID[d.ID] = d
		}
	}
	var out []Problem
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		d, ok := byID[k]
		if !ok {
			out = append(out, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("%s: unknown setting %q", where, k)})
			continue
		}
		if err := CheckValue(d, vals[k]); err != nil {
			out = append(out, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("%s: %s %s", where, k, err)})
		}
	}
	return out
}

// AppBlockPrefix starts an app block's type: @app/<app handle>/<block handle>.
const AppBlockPrefix = "@app/"

// AcceptsAppBlocks: a schema listing {"type": "@app"} takes app blocks.
func AcceptsAppBlocks(s *Schema) bool {
	return slices.ContainsFunc(s.Blocks, func(b BlockDef) bool { return b.Type == "@app" })
}

// acceptsThemeBlocks: a schema listing {"type": "@theme"} takes any theme block.
func acceptsThemeBlocks(s *Schema) bool {
	return slices.ContainsFunc(s.Blocks, func(b BlockDef) bool { return b.Type == "@theme" })
}

func (f Files) schemaOf(p string) *Schema {
	s, _ := ParseSchema(p, f[p])
	return s
}

// checkBlocks validates blocks under a section or theme block schema.
func (f Files) checkBlocks(p, where string, parent *Schema, blocks map[string]BlockData, order []string, depth int) []Problem {
	var out []Problem
	if depth > 8 {
		return []Problem{{Path: p, Severity: "error", Message: where + ": blocks are nested too deeply"}}
	}
	if parent != nil && parent.MaxBlocks > 0 && len(blocks) > parent.MaxBlocks {
		out = append(out, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("%s: at most %d blocks", where, parent.MaxBlocks)})
	}
	if len(blocks) > MaxBlocks {
		out = append(out, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("%s: at most %d blocks", where, MaxBlocks)})
	}
	for _, id := range order {
		if _, ok := blocks[id]; !ok {
			out = append(out, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("%s: block_order lists %q, which isn't in blocks", where, id)})
		}
	}
	counts := map[string]int{}
	ids := make([]string, 0, len(blocks))
	for id := range blocks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		b := blocks[id]
		bw := fmt.Sprintf("%s block %q", where, id)
		counts[b.Type]++
		var defs []Setting
		var child *Schema
		switch {
		case parent != nil && slices.ContainsFunc(parent.Blocks, func(d BlockDef) bool { return d.Type == b.Type }):
			i := slices.IndexFunc(parent.Blocks, func(d BlockDef) bool { return d.Type == b.Type })
			defs = parent.Blocks[i].Settings
			if l := parent.Blocks[i].Limit; l > 0 && counts[b.Type] > l {
				out = append(out, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("%s: at most %d %q blocks", where, l, b.Type)})
			}
			// The section's own definition wins; a bare entry refers to the theme block.
			if len(defs) == 0 && f.has("blocks/"+b.Type+".liquid") {
				child = f.schemaOf("blocks/" + b.Type + ".liquid")
				defs = child.Settings
			}
		case f.has("blocks/"+b.Type+".liquid") && (parent == nil || acceptsThemeBlocks(parent) || b.Static):
			child = f.schemaOf("blocks/" + b.Type + ".liquid")
			defs = child.Settings
		case strings.HasPrefix(b.Type, AppBlockPrefix) && parent != nil && AcceptsAppBlocks(parent):
			// An app's block (specs-v2/43). Its schema comes with the app: when
			// the app isn't installed the block is kept as it is (and skipped).
			if !f.has("blocks/" + b.Type + ".liquid") {
				continue
			}
			child = f.schemaOf("blocks/" + b.Type + ".liquid")
			defs = child.Settings
		default:
			out = append(out, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("%s: type %q isn't allowed here", bw, b.Type)})
			continue
		}
		out = append(out, checkSettings(p, bw, defs, b.Settings)...)
		if len(b.Blocks) > 0 {
			out = append(out, f.checkBlocks(p, bw, child, b.Blocks, b.BlockOrder, depth+1)...)
		}
	}
	return out
}

func (f Files) has(p string) bool { _, ok := f[p]; return ok }

// CheckValues validates the setting values in a JSON template, a section
// group or config/settings_data.json against the theme's schemas.
func CheckValues(f Files, p string) []Problem {
	src := f[p]
	if p == "config/settings_data.json" {
		var data struct {
			Current any                       `json:"current"`
			Presets map[string]map[string]any `json:"presets"`
		}
		if err := json.Unmarshal(src, &data); err != nil {
			return []Problem{{Path: p, Severity: "error", Message: "invalid JSON"}}
		}
		var groups []struct {
			Settings []Setting `json:"settings"`
		}
		_ = json.Unmarshal(f["config/settings_schema.json"], &groups)
		var defs []Setting
		for _, g := range groups {
			defs = append(defs, g.Settings...)
		}
		cur, ok := data.Current.(map[string]any)
		if !ok {
			if name, isName := data.Current.(string); isName {
				if _, exists := data.Presets[name]; !exists && name != "" {
					return []Problem{{Path: p, Severity: "error", Message: fmt.Sprintf("current preset %q doesn't exist", name)}}
				}
			}
			return nil
		}
		vals := map[string]any{}
		for k, v := range cur {
			if k != "sections" && k != "content_for_index" && k != "blocks" {
				vals[k] = v
			}
		}
		return checkSettings(p, "theme settings", defs, vals)
	}
	t, probs := ParseTemplate(p, src)
	if t == nil {
		return probs
	}
	ids := make([]string, 0, len(t.Sections))
	for id := range t.Sections {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		sd := t.Sections[id]
		where := fmt.Sprintf("section %q", id)
		sp := "sections/" + sd.Type + ".liquid"
		if !f.has(sp) {
			continue // CheckFile reports unknown section types
		}
		s := f.schemaOf(sp)
		if s == nil {
			continue
		}
		probs = append(probs, checkSettings(p, where, s.Settings, sd.Settings)...)
		probs = append(probs, f.checkBlocks(p, where, s, sd.Blocks, sd.BlockOrder, 0)...)
	}
	return probs
}

// IsEditorFile: files the visual editor writes (JSON only).
func IsEditorFile(p string) bool {
	return p == "config/settings_data.json" || (strings.HasPrefix(p, "templates/") && strings.HasSuffix(p, ".json")) ||
		(strings.HasPrefix(p, "sections/") && strings.HasSuffix(p, ".json"))
}

// CheckSettingValues checks values against setting definitions (app embeds):
// one message per problem.
func CheckSettingValues(defs []Setting, vals map[string]any) []string {
	probs := checkSettings("", "settings", defs, vals)
	out := make([]string, 0, len(probs))
	for _, p := range probs {
		out = append(out, p.Message)
	}
	return out
}

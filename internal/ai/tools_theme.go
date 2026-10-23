package ai

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Theme write tools. Each one becomes the same draft ops the visual editor
// sends (theme.ApplyDraft), so the theme's own checks run, the editor shows
// the change live, and the preview renders it. The changeset records each
// touched file's document before the job and after this change.

func init() {
	register(&tool{kind: writeTool, theme: true, def: def("set_theme_settings",
		"Change theme settings (the design tokens: colours, fonts, spacing…) by id, e.g. {\"scheme_1_background\": \"#2b0a12\"}. Ids and types are in the theme summary. Colours are #rrggbb.",
		obj(map[string]any{"values": anyObj("Setting id -> new value")}, "values")),
		run: setThemeSettings})

	register(&tool{kind: writeTool, theme: true, def: def("apply_preset",
		"Switch the theme's settings to one of its presets (whole look at once). Names are in the theme summary.",
		obj(map[string]any{"preset": str("Preset name")}, "preset")),
		run: applyPreset})

	register(&tool{kind: writeTool, theme: true, def: def("add_section",
		"Add a section to a template or section group, from one of its presets. position counts from 0; leave it out to add at the end. settings override the preset's.",
		obj(map[string]any{"template": str("templates/….json or sections/…-group.json"), "type": str("Section type"),
			"preset": str("Preset name (default: the first)"), "position": integer("Where, from 0"), "settings": anyObj("Setting values")},
			"template", "type")),
		run: addSection})

	register(&tool{kind: writeTool, theme: true, def: def("update_section_settings",
		"Change a section's settings (or one block's, with block_id), or hide/show it. A null value goes back to the default.",
		obj(map[string]any{"template": str("Template or section group"), "section_id": str("Section id from list_template_sections"),
			"block_id": str("Block id, to change a block"), "settings": anyObj("Setting id -> value (null resets)"),
			"hidden": map[string]any{"type": "boolean", "description": "Hide (true) or show (false) the section or block"}},
			"template", "section_id")),
		run: updateSectionSettings})

	register(&tool{kind: writeTool, theme: true, def: def("move_section",
		"Move a section to another position (from 0) on the same template or group.",
		obj(map[string]any{"template": str("Template or section group"), "section_id": str("Section id"), "position": integer("New position, from 0")},
			"template", "section_id", "position")),
		run: moveSection})

	register(&tool{kind: writeTool, theme: true, def: def("remove_section",
		"Remove a section from a template or section group.",
		obj(map[string]any{"template": str("Template or section group"), "section_id": str("Section id")}, "template", "section_id")),
		run: removeSection})

	register(&tool{kind: writeTool, theme: true, def: def("add_block",
		"Add a block to a section (a slide, a column, a question…). Types allowed are in the section's schema.",
		obj(map[string]any{"template": str("Template or section group"), "section_id": str("Section id"), "type": str("Block type"),
			"settings": anyObj("Block settings"), "position": integer("Where, from 0")}, "template", "section_id", "type")),
		run: addBlock})

	register(&tool{kind: writeTool, theme: true, def: def("remove_block",
		"Remove a block from a section.",
		obj(map[string]any{"template": str("Template or section group"), "section_id": str("Section id"), "block_id": str("Block id")},
			"template", "section_id", "block_id")),
		run: removeBlock})

	register(&tool{kind: writeTool, theme: true, code: true, def: def("create_custom_section",
		"Create a new section type when no existing one fits. Write the whole Liquid file: markup, a {% stylesheet %} with logical CSS properties and colours only from CSS variables, and a {% schema %} with settings (all visible copy comes from settings with defaults) and one preset. The file is checked before it's saved; then place it with add_section using type ai-<name>.",
		obj(map[string]any{"name": str("Short name, lowercase words and hyphens, e.g. ramadan-offers"), "liquid": str("The complete section file")},
			"name", "liquid")),
		run: createCustomSection})

	register(&tool{kind: writeTool, theme: true, def: def("set_locale_strings",
		"Change existing theme strings (button labels, notices…) by key from get_locale_strings, in English and Arabic together.",
		obj(map[string]any{"strings": map[string]any{"type": "array", "items": obj(map[string]any{
			"key": str("Dotted key"), "en": str("English text"), "ar": str("Arabic text")}, "key")}}, "strings")),
		run: setLocaleStrings})
}

// ---------- draft writes ----------

func newID(base string) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	base = regexp.MustCompile(`[^a-z0-9]`).ReplaceAllString(strings.ToLower(base), "")
	if len(base) > 12 {
		base = base[:12]
	}
	if base == "" {
		base = "s"
	}
	return base + "_" + hex.EncodeToString(b)
}

func esc(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1") }

func ptr(parts ...string) string {
	out := ""
	for _, p := range parts {
		out += "/" + esc(p)
	}
	return out
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// apply sends ops to the theme's draft and records the touched files.
func (tc *toolCtx) apply(ops []theme.Op) (any, error) {
	var paths []string
	for _, op := range ops {
		if !slices.Contains(paths, op.File) {
			paths = append(paths, op.File)
		}
	}
	before, version, err := tc.s.draftDocs(tc.ctx, *tc.themeID, paths)
	if err != nil {
		return nil, err
	}
	res, err := tc.s.Themes.ApplyDraft(tc.ctx, *tc.themeID, theme.DraftInput{Version: version, Ops: ops})
	if err != nil {
		return nil, err
	}
	err = tc.s.inStore(tc.ctx, func(tx db.TenantTx) error {
		for _, p := range paths {
			after := res.Files[p]
			if after == nil {
				continue
			}
			if err := recordThemeFile(tc.ctx, tx, tc.csID, p, before[p], compact(after), res.Version, templateName(p)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "changed": paths, "note": "Saved to the draft; the merchant sees it in the preview."}, nil
}

// doc reads one draft document.
func (tc *toolCtx) doc(path string) (map[string]any, error) {
	if !themepkg.IsEditorFile(path) {
		return nil, badInput("%s isn't a JSON template, section group or config/settings_data.json.", path)
	}
	docs, _, err := tc.s.draftDocs(tc.ctx, *tc.themeID, []string{path})
	if err != nil {
		return nil, err
	}
	raw, ok := docs[path]
	if !ok {
		return nil, badInput("%s doesn't exist in this theme.", path)
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, badInput("%s isn't valid JSON.", path)
	}
	return d, nil
}

func sectionOf(d map[string]any, id string) (map[string]any, []any, error) {
	secs, _ := d["sections"].(map[string]any)
	sec, ok := secs[id].(map[string]any)
	if !ok {
		return nil, nil, badInput("There is no section %q here; list_template_sections shows the ids.", id)
	}
	order, _ := d["order"].([]any)
	return sec, order, nil
}

func indexOf(order []any, id string) int {
	for i, v := range order {
		if v == id {
			return i
		}
	}
	return -1
}

// ---------- tools ----------

func setThemeSettings(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Values map[string]any `json:"values"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(in.Values) == 0 {
		return nil, badInput("Give at least one setting.")
	}
	const file = "config/settings_data.json"
	d, err := tc.doc(file)
	if err != nil {
		return nil, err
	}
	var ops []theme.Op
	cur, isMap := d["current"].(map[string]any)
	if !isMap {
		// "current" names a preset: start from its values, as the editor does.
		vals := map[string]any{}
		if name, ok := d["current"].(string); ok {
			if presets, ok := d["presets"].(map[string]any); ok {
				if p, ok := presets[name].(map[string]any); ok {
					for k, v := range p {
						vals[k] = v
					}
				}
			}
		}
		for k, v := range in.Values {
			vals[k] = v
		}
		ops = append(ops, theme.Op{Op: "set", File: file, Path: "/current", Value: mustJSON(vals)})
		cur = vals
	} else {
		for _, k := range sortedKeys(in.Values) {
			ops = append(ops, theme.Op{Op: "set", File: file, Path: ptr("current", k), Value: mustJSON(in.Values[k])})
			cur[k] = in.Values[k]
		}
	}
	res, err := tc.apply(ops)
	if err != nil {
		return nil, err
	}
	st, err := tc.s.Themes.State(tc.ctx, *tc.themeID, "")
	if err != nil {
		return nil, err
	}
	if is := validate.SchemeContrast(effectiveSettings(st.SettingsSchema, st.Files[file])); len(is) > 0 {
		tc.lastValidationFailed = true
		return map[string]any{"saved": res, "contrast": issuesText(is)}, nil
	}
	return res, nil
}

func applyPreset(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Preset string `json:"preset"`
	}](raw)
	if err != nil {
		return nil, err
	}
	const file = "config/settings_data.json"
	d, err := tc.doc(file)
	if err != nil {
		return nil, err
	}
	presets, _ := d["presets"].(map[string]any)
	if _, ok := presets[in.Preset]; !ok {
		return nil, badInput("No preset %q. Presets: %s.", in.Preset, strings.Join(sortedKeys(presets), ", "))
	}
	return tc.apply([]theme.Op{{Op: "set", File: file, Path: "/current", Value: mustJSON(in.Preset)}})
}

// presetBlocks turns a preset's blocks into block data and order (static
// blocks aren't in block_order), like the editor does.
func presetBlocks(list []map[string]any) (map[string]any, []string) {
	blocks, order := map[string]any{}, []string{}
	for _, b := range list {
		typ, _ := b["type"].(string)
		id, _ := b["id"].(string)
		if id == "" {
			id = newID(typ)
		}
		data := map[string]any{"type": typ, "settings": map[string]any{}}
		if st, ok := b["settings"].(map[string]any); ok {
			data["settings"] = st
		}
		if static, _ := b["static"].(bool); static {
			data["static"] = true
		}
		if child, ok := b["blocks"].([]any); ok {
			var cl []map[string]any
			for _, c := range child {
				if m, ok := c.(map[string]any); ok {
					cl = append(cl, m)
				}
			}
			cb, co := presetBlocks(cl)
			data["blocks"], data["block_order"] = cb, co
		}
		blocks[id] = data
		if static, _ := b["static"].(bool); !static {
			order = append(order, id)
		}
	}
	return blocks, order
}

func addSection(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template string         `json:"template"`
		Type     string         `json:"type"`
		Preset   string         `json:"preset"`
		Position *int           `json:"position"`
		Settings map[string]any `json:"settings"`
	}](raw)
	if err != nil {
		return nil, err
	}
	d, err := tc.doc(in.Template)
	if err != nil {
		return nil, err
	}
	_, st, err := tc.s.contract(tc.ctx, *tc.themeID)
	if err != nil {
		return nil, err
	}
	sch := st.Sections[in.Type]
	if sch == nil {
		return nil, badInput("There is no section type %q. The theme summary lists them.", in.Type)
	}
	if len(sch.Presets) == 0 {
		return nil, badInput("%q can't be added (it has no preset).", in.Type)
	}
	preset := sch.Presets[0]
	if in.Preset != "" {
		found := false
		for _, p := range sch.Presets {
			if p.Name == in.Preset {
				preset, found = p, true
			}
		}
		if !found {
			return nil, badInput("%q has no preset %q.", in.Type, in.Preset)
		}
	}
	settings := map[string]any{}
	for k, v := range preset.Settings {
		settings[k] = v
	}
	for k, v := range in.Settings {
		settings[k] = v
	}
	data := map[string]any{"type": in.Type, "settings": settings}
	blocks, order := presetBlocks(preset.Blocks)
	if len(blocks) > 0 {
		data["blocks"], data["block_order"] = blocks, order
	}
	secs, _ := d["sections"].(map[string]any)
	id := newID(in.Type)
	for secs[id] != nil {
		id = newID(in.Type)
	}
	pos := "-"
	if cur, _ := d["order"].([]any); in.Position != nil && *in.Position >= 0 && *in.Position < len(cur) {
		pos = fmt.Sprint(*in.Position)
	}
	res, err := tc.apply([]theme.Op{
		{Op: "set", File: in.Template, Path: ptr("sections", id), Value: mustJSON(data)},
		{Op: "add", File: in.Template, Path: "/order/" + pos, Value: mustJSON(id)},
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"saved": res, "section_id": id}, nil
}

func updateSectionSettings(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template  string         `json:"template"`
		SectionID string         `json:"section_id"`
		BlockID   string         `json:"block_id"`
		Settings  map[string]any `json:"settings"`
		Hidden    *bool          `json:"hidden"`
	}](raw)
	if err != nil {
		return nil, err
	}
	d, err := tc.doc(in.Template)
	if err != nil {
		return nil, err
	}
	sec, _, err := sectionOf(d, in.SectionID)
	if err != nil {
		return nil, err
	}
	base := []string{"sections", in.SectionID}
	target := sec
	if in.BlockID != "" {
		path, b := findBlock(sec, in.BlockID, nil)
		if b == nil {
			return nil, badInput("Section %q has no block %q.", in.SectionID, in.BlockID)
		}
		for _, id := range path {
			base = append(base, "blocks", id)
		}
		target = b
	}
	var ops []theme.Op
	if _, ok := target["settings"].(map[string]any); !ok && len(in.Settings) > 0 {
		ops = append(ops, theme.Op{Op: "set", File: in.Template, Path: ptr(append(base, "settings")...), Value: mustJSON(map[string]any{})})
	}
	for _, k := range sortedKeys(in.Settings) {
		p := ptr(append(base, "settings", k)...)
		if in.Settings[k] == nil {
			if st, _ := target["settings"].(map[string]any); st != nil && st[k] != nil {
				ops = append(ops, theme.Op{Op: "remove", File: in.Template, Path: p})
			}
			continue
		}
		ops = append(ops, theme.Op{Op: "set", File: in.Template, Path: p, Value: mustJSON(in.Settings[k])})
	}
	if in.Hidden != nil {
		p := ptr(append(base, "disabled")...)
		if *in.Hidden {
			ops = append(ops, theme.Op{Op: "set", File: in.Template, Path: p, Value: mustJSON(true)})
		} else if v, _ := target["disabled"].(bool); v {
			ops = append(ops, theme.Op{Op: "remove", File: in.Template, Path: p})
		}
	}
	if len(ops) == 0 {
		return nil, badInput("Nothing to change: give settings or hidden.")
	}
	return tc.apply(ops)
}

// findBlock finds a block anywhere in a section by id; path is the ids down to it.
func findBlock(parent map[string]any, id string, path []string) ([]string, map[string]any) {
	blocks, _ := parent["blocks"].(map[string]any)
	for k, v := range blocks {
		b, _ := v.(map[string]any)
		if k == id {
			return append(path, k), b
		}
		if p, found := findBlock(b, id, append(path, k)); found != nil {
			return p, found
		}
	}
	return nil, nil
}

func moveSection(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template  string `json:"template"`
		SectionID string `json:"section_id"`
		Position  int    `json:"position"`
	}](raw)
	if err != nil {
		return nil, err
	}
	d, err := tc.doc(in.Template)
	if err != nil {
		return nil, err
	}
	_, order, err := sectionOf(d, in.SectionID)
	if err != nil {
		return nil, err
	}
	from := indexOf(order, in.SectionID)
	if from < 0 || in.Position < 0 || in.Position >= len(order) {
		return nil, badInput("Position must be between 0 and %d.", len(order)-1)
	}
	if from == in.Position {
		return map[string]any{"ok": true, "note": "Already there."}, nil
	}
	return tc.apply([]theme.Op{{Op: "move", File: in.Template, From: fmt.Sprintf("/order/%d", from), Path: fmt.Sprintf("/order/%d", in.Position)}})
}

func removeSection(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template  string `json:"template"`
		SectionID string `json:"section_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	d, err := tc.doc(in.Template)
	if err != nil {
		return nil, err
	}
	_, order, err := sectionOf(d, in.SectionID)
	if err != nil {
		return nil, err
	}
	var ops []theme.Op
	if i := indexOf(order, in.SectionID); i >= 0 {
		ops = append(ops, theme.Op{Op: "remove", File: in.Template, Path: fmt.Sprintf("/order/%d", i)})
	}
	ops = append(ops, theme.Op{Op: "remove", File: in.Template, Path: ptr("sections", in.SectionID)})
	return tc.apply(ops)
}

func addBlock(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template  string         `json:"template"`
		SectionID string         `json:"section_id"`
		Type      string         `json:"type"`
		Settings  map[string]any `json:"settings"`
		Position  *int           `json:"position"`
	}](raw)
	if err != nil {
		return nil, err
	}
	d, err := tc.doc(in.Template)
	if err != nil {
		return nil, err
	}
	sec, _, err := sectionOf(d, in.SectionID)
	if err != nil {
		return nil, err
	}
	if in.Settings == nil {
		in.Settings = map[string]any{}
	}
	id := newID(in.Type)
	base := []string{"sections", in.SectionID}
	var ops []theme.Op
	order, hasOrder := sec["block_order"].([]any)
	if !hasOrder {
		blocks, _ := sec["blocks"].(map[string]any)
		existing := sortedKeys(blocks) // the storefront's order when there's no block_order
		ops = append(ops, theme.Op{Op: "set", File: in.Template, Path: ptr(append(base, "block_order")...), Value: mustJSON(existing)})
		order = make([]any, len(existing))
	}
	if _, ok := sec["blocks"].(map[string]any); !ok {
		ops = append(ops, theme.Op{Op: "set", File: in.Template, Path: ptr(append(base, "blocks")...), Value: mustJSON(map[string]any{})})
	}
	ops = append(ops, theme.Op{Op: "set", File: in.Template, Path: ptr(append(base, "blocks", id)...),
		Value: mustJSON(map[string]any{"type": in.Type, "settings": in.Settings})})
	pos := "-"
	if in.Position != nil && *in.Position >= 0 && *in.Position < len(order) {
		pos = fmt.Sprint(*in.Position)
	}
	ops = append(ops, theme.Op{Op: "add", File: in.Template, Path: ptr(append(base, "block_order")...) + "/" + pos, Value: mustJSON(id)})
	res, err := tc.apply(ops)
	if err != nil {
		return nil, err
	}
	return map[string]any{"saved": res, "block_id": id}, nil
}

func removeBlock(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Template  string `json:"template"`
		SectionID string `json:"section_id"`
		BlockID   string `json:"block_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	d, err := tc.doc(in.Template)
	if err != nil {
		return nil, err
	}
	sec, _, err := sectionOf(d, in.SectionID)
	if err != nil {
		return nil, err
	}
	blocks, _ := sec["blocks"].(map[string]any)
	if blocks[in.BlockID] == nil {
		return nil, badInput("Section %q has no top-level block %q.", in.SectionID, in.BlockID)
	}
	var ops []theme.Op
	if order, ok := sec["block_order"].([]any); ok {
		if i := indexOf(order, in.BlockID); i >= 0 {
			ops = append(ops, theme.Op{Op: "remove", File: in.Template, Path: ptr("sections", in.SectionID, "block_order") + fmt.Sprintf("/%d", i)})
		}
	}
	ops = append(ops, theme.Op{Op: "remove", File: in.Template, Path: ptr("sections", in.SectionID, "blocks", in.BlockID)})
	return tc.apply(ops)
}

var reSectionName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+){0,5}$`)

func createCustomSection(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Name   string `json:"name"`
		Liquid string `json:"liquid"`
	}](raw)
	if err != nil {
		return nil, err
	}
	name := strings.TrimPrefix(in.Name, "ai-")
	if !reSectionName.MatchString(name) {
		return nil, badInput("Use a short name of lowercase words joined by hyphens.")
	}
	path := "sections/ai-" + name + ".liquid"
	locales, err := tc.s.themeLocales(tc)
	if err != nil {
		return nil, err
	}
	issues := validate.Section(path, in.Liquid, locales)
	if errs := validate.Errors(issues); len(errs) > 0 {
		tc.lastValidationFailed = true
		return map[string]any{"saved": false, "path": path, "check": issuesText(issues)}, nil
	}
	if _, err := tc.s.Themes.WriteFile(tc.ctx, *tc.themeID, path, []byte(in.Liquid)); err != nil {
		return nil, err
	}
	if err := tc.s.inStore(tc.ctx, func(tx db.TenantTx) error {
		return recordNewFile(tc.ctx, tx, tc.csID, path, in.Liquid, sectionTitle(in.Liquid, name))
	}); err != nil {
		return nil, err
	}
	return map[string]any{"saved": true, "path": path, "type": "ai-" + name,
		"note": "Saved as a new section file (not on any page yet). Now place it with add_section, type ai-" + name + "."}, nil
}

func sectionTitle(src, fallback string) string {
	if sch, _ := themepkg.ParseSchema("sections/x.liquid", []byte(src)); sch != nil && sch.Name != "" {
		return sch.Name
	}
	return fallback
}

func setLocaleStrings(tc *toolCtx, raw json.RawMessage) (any, error) {
	in, err := decode[struct {
		Strings []struct {
			Key string  `json:"key"`
			EN  *string `json:"en"`
			AR  *string `json:"ar"`
		} `json:"strings"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(in.Strings) == 0 || len(in.Strings) > 50 {
		return nil, badInput("Give between 1 and 50 strings.")
	}
	locales, err := tc.s.themeLocales(tc)
	if err != nil {
		return nil, err
	}
	var issues []validate.Issue
	var recs []contentRec
	for _, st := range in.Strings {
		before, ok := locales["en"][st.Key]
		if !ok {
			return nil, badInput("The theme has no string %q; get_locale_strings lists them.", st.Key)
		}
		if st.EN != nil {
			v := validate.Value{Field: "title", Locale: "en", Text: *st.EN, Ref: st.Key}
			issues = append(issues, validate.Language(v)...)
			recs = append(recs, contentRec{Target{Resource: "theme_locale", ID: tc.themeID.String(), Field: st.Key}, "Theme text " + st.Key, before, *st.EN})
		}
		if st.AR != nil {
			if !contains(tc.profile.Languages, "ar") {
				return nil, badInput("The store doesn't publish Arabic, so Arabic strings can't be set.")
			}
			v := validate.Value{Field: "title", Locale: "ar", Text: *st.AR, Ref: st.Key}
			issues = append(issues, validate.Language(v)...)
			recs = append(recs, contentRec{Target{Resource: "theme_strings", ID: tc.themeID.String(), Field: st.Key, Locale: "ar"}, "Theme text " + st.Key, locales["ar"][st.Key], *st.AR})
		}
	}
	if len(validate.Errors(issues)) > 0 {
		tc.lastValidationFailed = true
		return issuesText(issues), nil
	}
	if err := tc.record(recs); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "strings": len(recs), "note": "Held in the changes; they go live when the merchant applies."}, nil
}

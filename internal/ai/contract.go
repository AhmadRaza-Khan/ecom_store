package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// The theme contract summary is generated from the theme itself (brief
// section 3), so it can't drift: templates, section types with their
// settings and presets, theme blocks, theme settings (the tokens), and
// the rules every change must keep. It's stable for a theme version, so it
// sits in the cached prompt prefix.

func settingLine(st themepkg.Setting) string {
	if st.ID == "" {
		return ""
	}
	l := st.ID + ":" + st.Type
	var opts []string
	for _, o := range st.Options {
		opts = append(opts, fmt.Sprint(o.Value))
	}
	if len(opts) > 0 {
		l += "[" + strings.Join(opts, "|") + "]"
	}
	if st.Min != nil && st.Max != nil {
		l += fmt.Sprintf("(%v..%v)", *st.Min, *st.Max)
	}
	return l
}

func settingsList(ss []themepkg.Setting) string {
	var parts []string
	for _, st := range ss {
		if l := settingLine(st); l != "" {
			parts = append(parts, l)
		}
	}
	return strings.Join(parts, ", ")
}

// contract builds the summary for a theme.
func (s *Service) contract(ctx context.Context, themeID uuid.UUID) (string, theme.EditorState, error) {
	st, err := s.Themes.State(ctx, themeID, "")
	if err != nil {
		return "", st, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Theme %q (version %d). Storefront languages in the theme: %s.\n", st.Theme.Name, st.Theme.Version, strings.Join(st.Locales, ", "))
	b.WriteString("\nTemplates (JSON templates hold section instances; edit them with the section tools):\n")
	for _, t := range st.Templates {
		if t.JSON {
			fmt.Fprintf(&b, "- %s\n", t.Path)
		}
	}
	fmt.Fprintf(&b, "Section groups (header/footer areas, edited like templates): %s\n", strings.Join(groupPaths(st.Groups), ", "))

	b.WriteString("\nSection types (type: name; settings id:type[options](range); blocks; presets):\n")
	for _, name := range sortedKeys(st.Sections) {
		sch := st.Sections[name]
		if sch == nil || len(sch.Presets) == 0 && !strings.HasPrefix(name, "main-") {
			continue // not addable and not a template's main section
		}
		var blocks []string
		for _, bd := range sch.Blocks {
			blocks = append(blocks, bd.Type)
		}
		var presets []string
		for _, p := range sch.Presets {
			presets = append(presets, p.Name)
		}
		fmt.Fprintf(&b, "- %s: %q; settings: %s", name, sch.Name, settingsList(sch.Settings))
		if len(blocks) > 0 {
			fmt.Fprintf(&b, "; blocks: %s", strings.Join(blocks, ", "))
		}
		if len(presets) > 0 {
			fmt.Fprintf(&b, "; presets: %s", strings.Join(presets, " / "))
		}
		if sch.MaxBlocks > 0 {
			fmt.Fprintf(&b, "; max_blocks %d", sch.MaxBlocks)
		}
		b.WriteString("\n")
	}
	b.WriteString("\nTheme blocks (@theme blocks, usable in sections that accept them):\n")
	for _, name := range sortedKeys(st.Blocks) {
		sch := st.Blocks[name]
		if sch == nil {
			continue
		}
		fmt.Fprintf(&b, "- %s: %q; settings: %s\n", name, sch.Name, settingsList(sch.Settings))
	}

	var groups []struct {
		Name     string             `json:"name"`
		Settings []themepkg.Setting `json:"settings"`
	}
	_ = json.Unmarshal(st.SettingsSchema, &groups)
	b.WriteString("\nTheme settings (the design tokens: colours, fonts, spacing; values live in config/settings_data.json \"current\"):\n")
	for _, g := range groups {
		if l := settingsList(g.Settings); l != "" {
			fmt.Fprintf(&b, "- %s: %s\n", g.Name, l)
		}
	}
	var data struct {
		Presets map[string]json.RawMessage `json:"presets"`
	}
	_ = json.Unmarshal(st.Files["config/settings_data.json"], &data)
	if len(data.Presets) > 0 {
		fmt.Fprintf(&b, "Theme presets (apply_preset): %s\n", strings.Join(sortedKeys(data.Presets), ", "))
	}
	return b.String(), st, nil
}

func groupPaths(gs []string) []string {
	out := make([]string, len(gs))
	for i, g := range gs {
		out[i] = "sections/" + g + ".json"
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// effectiveSettings is what the storefront uses: the schema's defaults,
// then the named preset (when "current" names one), then current values.
func effectiveSettings(schema json.RawMessage, data []byte) map[string]any {
	out := map[string]any{}
	var groups []struct {
		Settings []themepkg.Setting `json:"settings"`
	}
	_ = json.Unmarshal(schema, &groups)
	for _, g := range groups {
		for _, st := range g.Settings {
			if st.ID != "" && st.Default != nil {
				out[st.ID] = st.Default
			}
		}
	}
	var d struct {
		Current any                       `json:"current"`
		Presets map[string]map[string]any `json:"presets"`
	}
	_ = json.Unmarshal(data, &d)
	switch c := d.Current.(type) {
	case string:
		for k, v := range d.Presets[c] {
			out[k] = v
		}
	case map[string]any:
		for k, v := range c {
			out[k] = v
		}
	}
	return out
}

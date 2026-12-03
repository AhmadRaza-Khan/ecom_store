package render

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/osteele/liquid"

	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// compiled is one theme version prepared for rendering: parsed templates
// (lazily, once), schemas, merged settings and locales. Cached in memory per
// theme version (specs 17 §3 layer D).
type compiled struct {
	id      uuid.UUID
	version int
	name    string
	files   themepkg.Files
	assets  map[string]string // assets/x → sha (cache busting)

	mu      *sync.Mutex // shared with design-mode overlays (same Liquid files)
	tpls    map[string]*liquid.Template
	tplErrs map[string]error
	schemas map[string]*themepkg.Schema

	settingsDefs []themepkg.Setting
	settings     map[string]any
	locales      map[string]map[string]any // "en" → storefront strings
	defaultLang  string
	manifest     themepkg.Manifest
	apps         *themepkg.AppLayer // installed apps' blocks and embeds (specs-v2/43)
}

func compile(snap theme.Snapshot, assets map[string]string) *compiled {
	c := &compiled{id: snap.ID, version: snap.Version, name: snap.Name, files: snap.Files, assets: assets, mu: &sync.Mutex{},
		tpls: map[string]*liquid.Template{}, tplErrs: map[string]error{}, schemas: map[string]*themepkg.Schema{},
		locales: map[string]map[string]any{}, defaultLang: "en"}
	_ = json.Unmarshal(snap.Files["theme.json"], &c.manifest)
	// settings_schema.json: [{name, settings: [...]}, ...]
	var groups []struct {
		Name     string             `json:"name"`
		Settings []themepkg.Setting `json:"settings"`
	}
	_ = json.Unmarshal(snap.Files["config/settings_schema.json"], &groups)
	for _, g := range groups {
		c.settingsDefs = append(c.settingsDefs, g.Settings...)
	}
	c.settings = themepkg.Defaults(c.settingsDefs)
	var data struct {
		Current any                       `json:"current"`
		Presets map[string]map[string]any `json:"presets"`
	}
	if json.Unmarshal(snap.Files["config/settings_data.json"], &data) == nil {
		cur, _ := data.Current.(map[string]any)
		if name, ok := data.Current.(string); ok {
			cur = data.Presets[name]
		}
		for k, v := range cur {
			if k != "sections" && k != "content_for_index" && k != "blocks" {
				c.settings[k] = v
			}
		}
	}
	for p, b := range snap.Files {
		if !strings.HasPrefix(p, "locales/") || strings.HasSuffix(p, ".schema.json") || strings.HasSuffix(p, ".content.json") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(p, "locales/"), ".json")
		lang := strings.TrimSuffix(name, ".default")
		var m map[string]any
		if json.Unmarshal(b, &m) == nil {
			c.locales[strings.ToLower(lang)] = m
			if strings.HasSuffix(name, ".default") {
				c.defaultLang = strings.ToLower(lang)
			}
		}
	}
	return c
}

// overlay is the theme with the editor draft's JSON files on top (design
// mode). Liquid files are unchanged, so parsed templates and schemas are
// shared with the cached theme.
func (c *compiled) overlay(draft map[string][]byte) *compiled {
	files := make(map[string][]byte, len(c.files)+len(draft))
	for p, b := range c.files {
		files[p] = b
	}
	for p, b := range draft {
		files[p] = b
	}
	o := compile(theme.Snapshot{ID: c.id, Version: c.version, Name: c.name, Files: files}, c.assets)
	o.mu, o.tpls, o.tplErrs, o.schemas = c.mu, c.tpls, c.tplErrs, c.schemas
	o.apps = c.apps
	return o
}

// template returns a parsed file (cached), or nil if it doesn't exist.
func (c *compiled) template(path string) (*liquid.Template, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.tpls[path]; ok {
		return t, nil
	}
	if err, ok := c.tplErrs[path]; ok {
		return nil, err
	}
	src, ok := c.files[path]
	if !ok {
		return nil, nil
	}
	t, err := Parse(path, src)
	if err != nil {
		c.tplErrs[path] = err
		return nil, err
	}
	c.tpls[path] = t
	return t, nil
}

func (c *compiled) has(path string) bool {
	_, ok := c.files[path]
	return ok
}

// schema returns a section's, block's or custom page's schema (cached).
func (c *compiled) schema(path string) *themepkg.Schema {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.schemas[path]; ok {
		return s
	}
	s, _ := themepkg.ParseSchema(path, c.files[path])
	if s == nil {
		s = &themepkg.Schema{}
	}
	c.schemas[path] = s
	return s
}

// jsonTemplate parses templates/*.json and section groups.
func (c *compiled) jsonTemplate(path string) *themepkg.Template {
	src, ok := c.files[path]
	if !ok {
		return nil
	}
	t, _ := themepkg.ParseTemplate(path, src)
	return t
}

// ---------- cache ----------

type themeCache struct {
	mu sync.Mutex
	m  map[uuid.UUID]*compiled
}

const maxCachedThemes = 200

func (tc *themeCache) get(id uuid.UUID, version int) *compiled {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if c, ok := tc.m[id]; ok && c.version == version {
		return c
	}
	return nil
}

func (tc *themeCache) put(c *compiled) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if len(tc.m) >= maxCachedThemes {
		for k := range tc.m { // random eviction is enough at this size
			delete(tc.m, k)
			break
		}
	}
	tc.m[c.id] = c
}

func sanitize(s string) string { return catalog.SanitizeHTML(s) }

package themepkg

import (
	"encoding/json"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"

	themes "github.com/sooquna/sooquna/themes"
)

func sahil(t *testing.T) Files { return library(t, "sahil") }

func library(t *testing.T, name string) Files {
	t.Helper()
	f := Files{}
	assert.NoError(t, fs.WalkDir(themes.FS, name, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(themes.FS, p)
			f[p[len(name+"/"):]] = b
		}
		return err
	}))
	return f
}

// Every first-party theme's own templates pass the editor's value checks:
// the editor re-checks a whole file on each change, so one bad value there
// refuses every edit to that page (a drag snaps back).
func TestLibraryValuesValid(t *testing.T) {
	dirs, err := fs.ReadDir(themes.FS, ".")
	assert.NoError(t, err)
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		t.Run(d.Name(), func(t *testing.T) {
			f := library(t, d.Name())
			for _, p := range f.Paths() {
				if IsEditorFile(p) {
					assert.Empty(t, CheckValues(f, p), p)
				}
			}
			// Every preset, as a merchant who picks it would save it.
			var data struct {
				Presets map[string]map[string]any `json:"presets"`
			}
			assert.NoError(t, json.Unmarshal(f["config/settings_data.json"], &data))
			for name, preset := range data.Presets {
				g := Files{}
				for k, v := range f {
					g[k] = v
				}
				g["config/settings_data.json"], _ = json.Marshal(map[string]any{"current": preset, "presets": data.Presets})
				assert.Empty(t, CheckValues(g, "config/settings_data.json"), "preset %s", name)
			}
		})
	}
}

// Values a crafted request could send are refused.
func TestCheckValuesRejects(t *testing.T) {
	f := sahil(t)
	for name, doc := range map[string]string{
		"unknown setting":   `{"sections":{"x":{"type":"rich-text","settings":{"nope":1}}},"order":["x"]}`,
		"script link":       `{"sections":{"x":{"type":"announcement-bar","blocks":{"a":{"type":"announcement","settings":{"link":"javascript:alert(1)"}}}}},"order":["x"]}`,
		"protocol-relative": `{"sections":{"x":{"type":"announcement-bar","blocks":{"a":{"type":"announcement","settings":{"link":"//evil.example"}}}}},"order":["x"]}`,
		"bad block type":    `{"sections":{"x":{"type":"footer","blocks":{"b":{"type":"slide"}}}},"order":["x"]}`,
	} {
		f["templates/page.test.json"] = []byte(doc)
		assert.NotEmpty(t, CheckValues(f, "templates/page.test.json"), name)
	}
	f["templates/page.test.json"] = []byte(`{"sections":{"x":{"type":"announcement-bar","blocks":{"a":{"type":"announcement","settings":{"link":{"type":"custom_page","name":"size-guide"}}}}}},"order":["x"]}`)
	assert.Empty(t, CheckValues(f, "templates/page.test.json"), "a typed link is fine")
	n := 300.0
	assert.Error(t, CheckValue(Setting{Type: "range", Min: new(float64), Max: &n}, 301.0))
	assert.Error(t, CheckValue(Setting{Type: "select", Options: []SettingOption{{Value: "a"}}}, "b"))
	assert.Error(t, CheckValue(Setting{Type: "color"}, "red;background:url(x)"))
	assert.Error(t, CheckValue(Setting{Type: "url"}, map[string]any{"type": "product", "id": "not-a-uuid"}))
	assert.NoError(t, CheckValue(Setting{Type: "url"}, map[string]any{"type": "custom_page", "name": "size-guide"}))
	assert.NoError(t, CheckValue(Setting{Type: "url"}, "/collections/all"))
}

package render

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/theme/spec"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Tags the Liquid library defines, and tags the preprocessor rewrites
// (engine.go), that themes can use alongside addTags.
var (
	standardTags     = []string{"assign", "break", "capture", "case", "comment", "continue", "cycle", "for", "if", "raw", "tablerow", "unless"}
	preprocessedTags = []string{"liquid", "echo", "schema", "doc"}
)

func specNames[T any](l []T, name func(T) string) map[string]bool {
	out := map[string]bool{}
	for _, it := range l {
		out[name(it)] = true
	}
	return out
}

func registered(m interface{ Range(func(k, v any) bool) }) []string {
	var out []string
	m.Range(func(k, _ any) bool {
		if name := k.(string); !strings.HasPrefix(name, "__") {
			out = append(out, name)
		}
		return true
	})
	sort.Strings(out)
	return out
}

// Same set both ways: nothing undocumented, nothing documented that
// themes can't use.
func assertSameSet(t *testing.T, kind string, code []string, listed map[string]bool) {
	t.Helper()
	for _, n := range code {
		assert.True(t, listed[n], "%s %q isn't in internal/theme/spec", kind, n)
	}
	for n := range listed {
		assert.True(t, slices.Contains(code, n), "%s %q is in internal/theme/spec but themes can't use it", kind, n)
	}
}

func TestLiquidSpecCoversFilters(t *testing.T) {
	newEngine()
	s, err := spec.Load()
	require.NoError(t, err)
	code := registered(&registeredFilters)
	assert.Greater(t, len(code), 100)
	assertSameSet(t, "filter", code, specNames(s.Filters, func(e spec.Entry) string { return e.Name }))
}

func TestLiquidSpecCoversTags(t *testing.T) {
	newEngine()
	s, err := spec.Load()
	require.NoError(t, err)
	code := append(append(registered(&registeredTags), standardTags...), preprocessedTags...)
	assertSameSet(t, "tag", code, specNames(s.Tags, func(e spec.Entry) string { return e.Name }))
}

func TestLiquidSpecCoversSettings(t *testing.T) {
	s, err := spec.Load()
	require.NoError(t, err)
	assertSameSet(t, "setting type", themepkg.SettingTypes(), specNames(s.Settings, func(st spec.Setting) string { return st.Type }))
}

// Every global the renderer sets and every kind of object it builds is
// documented (a source scan: globals are set in many places).
func TestLiquidSpecCoversObjects(t *testing.T) {
	s, err := spec.Load()
	require.NoError(t, err)
	listed := specNames(s.Objects, func(o spec.Object) string { return o.Name })
	internal := map[string]bool{"image_url": true} // image_url's result, before image_tag
	res := []*regexp.Regexp{
		regexp.MustCompile(`globals\["([a-z_]+)"\]\s*=`),
		regexp.MustCompile(`\bg\["([a-z_]+)"\]\s*=`),
		regexp.MustCompile(`newObj\("([a-z_]+)"`),
		regexp.MustCompile(`&Obj\{kind: "([a-z_]+)"`),
		regexp.MustCompile(`ctx\.Set\("([a-z_]+)"`), // variables tags set (form, paginate)
	}
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	found := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, re := range res {
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				found[m[1]] = true
			}
		}
	}
	assert.Greater(t, len(found), 30)
	for n := range found {
		if !internal[n] && !strings.HasPrefix(n, "__") {
			assert.True(t, listed[n], "object %q isn't in internal/theme/spec/objects.yaml", n)
		}
	}
	// Bindings handed to files rather than set as globals.
	for _, n := range []string{"content_for_header", "content_for_layout", "forloop", "tablerowloop", "paginate", "section", "block", "closest"} {
		assert.True(t, listed[n], n)
	}
}

// The editor's reference keeps its shape (web/admin code/api.ts).
func TestLiquidSpecEditorShape(t *testing.T) {
	doc := LiquidSpec()
	assert.NotEmpty(t, doc.Tags)
	assert.NotEmpty(t, doc.Objects)
	var appendSyntax, imgURL string
	for _, f := range doc.Filters {
		switch f.Name {
		case "append":
			appendSyntax = f.Syntax
		case "img_url":
			imgURL = f.Deprecated
		}
	}
	assert.Equal(t, "string | append: string", appendSyntax)
	assert.Equal(t, "image_url", imgURL)
}

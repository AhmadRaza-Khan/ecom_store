package render

import (
	"io/fs"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/theme/liquidsyntax"
	"github.com/sooquna/sooquna/themes"
)

// The CLI checks syntax with liquidsyntax, not this renderer: both must
// know the same tags and agree on every file.
func TestSyntaxTagsMatch(t *testing.T) {
	newEngine()
	var code []string
	registeredTags.Range(func(k, _ any) bool { code = append(code, k.(string)); return true })
	sort.Strings(code)
	want := append(append([]string{}, liquidsyntax.Tags...), liquidsyntax.Blocks...)
	sort.Strings(want)
	assert.Equal(t, code, want, "update liquidsyntax.Tags / Blocks")
}

func TestSyntaxCheckAgreesWithParse(t *testing.T) {
	n := 0
	err := fs.WalkDir(themes.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".liquid") {
			return err
		}
		src, err := fs.ReadFile(themes.FS, p)
		require.NoError(t, err)
		_, perr := Parse(p, src)
		assert.Equal(t, perr == nil, liquidsyntax.Check(p, src) == nil, p)
		n++
		return nil
	})
	require.NoError(t, err)
	assert.Greater(t, n, 100)

	for _, src := range []string{
		"{% if x %}", "{% for a in b %}", "{{ x | }}", "{% form 'product' %}", "{% unknowntag %}", "{% include 'x' %}",
		"{% liquid\n if a\n echo b\n %}", "{% liquid\n if a\n echo b\n endif %}", "{% paginate x by 3 %}{% endpaginate %}",
		"{% render 'a', b: 1 %}", "{{ x | money }}", "{{ x | t: count: 2 }}", "{% if x == blank %}y{% endif %}", "{% # note %}",
		"{% capture a %}<b>{% endcapture %}{{ a }}", "{% schema %}{\"name\":1}{% endschema %}", "{{ 'a' | nosuchfilter }}",
	} {
		_, perr := Parse("t.liquid", []byte(src))
		cerr := liquidsyntax.Check("t.liquid", []byte(src))
		assert.Equal(t, perr == nil, cerr == nil, "%q: render %v, check %v", src, perr, cerr)
	}
}

package render

import (
	"testing"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// The Liquid parser and the theme check take whatever a merchant (or an
// uploaded theme) saves: no input may crash them (specs 37 §1).
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		`{{ product.title | upcase }}`,
		`{% if a %}x{% elsif b %}y{% else %}z{% endif %}`,
		`{% for p in collection.products limit: 3 %}{{ forloop.index }}{% endfor %}`,
		`{%- liquid
  assign x = 1 | plus: 2
  echo x
-%}`,
		`{% schema %}{"name":"X","settings":[{"type":"text","id":"t"}]}{% endschema %}`,
		`{% render 'card', product: p %}{% section 'header' %}{% content_for 'blocks' %}`,
		`{% capture c %}{{ 'a' | append: "b" }}{% endcapture %}{{ c }}`,
		`{{`, `{%`, `{% if %}`, `{% for %}`, `{% schema %}{`, "{{ x | t: count: 2 }}", "{% comment %}{% endcomment",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		_, _ = Parse("sections/x.liquid", []byte(src))
		_ = themepkg.CheckFile(themepkg.Files{"sections/x.liquid": []byte(src)}, "sections/x.liquid")
	})
}

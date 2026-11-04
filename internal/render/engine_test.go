package render

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

func testState(t *testing.T, files themepkg.Files) *state {
	t.Helper()
	c := compile(theme.Snapshot{ID: uuid.New(), Version: 1, Name: "Test", Files: files}, map[string]string{"assets/base.css": strings.Repeat("a", 64)})
	r := &Renderer{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	st := &state{r: r, ctx: context.Background(), req: httptest.NewRequestWithContext(context.Background(), "GET", "/?page=2", nil), c: c, styles: map[string]bool{},
		counters: map[string]int{}, sc: tenancy.StoreContext{Name: "Shop", Currency: "QAR", Timezone: "Asia/Qatar"}, lang: "en", preview: true}
	st.l = &loader{ctx: st.ctx, r: r, st: st, products: map[uuid.UUID]*Obj{}, assets: map[uuid.UUID]media.Asset{}}
	st.globals = map[string]any{"settings": st.l.settingsObj(c.settingsDefs, c.settings)}
	return st
}

func render1(t *testing.T, st *state, path string, extra map[string]any) string {
	t.Helper()
	out, err := st.renderFile(path, extra)
	require.NoError(t, err)
	return out
}

func TestEngineBasics(t *testing.T) {
	st := testState(t, themepkg.Files{
		"config/settings_schema.json": []byte(`[{"name":"Colors","settings":[{"type":"color","id":"accent","default":"#ff0000"}]}]`),
		"locales/en.default.json":     []byte(`{"cart":{"count":{"one":"{{ count }} item","other":"{{ count }} items"}},"hello_html":"<b>Hi {{ name }}</b>","plain":"Hi {{ name }}"}`),
		"locales/ar.json":             []byte(`{"cart":{"count":{"zero":"لا منتجات","one":"منتج واحد","two":"منتجان","few":"{{ count }} منتجات","many":"{{ count }} منتجاً","other":"{{ count }} منتج"}}}`),
		"snippets/card.liquid":        []byte(`<p>{{ title }}|{{ product.title }}|{{ settings.accent }}</p>`),
		"templates/x.liquid": []byte(`{{ evil }}|{{ evil | safe }}|{{ product.description }}|{{ product.description | strip_html }}
{%- liquid
  assign n = product.variants | size
  echo n
-%}
{% for v in product.variants %}[{{ v.title | upcase }}]{% endfor %}
{{ 'cart.count' | t: count: 3 }}|{{ 'hello_html' | t: name: '<i>' }}|{{ 'plain' | t: name: '<i>' }}
{% render 'card', title: 'T' %}
{{ 1500 | money }}|{{ 1500 | money_without_trailing_zeros }}|{{ 1234567 | money_with_currency }}
{{ 'base.css' | asset_url }}
{{ product | json }}
obj:{{ product }}|{% if evil != blank %}notblank{% endif %}|{% if nothing == blank and empty_list == empty %}blank{% endif %}`),
	})
	product := newObj("product", "Shirt", map[string]any{"id": "1", "title": "Shirt <b>", "description": html("<p>Soft &amp; warm</p>"),
		"variants": []any{newObj("variant", "S", map[string]any{"title": "s"}), newObj("variant", "M", map[string]any{"title": "m"})}})
	out := render1(t, st, "templates/x.liquid", map[string]any{"evil": "<script>x</script>", "product": product, "nothing": "  ", "empty_list": []any{}})
	assert.Contains(t, out, "obj:Shirt|notblank|blank", "objects print as their name; blank and empty work")
	assert.Contains(t, out, "&lt;script&gt;x&lt;/script&gt;|&lt;script&gt;x&lt;/script&gt;", "output is escaped; safe can't bypass it")
	assert.Contains(t, out, "<p>Soft &amp; warm</p>|Soft &amp;amp; warm", "trusted HTML passes; filters get the text")
	assert.Contains(t, out, "2")
	assert.Contains(t, out, "[S][M]")
	assert.Contains(t, out, "3 items|<b>Hi <i></b>|Hi &amp;lt;i&amp;gt;")
	assert.Contains(t, out, "<p>T||#ff0000</p>", "render: isolated scope with globals")
	assert.Contains(t, out, "QAR 15.00|QAR 15|QAR 12,345.67")
	assert.Contains(t, out, "/assets/base.css?v=aaaaaaaaaaaa")
	assert.Contains(t, out, `"title":"Shirt \u003cb\u003e"`, "json can't break out of a <script>")

	st.lang = "ar"
	ar := render1(t, st, "templates/x.liquid", map[string]any{"product": product})
	assert.Contains(t, ar, "3 منتجات", "Arabic plural rules")
}

func TestSectionsAndBlocks(t *testing.T) {
	st := testState(t, themepkg.Files{
		"config/settings_schema.json": []byte(`[]`),
		"sections/hero.liquid": []byte(`<h1>{{ section.settings.heading }}</h1>{% for block in section.blocks %}<i>{{ block.type }}:{{ block.settings.label }}</i>{% endfor %}{% content_for 'blocks' %}
{% schema %}{"name":"Hero","tag":"section","class":"hero","settings":[{"type":"text","id":"heading","default":"Welcome"}],
"blocks":[{"type":"button","name":"Button","settings":[{"type":"text","id":"label","default":"Go"}]},{"type":"@theme"}]}{% endschema %}`),
		"blocks/badge.liquid":  []byte(`<b {{ block.sooquna_attributes }}>{{ block.settings.text }}</b>{% schema %}{"name":"Badge","settings":[{"type":"text","id":"text","default":"New"}]}{% endschema %}`),
		"templates/index.json": []byte(`{"sections":{"main":{"type":"hero","settings":{"heading":"Hi"},"blocks":{"b1":{"type":"button"},"b2":{"type":"badge","settings":{"text":"Sale"}},"b3":{"type":"button","disabled":true}},"block_order":["b1","b2","b3"]}},"order":["main"],"wrapper":"main.page#content"}`),
	})
	out := st.renderTemplate("templates/index.json")
	assert.Contains(t, out, `<main class="page" id="content"><section id="sooquna-section-template--main" class="sooquna-section hero"><h1>Hi</h1>`)
	assert.Contains(t, out, "<i>button:Go</i><i>badge:</i>")
	assert.NotContains(t, out, "b3")
	assert.Contains(t, out, `<b data-block-id="b2">Sale</b>`)
}

func TestThemeCheckReportsLines(t *testing.T) {
	probs := themepkg.CheckFile(themepkg.Files{"sections/x.liquid": []byte("<div>\n{% if %}\n</div>")}, "sections/x.liquid")
	require.NotEmpty(t, probs)
	assert.Contains(t, probs[0].Error(), "sections/x.liquid")
	probs = themepkg.CheckFile(themepkg.Files{"sections/y.liquid": []byte("a\nb\n{% schema %}\n{\"name\": \"Y\",,}\n{% endschema %}")}, "sections/y.liquid")
	require.NotEmpty(t, probs)
	assert.Equal(t, 4, probs[0].Line, "%v", probs)
}

// Trusted HTML that a filter hands back unchanged stays trusted (themes
// write `img | image_tag: alt: a | default: b`, which defaults the whole
// tag); text never becomes trusted that way.
func TestPassThroughFiltersKeepTrustedHTML(t *testing.T) {
	st := testState(t, themepkg.Files{"templates/x.liquid": []byte(`{{ tag | default: 'none' }}|{{ evil | default: 'none' }}|{{ tag | append: '!' }}`)})
	out := render1(t, st, "templates/x.liquid", map[string]any{"tag": html(`<img src="a.jpg" alt="">`), "evil": "<img src=x onerror=alert(1)>"})
	assert.Equal(t, `<img src="a.jpg" alt="">|&lt;img src=x onerror=alert(1)&gt;|&lt;img src=&#34;a.jpg&#34; alt=&#34;&#34;&gt;!`, out)
}

// Captured markup prints as markup; comparisons on captures still work;
// untrusted values that only look like a capture stay escaped.
func TestCaptureOutputsMarkup(t *testing.T) {
	st := testState(t, themepkg.Files{"templates/x.liquid": []byte(`{%- capture pills -%}<a href="/x">{{ label }}</a>{%- endcapture -%}
{{- pills -}}|{%- capture word -%}abc{%- endcapture -%}{% if word == 'abc' %}eq{% endif %}|{{ evil }}|{{ pills | strip_html }}`)})
	out := render1(t, st, "templates/x.liquid", map[string]any{"label": "<b>", "evil": "<i>x</i>"})
	assert.Equal(t, `<a href="/x">&lt;b&gt;</a>|eq|&lt;i&gt;x&lt;/i&gt;|&amp;lt;b&amp;gt;`, out, "filters get text, as elsewhere")
}

// format_address prints the regional fields on their own line, in the
// page's language.
func TestFormatAddressRegional(t *testing.T) {
	st := testState(t, themepkg.Files{"templates/a.liquid": []byte(`{{ addr | format_address }}`)})
	addr := map[string]any{"name": "Noor Hassan", "address1": "Al Sadd", "city": "Doha", "country": "Qatar", "country_code": "QA",
		"extra": map[string]any{"zone": "38", "street": "950", "building": "12"}}
	assert.Equal(t, "Noor Hassan<br>Al Sadd<br>Zone 38, Street 950, Building 12<br>Doha<br>Qatar", render1(t, st, "templates/a.liquid", map[string]any{"addr": addr}))
	st.lang = "ar"
	assert.Contains(t, render1(t, st, "templates/a.liquid", map[string]any{"addr": addr}), "منطقة 38, شارع 950, مبنى 12")
	delete(addr, "extra")
	assert.Equal(t, "Noor Hassan<br>Al Sadd<br>Doha<br>Qatar", render1(t, st, "templates/a.liquid", map[string]any{"addr": addr}), "no regional fields: as before")
}

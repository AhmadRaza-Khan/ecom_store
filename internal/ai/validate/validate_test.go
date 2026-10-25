package validate

import (
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
)

var locales = Locales{
	"en": {"sections.ai_offers.note": "Offers end at Eid", "sections.ai_offers.view": "View"},
	"ar": {"sections.ai_offers.note": "تنتهي العروض في العيد", "sections.ai_offers.view": "عرض"},
}

func codes(is []Issue) []string {
	var out []string
	for _, i := range is {
		if !slices.Contains(out, i.Code) {
			out = append(out, i.Code)
		}
	}
	slices.Sort(out)
	return out
}

func fixture(t *testing.T, name string) string {
	b, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(b)
}

func TestGoodSectionPasses(t *testing.T) {
	is := Section("sections/ai-ramadan-offers.liquid", fixture(t, "good_section.liquid"), locales)
	assert.Empty(t, Errors(is), "%v", is)
}

func TestBadSectionIsBlocked(t *testing.T) {
	is := Section("sections/ai-offers.liquid", fixture(t, "bad_section.liquid"), locales)
	got := codes(Errors(is))
	for _, want := range []string{"raw_color", "physical_property", "external_resource", "forbidden_tag", "inline_handler",
		"hardcoded_string", "missing_locale_key", "price_format", "hardcoded_currency", "dead_setting", "undefined_setting", "schema"} {
		assert.Contains(t, got, want)
	}
	assert.Contains(t, codes(is), "fixed_width", "900px scrolls sideways on a phone")
}

func TestSectionPathAndSyntax(t *testing.T) {
	assert.Equal(t, []string{"bad_path"}, codes(Section("snippets/x.liquid", "x", locales)))
	is := Section("sections/ai-x.liquid", "{% if %}{% schema %}{\"name\":\"X\",\"presets\":[{\"name\":\"X\"}]}{% endschema %}", locales)
	assert.Contains(t, codes(is), "liquid_syntax")
	assert.Contains(t, codes(Section("sections/ai-y.liquid", "<p>{{ 'a' | t }}</p>", locales)), "schema", "a section needs a schema")
}

func TestLogicalCSSIsFine(t *testing.T) {
	css := `.a { margin-inline-start: 1rem; inset-inline-end: 0; text-align: start; color: var(--c); background: color-mix(in srgb, var(--a) 50%, transparent); }`
	assert.Empty(t, CSS("x", css, 0, css))
}

func TestFacts(t *testing.T) {
	cfg := aiconfig.Default().Content
	v := Value{Field: "body_html", Locale: "en", Text: "<p>Soft linen. Free shipping and cash on delivery. Rated 4.9 stars by 2,000 reviews!</p>"}
	_, is := Field(v, cfg, Facts{})
	assert.ElementsMatch(t, []string{"claim_fake_reviews", "claim_free_shipping", "claim_cod"}, codes(is))

	_, is = Field(v, cfg, Facts{Payments: []string{"cod"}, FreeShipping: true})
	assert.Equal(t, []string{"claim_fake_reviews"}, codes(is), "configured methods may be mentioned; reviews never")

	_, is = Field(Value{Field: "body_html", Locale: "en", Text: "<p>Award-winning embroidery.</p>"}, cfg, Facts{Source: "Our award-winning embroidery team"})
	assert.Empty(t, is, "the merchant's own claim stays")

	_, is = Field(Value{Field: "body_html", Locale: "ar", Text: "<p>عباية من الكتان. الدفع عند الاستلام. آخر 3 قطع!</p>"}, cfg, Facts{})
	assert.ElementsMatch(t, []string{"claim_cod", "claim_urgency"}, codes(is))
}

func TestLengthsLanguageHandles(t *testing.T) {
	cfg := aiconfig.Default().Content
	_, is := Field(Value{Field: "seo_title", Locale: "en", Text: "Embroidered linen abaya for warm evenings in Doha | Layla Abayas Store Qatar"}, cfg, Facts{})
	assert.Equal(t, []string{"too_long"}, codes(is))
	_, is = Field(Value{Field: "seo_title", Locale: "en", Text: "Abaya"}, cfg, Facts{})
	assert.Equal(t, []string{"too_short"}, codes(is))
	assert.Empty(t, Errors(is), "short is a warning")
	_, is = Field(Value{Field: "seo_description", Locale: "ar", Text: "A linen abaya in English where Arabic belongs, written in the wrong language entirely."}, cfg, Facts{})
	assert.Contains(t, codes(is), "wrong_language")
	_, is = Field(Value{Field: "handle", Locale: "en", Text: "Linen Abaya"}, cfg, Facts{})
	assert.Equal(t, []string{"bad_handle"}, codes(is))
	_, is = Field(Value{Field: "handle", Locale: "ar", Text: "عباية-كتان"}, cfg, Facts{})
	assert.Empty(t, is)
	_, is = Field(Value{Field: "title", Locale: "en", Text: "  "}, cfg, Facts{})
	assert.Equal(t, []string{"empty"}, codes(is))
}

func TestHTMLIsSanitised(t *testing.T) {
	clean, is := Field(Value{Field: "body_html", Locale: "en", Text: `<p onclick="x()">Linen <script>alert(1)</script>abaya</p>`}, aiconfig.Default().Content, Facts{})
	assert.NotContains(t, clean, "script")
	assert.NotContains(t, clean, "onclick")
	assert.Contains(t, codes(is), "html_sanitized")
}

func TestDuplicates(t *testing.T) {
	is := Duplicates("meta title", map[string]string{"product:a": "Linen abaya", "product:b": "linen  ABAYA", "product:c": "Silk scarf"})
	require.Len(t, is, 1)
	assert.Equal(t, "product:b", is[0].Field)
}

func TestContrast(t *testing.T) {
	r, ok := Contrast("#000000", "#ffffff")
	assert.True(t, ok)
	assert.InDelta(t, 21, r, 0.01)
	is := SchemeContrast(map[string]any{"scheme_1_text": "#777777", "scheme_1_background": "#888888", "scheme_2_text": "#111111", "scheme_2_background": "#ffffff"})
	require.Len(t, is, 1)
	assert.Contains(t, is[0].Message, "Scheme 1")
}

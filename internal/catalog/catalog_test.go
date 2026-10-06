package catalog

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompileRules(t *testing.T) {
	sql, args, err := CompileRules([]Rule{
		{Column: "title", Relation: "contains", Condition: "50%_off"},
		{Column: "price", Relation: "greater_than", Condition: "12.5"},
		{Column: "tag", Relation: "not_equals", Condition: "Sale"},
		{Column: "metafield", Metafield: "custom.material", Relation: "equals", Condition: "Cotton"},
	}, true, "QAR", []any{"first"})
	require.NoError(t, err)
	assert.Contains(t, sql, " OR ")
	assert.NotContains(t, sql, "50%_off", "values are parameters")
	assert.Equal(t, []any{"first", `50\%\_off`, int64(1250), "sale", "custom", "material", "cotton"}, args)
	assert.True(t, strings.HasPrefix(sql, "(("))

	bad := []Rule{
		{Column: "price", Relation: "contains", Condition: "1"},
		{Column: "price", Relation: "equals", Condition: "abc"},
		{Column: "tag", Relation: "contains", Condition: "x"},
		{Column: "title", Relation: "equals", Condition: ""},
		{Column: "metafield", Metafield: "Bad Key", Relation: "equals", Condition: "x"},
		{Column: "nope", Relation: "equals", Condition: "x"},
		{Column: "price", Relation: "is_empty"},
	}
	for _, r := range bad {
		_, _, err := CompileRules([]Rule{r}, false, "QAR", nil)
		assert.Error(t, err, "%+v", r)
	}
	_, _, err = CompileRules(nil, false, "QAR", nil)
	assert.Error(t, err)
	_, _, err = CompileRules([]Rule{{Column: "price", Relation: "less_than", Condition: "1.234"}}, false, "KWD", nil)
	assert.NoError(t, err, "KWD has 3 decimals")
}

func TestValidateValue(t *testing.T) {
	ctx := context.Background()
	ok := map[string]string{
		"single_line_text":      `"Cotton"`,
		"multi_line_text":       `"a\nb"`,
		"number_integer":        `42`,
		"number_decimal":        `"12.5"`,
		"boolean":               `true`,
		"date":                  `"2026-02-28"`,
		"date_time":             `"2026-02-28T10:00:00+03:00"`,
		"url":                   `"https://example.com"`,
		"color":                 `"#A1B2C3"`,
		"json":                  `{"a": [1, 2]}`,
		"money":                 `{"amount": "12.50", "currency_code": "QAR"}`,
		"weight":                `{"value": 1.5, "unit": "kg"}`,
		"dimension":             `{"value": 20, "unit": "cm"}`,
		"rating":                `{"value": "4.5", "scale_min": "1", "scale_max": "5"}`,
		"rich_text":             `{"type": "root", "children": []}`,
		"product_reference":     `"01a10c9c-4a32-7a66-aaf4-99028291acf7"`,
		"list.single_line_text": `["a", "b"]`,
	}
	for typ, raw := range ok {
		_, err := validateValue(ctx, typ, Validations{}, json.RawMessage(raw), nil)
		assert.NoError(t, err, typ)
	}
	badVals := map[string]string{
		"single_line_text":    `"a\nb"`,
		"number_integer":      `4.2`,
		"number_decimal":      `12.5`,
		"date":                `"2026-02-30"`,
		"url":                 `"javascript:alert(1)"`,
		"color":               `"red"`,
		"money":               `{"amount": "12.555", "currency_code": "QAR"}`,
		"weight":              `{"value": 1, "unit": "stone"}`,
		"rating":              `{"value": "6", "scale_min": "1", "scale_max": "5"}`,
		"rich_text":           `{"type": "doc"}`,
		"product_reference":   `"not-an-id"`,
		"list.number_integer": `[1, "x"]`,
		"boolean":             `null`,
	}
	for typ, raw := range badVals {
		_, err := validateValue(ctx, typ, Validations{}, json.RawMessage(raw), nil)
		assert.Error(t, err, typ)
	}
	min, max := 2.0, 5.0
	_, err := validateValue(ctx, "single_line_text", Validations{Min: &min, Max: &max}, json.RawMessage(`"x"`), nil)
	assert.Error(t, err, "min length")
	_, err = validateValue(ctx, "single_line_text", Validations{Regex: `^[A-Z]{3}$`}, json.RawMessage(`"abc"`), nil)
	assert.Error(t, err, "regex")
	assert.True(t, ValidType("list.product_reference"))
	assert.False(t, ValidType("list.json"))
	assert.False(t, ValidType("html"))
}

func TestSanitizeHTML(t *testing.T) {
	out := SanitizeHTML(`<p dir="rtl" style="text-align: right">مرحبا <a href="https://x.com">x</a></p><iframe src="x"></iframe><a href="javascript:alert(1)">y</a>`)
	assert.Contains(t, out, `dir="rtl"`)
	assert.Contains(t, out, `text-align: right`)
	assert.Contains(t, out, `rel="nofollow noreferrer noopener"`)
	assert.NotContains(t, out, "iframe")
	assert.NotContains(t, out, "javascript")
}

func TestWeights(t *testing.T) {
	g, err := toGrams(1.5, "kg")
	require.NoError(t, err)
	assert.Equal(t, int32(1500), g)
	g, _ = toGrams(1, "lb")
	assert.Equal(t, int32(454), g)
	assert.InDelta(t, 1.0, fromGrams(454, "lb"), 0.01)
	_, err = toGrams(-1, "kg")
	assert.Error(t, err)
	_, err = toGrams(1, "stone")
	assert.Error(t, err)
}

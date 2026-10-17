package i18n

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistry(t *testing.T) {
	assert.Equal(t, "en", Supported[0])
	assert.Contains(t, Supported, "ar")
	assert.Equal(t, "rtl", Dir("ar"))
	assert.Equal(t, "rtl", Dir("ar-QA"))
	assert.Equal(t, "rtl", Dir("he"), "content languages outside the registry")
	assert.Equal(t, "ltr", Dir("fr"))
	assert.Equal(t, "ar", Negotiate("ar-QA", ""))
	assert.Equal(t, "en", Negotiate("xx", ""))
	assert.Equal(t, "ar", Negotiate("", "ar-SA,ar;q=0.9"))
	assert.True(t, Known("en-GB"))
	assert.Equal(t, "fr", Base("fr-CA"))
}

func TestCatalogRules(t *testing.T) {
	ok := fstest.MapFS{
		"l/en.json": {Data: []byte(`{"a": "Hello {name}", "b": "Bye"}`)},
		"l/ar.json": {Data: []byte(`{"a": "مرحبا {name}", "b": "وداعا"}`)},
	}
	c, err := Load(ok, "l")
	require.NoError(t, err)
	assert.Equal(t, "مرحبا Sara", c.T("ar", "a", "name", "Sara"))
	assert.Equal(t, "مرحبا Sara", c.T("ar-QA", "a", "name", "Sara"), "base language")
	assert.Equal(t, "Bye", c.T("fr", "b"), "unknown language: English")
	assert.Equal(t, "zz", c.T("en", "zz"))

	missing := fstest.MapFS{"l/en.json": {Data: []byte(`{"a": "x", "b": "y"}`)}, "l/ar.json": {Data: []byte(`{"a": "س"}`)}}
	_, err = Load(missing, "l")
	assert.ErrorContains(t, err, `missing key "b"`, "required languages are complete")

	extra := fstest.MapFS{"l/en.json": {Data: []byte(`{"a": "x"}`)}, "l/ar.json": {Data: []byte(`{"a": "س", "z": "ز"}`)}}
	_, err = Load(extra, "l")
	assert.ErrorContains(t, err, "not an English key")

	stray := fstest.MapFS{"l/en.json": {Data: []byte(`{"a": "x"}`)}, "l/ar.json": {Data: []byte(`{"a": "س"}`)}, "l/xx.json": {Data: []byte(`{}`)}}
	_, err = Load(stray, "l")
	assert.ErrorContains(t, err, "not in languages.json")
}

func TestTextAndPhrasebook(t *testing.T) {
	assert.Equal(t, "Ville", Text{"en": "City", "fr": "Ville"}.Get("fr-CA"))
	assert.Equal(t, "City", Text{"en": "City", "ar": "المدينة"}.Get("de"))
	p, err := LoadPhrases(fstest.MapFS{"p/ar.json": {Data: []byte(`{"City": "المدينة"}`)}}, "p")
	require.NoError(t, err)
	assert.Equal(t, "المدينة", p.Translate("City", "ar"))
	assert.Equal(t, "", p.Translate("City", "fr"))
	assert.Equal(t, Text{"en": "City", "ar": "المدينة"}, p.Fill(Text{"en": "City"}))
	assert.Equal(t, "مدينة", p.Fill(Text{"en": "City", "ar": "مدينة"})["ar"], "never overwrites")
}

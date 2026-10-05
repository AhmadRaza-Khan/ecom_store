package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"Desert Rose":       "desert-rose",
		"  Ali's   Shop!! ": "alis-shop",
		"Café Élan":         "cafe-elan",
		"--x--":             "x",
		"متجر الورد":        "",
	} {
		got := Slugify(in)
		if want == "" {
			assert.Regexp(t, `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`, got, "Arabic is transliterated to a valid handle: %q", in)
			continue
		}
		assert.Equal(t, want, got, in)
	}
}

func TestHandleProblem(t *testing.T) {
	assert.Empty(t, HandleProblem("desert-rose"))
	assert.Equal(t, "length", HandleProblem("ab"))
	assert.Equal(t, "characters", HandleProblem("Desert_Rose"))
	assert.Equal(t, "characters", HandleProblem("-rose"))
	assert.Equal(t, "reserved", HandleProblem("admin"))
}

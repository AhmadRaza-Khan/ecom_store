package outbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMatching(t *testing.T) {
	b := NewBus()
	b.Subscribe("a", "product.*", nil)
	b.Subscribe("b", "product.deleted", nil)
	b.Subscribe("c", "collection.*", nil)
	names := func(typ string) []string {
		var out []string
		for _, s := range b.matching(typ) {
			out = append(out, s.name)
		}
		return out
	}
	assert.Equal(t, []string{"a"}, names("product.updated"))
	assert.Equal(t, []string{"a", "b"}, names("product.deleted"))
	assert.Equal(t, []string{"c"}, names("collection.created"))
	assert.Empty(t, names("order.created"))
	assert.Panics(t, func() { b.Subscribe("a", "x.*", nil) }, "duplicate subscriber names are a bug")
}

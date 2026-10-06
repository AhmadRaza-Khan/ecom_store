package phone

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalize(t *testing.T) {
	for _, c := range []struct{ in, region, want string }{
		{"+974 5555 1234", "", "+97455551234"},
		{"00974 5555-1234", "SA", "+97455551234"},
		{"5555 1234", "QA", "+97455551234"},
		{"050 123 4567", "SA", "+966501234567"},
		{"+971 50 123 4567", "QA", "+971501234567"},
		{"", "QA", ""},
	} {
		got, err := Normalize(c.in, c.region)
		assert.NoError(t, err, c.in)
		assert.Equal(t, c.want, got, c.in)
	}
	for _, bad := range []string{"12", "hello", "+974 1", "5555 1234"} {
		_, err := Normalize(bad, "")
		assert.ErrorIs(t, err, ErrInvalid, bad)
	}
	assert.Equal(t, "+974 5555 1234", Display("+97455551234"))
}

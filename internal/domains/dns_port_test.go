package domains

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWithDNSPort(t *testing.T) {
	assert.Equal(t, []string{"1.1.1.1:53", "8.8.8.8:5353", "[2606:4700:4700::1111]:53", "[::1]:53"},
		withDNSPort([]string{"1.1.1.1", " 8.8.8.8:5353 ", "2606:4700:4700::1111", "[::1]", ""}))
	assert.Empty(t, withDNSPort(nil))
}

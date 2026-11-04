package couriers

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sooquna/sooquna/internal/platform/address"
)

// Couriers get the regional fields on the street lines, in English.
func TestStreetLines(t *testing.T) {
	a := address.Address{CountryCode: "QA", Address1: "Al Sadd", Address2: "Flat 4", Extra: map[string]string{"zone": "38", "street": "950", "building": "12"}}
	l1, l2 := streetLines(a)
	assert.Equal(t, "Al Sadd", l1)
	assert.Equal(t, "Flat 4, Zone 38, Street 950, Building 12", l2)

	a.Address2 = ""
	_, l2 = streetLines(a)
	assert.Equal(t, "Zone 38, Street 950, Building 12", l2)

	a.Address1 = ""
	l1, _ = streetLines(a)
	assert.Equal(t, "Zone 38, Street 950, Building 12", l1, "the address line was optional: the regional fields lead")

	plain := address.Address{CountryCode: "US", Address1: "1 Main St", Address2: "Apt 2"}
	l1, l2 = streetLines(plain)
	assert.Equal(t, [2]string{"1 Main St", "Apt 2"}, [2]string{l1, l2})
}

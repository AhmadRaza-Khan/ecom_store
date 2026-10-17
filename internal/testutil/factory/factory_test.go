package factory

import (
	"strings"
	"testing"

	"github.com/nyaruka/phonenumbers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPhonesAreValid(t *testing.T) {
	for _, c := range PhoneCountries {
		for _, n := range []int{0, 7, 4321, 99999} {
			num := Phone(c, n)
			p, err := phonenumbers.Parse(num, "")
			require.NoError(t, err, num)
			assert.True(t, phonenumbers.IsValidNumber(p), "%s %s", c, num)
			assert.Equal(t, phonenumbers.MOBILE, phonenumbers.GetNumberType(p), "%s %s", c, num)
		}
	}
}

func TestAddressesPassCountryRules(t *testing.T) {
	g := New(42)
	for _, c := range AddressCountries {
		for i := 0; i < 20; i++ {
			for _, ar := range []bool{false, true} {
				a := g.Address(c, g.Person(), Phone(c, i), ar)
				a.Normalize()
				assert.Empty(t, a.Validate(), "%s %+v", c, a)
			}
		}
	}
}

func TestEmailsAndBarcodes(t *testing.T) {
	g := New(1)
	e := Email(g.Person(), 3)
	assert.True(t, strings.HasSuffix(e, "@example.com"), e)
	assert.NotContains(t, e, " ")
	assert.Equal(t, "2000000000015", EAN13(1)) // checksum by hand: 2*1 + 1*3 = 5 -> 5
	for n := 0; n < 1000; n += 37 {
		code := EAN13(n)
		require.Len(t, code, 13)
		sum := 0
		for i, ch := range code[:12] {
			d := int(ch - '0')
			if i%2 == 1 {
				d *= 3
			}
			sum += d
		}
		assert.Equal(t, (10-sum%10)%10, int(code[12]-'0'), code)
	}
	assert.Equal(t, New(9).Person(), New(9).Person(), "deterministic")
}

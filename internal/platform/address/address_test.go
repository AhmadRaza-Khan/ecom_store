package address

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func fields(errs []FieldError) []string {
	out := []string{}
	for _, e := range errs {
		out = append(out, e.Field)
	}
	return out
}

// Every country has the same fields, in the same order.
func TestSameFieldsEverywhere(t *testing.T) {
	for _, c := range append(Countries(), "GB", "US", "IN") {
		var keys []string
		for _, f := range SchemaFor(c).Fields {
			keys = append(keys, f.Key)
		}
		assert.Equal(t, []string{"address1", "address2", "city", "province_code", "zip"}, keys, c)
	}
}

func TestQatar(t *testing.T) {
	a := Address{FirstName: " Sara ", CountryCode: "qa", Address1: " Building 12,  Street 950, Zone 66 ", City: "Doha", Phone: "5555 1234",
		Extra: map[string]string{"zone": "66"}}
	a.Normalize()
	assert.Equal(t, "QA", a.CountryCode)
	assert.Equal(t, "+97455551234", a.Phone)
	assert.Empty(t, a.Extra, "no country-specific fields")
	assert.Empty(t, a.Validate(), "no state or postal code needed")
	assert.Equal(t, []string{"Sara", "Building 12, Street 950, Zone 66", "Doha", "Qatar"}, a.Lines("en", func(string) string { return "Qatar" }))

	a.Address1, a.City = "", ""
	assert.Equal(t, []string{"address1", "city"}, fields(a.Validate()))
}

func TestSaudiPostalCode(t *testing.T) {
	a := Address{CountryCode: "SA", Address1: "2929 King Fahd Rd", Address2: "Al Olaya", City: "Riyadh", Zip: "1234"}
	a.Normalize()
	assert.Equal(t, []string{"zip"}, fields(a.Validate()))
	a.Zip = "12345"
	assert.Empty(t, a.Validate())
}

func TestEmirateAndGeneric(t *testing.T) {
	a := Address{CountryCode: "AE", Address1: "Villa 3", City: "Jumeirah", ProvinceCode: "xx"}
	a.Normalize()
	assert.Equal(t, []string{"province_code"}, fields(a.Validate()))
	a.ProvinceCode = "du"
	a.Normalize()
	assert.Empty(t, a.Validate())
	assert.Contains(t, a.Lines("ar", nil), "Jumeirah دبي")

	g := Address{CountryCode: "GB", Address1: "1 High St", City: "London", Zip: "SW1A 1AA", Phone: "nope"}
	g.Normalize()
	assert.Equal(t, []string{"phone"}, fields(g.Validate()))
	assert.Equal(t, []string{"1 High St", "London SW1A 1AA", "GB"}, g.Lines("en", nil))
	assert.Equal(t, []string{"country_code"}, fields((&Address{CountryCode: "Qatar"}).Validate()))
}

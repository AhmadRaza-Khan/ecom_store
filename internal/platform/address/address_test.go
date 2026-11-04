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
	a := Address{FirstName: " Sara ", CountryCode: "qa", Address1: " Al Sadd ", City: "Doha", Phone: "5555 1234",
		Extra: map[string]string{"zone": " 66", "street": "950", "building": "12", "colour": "blue"}}
	a.Normalize()
	assert.Equal(t, "QA", a.CountryCode)
	assert.Equal(t, "+97455551234", a.Phone)
	assert.Equal(t, map[string]string{"zone": "66", "street": "950", "building": "12"}, a.Extra, "only Qatar's own fields are kept")
	assert.Empty(t, a.Validate(), "no state or postal code needed")
	assert.Equal(t, []string{"Sara", "Al Sadd", "Zone 66, Street 950, Building 12", "Doha", "Qatar"}, a.Lines("en", func(string) string { return "Qatar" }))
	assert.Contains(t, a.Lines("ar", nil), "منطقة 66, شارع 950, مبنى 12")
	assert.Equal(t, "Zone 66, Street 950, Building 12", a.RegionalLine("en"))

	a.Address1, a.City = "", ""
	assert.Equal(t, []string{"address1", "city"}, fields(a.Validate()))
	a.Extra["zone"] = "abc"
	assert.Contains(t, fields(a.Validate()), "extra.zone", "a value given is checked even when the form doesn't ask for it")
}

// The merchant's choices: regional fields after the apartment line,
// required or optional, and the address line optional once they say where.
func TestWithMerchantChoices(t *testing.T) {
	s := SchemaFor("QA").With(map[string]string{"zone": ModeRequired, "street": ModeRequired, "building": ModeRequired, "unit": ModeOptional,
		"landmark": ModeHidden, "address1": ModeOptional, "nope": ModeRequired})
	var keys []string
	for _, f := range s.Fields {
		keys = append(keys, f.Key)
	}
	assert.Equal(t, []string{"address1", "address2", "extra.zone", "extra.street", "extra.building", "extra.unit", "city", "province_code", "zip"}, keys)
	assert.False(t, s.Fields[0].Required, "address line optional")

	a := Address{CountryCode: "QA", City: "Doha", Extra: map[string]string{"zone": "66"}}
	a.Normalize()
	assert.Equal(t, []string{"extra.street", "extra.building"}, fields(a.ValidateWith(s)))
	a.Extra["street"], a.Extra["building"] = "950", "12"
	assert.Empty(t, a.ValidateWith(s), "no address line needed")

	empty := Address{CountryCode: "QA", City: "Doha"}
	opt := SchemaFor("QA").With(map[string]string{"zone": ModeOptional, "address1": ModeOptional})
	assert.Equal(t, []string{"address1"}, fields(empty.ValidateWith(opt)), "something must say where")
	assert.True(t, SchemaFor("QA").With(map[string]string{"address1": ModeOptional}).Fields[0].Required, "optional only with regional fields on")

	assert.True(t, ValidMode("SA", "short_address", ModeRequired))
	assert.True(t, ValidMode("GB", "landmark", ModeOptional), "the landmark is everywhere")
	assert.False(t, ValidMode("GB", "zone", ModeOptional))
	assert.False(t, ValidMode("QA", "address1", ModeHidden))
	assert.Len(t, SchemaFor("FR").WithAllRegional().Fields, 6, "the landmark")
}

func TestSaudiNationalAddress(t *testing.T) {
	a := Address{CountryCode: "SA", Address1: "King Fahd Rd", City: "Riyadh", Zip: "12345",
		Extra: map[string]string{"short_address": "rrrd 2929", "building": "2929", "district": "Al Olaya"}}
	a.Normalize()
	assert.Equal(t, "RRRD2929", a.Extra["short_address"])
	assert.Empty(t, a.Validate())
	a.Extra["building"] = "29"
	assert.Equal(t, []string{"extra.building"}, fields(a.Validate()))
}

func TestPostalCodeCountries(t *testing.T) {
	us := Address{CountryCode: "US", Address1: "1 Main St", City: "Austin", ProvinceCode: "tx", Zip: "7870"}
	us.Normalize()
	assert.Equal(t, []string{"zip"}, fields(us.Validate()))
	us.Zip = "78701-1234"
	assert.Empty(t, us.Validate())
	us.ProvinceCode = ""
	assert.Equal(t, []string{"province_code"}, fields(us.Validate()))
	assert.Contains(t, (&Address{CountryCode: "US", Address1: "1 Main St", City: "Austin", ProvinceCode: "TX", Zip: "78701"}).Lines("en", nil), "Austin Texas 78701")

	gb := Address{CountryCode: "GB", Address1: "1 High St", City: "London", Zip: "sw1a 1aa"}
	gb.Normalize()
	assert.Equal(t, "SW1A 1AA", gb.Zip)
	assert.Empty(t, gb.Validate())
	gb.Zip = ""
	assert.Equal(t, []string{"zip"}, fields(gb.Validate()))

	in := Address{CountryCode: "IN", Address1: "12 MG Road", City: "Bengaluru", ProvinceCode: "KA", Zip: "56000"}
	in.Normalize()
	assert.Equal(t, []string{"zip"}, fields(in.Validate()))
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

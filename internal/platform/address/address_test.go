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

func TestQatarBluePlate(t *testing.T) {
	a := Address{FirstName: " Sara ", CountryCode: "qa", City: "Doha", Phone: "5555 1234",
		Extra: map[string]string{"zone": "66", "street": "  950 ", "building": "12", "bogus": "x"}}
	a.Normalize()
	assert.Equal(t, "QA", a.CountryCode)
	assert.Equal(t, "+97455551234", a.Phone)
	assert.Equal(t, map[string]string{"zone": "66", "street": "950", "building": "12"}, a.Extra, "unknown extra keys dropped")
	assert.Empty(t, a.Validate())
	assert.Equal(t, []string{"Sara", "Building 12, Street 950, Zone 66", "Doha", "Qatar"},
		a.Lines("en", func(string) string { return "Qatar" }))

	a.Extra["zone"] = "zone 66"
	delete(a.Extra, "building")
	assert.Equal(t, []string{"extra.zone", "extra.building"}, fields(a.Validate()))
}

func TestSaudiNationalAddress(t *testing.T) {
	a := Address{CountryCode: "SA", Address1: "King Fahd Rd", City: "Riyadh", Zip: "1234",
		Extra: map[string]string{"building_number": "2929", "district": "Al Olaya", "short_address": "rrrd2929"}}
	a.Normalize()
	assert.Equal(t, "RRRD2929", a.Extra["short_address"])
	assert.Equal(t, []string{"zip"}, fields(a.Validate()))
}

func TestEmirateAndGeneric(t *testing.T) {
	a := Address{CountryCode: "AE", Address1: "Villa 3", City: "Jumeirah", ProvinceCode: "xx"}
	a.Normalize()
	assert.Equal(t, []string{"province_code"}, fields(a.Validate()))
	a.ProvinceCode = "du"
	a.Normalize()
	assert.Empty(t, a.Validate())
	assert.Contains(t, a.Lines("ar", nil), "دبي")

	g := Address{CountryCode: "GB", Address1: "1 High St", City: "London", Phone: "nope"}
	g.Normalize()
	assert.Equal(t, []string{"phone"}, fields(g.Validate()))
	assert.Equal(t, []string{"country_code"}, fields((&Address{CountryCode: "Qatar"}).Validate()))
}

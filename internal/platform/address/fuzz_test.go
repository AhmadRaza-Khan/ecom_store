package address

import (
	"testing"
)

// Addresses come from checkout forms, imports and the API in every script:
// normalizing, validating and formatting never crash, and normalizing twice
// changes nothing.
func FuzzAddress(f *testing.F) {
	f.Add("Zone 66, Street 340", "Building 12", "Doha", "", "", "QA", "+974 5555 1234", "66")
	f.Add("  شارع 340  ", "مبنى ١٢", "الدوحة", "DA", "00000", "qa", "٠٥٥٥٥١٢٣٤", "")
	f.Add("1 Main St", "", "Riyadh", "SA-01", "12345", "SA", "0501234567", "x")
	f.Add("", "", "", "", "", "", "", "")
	f.Fuzz(func(t *testing.T, a1, a2, city, prov, zip, country, phone, zone string) {
		a := Address{FirstName: "Noor", Address1: a1, Address2: a2, City: city, ProvinceCode: prov, Zip: zip, CountryCode: country,
			Phone: phone, Extra: map[string]string{"zone": zone, "junk": zone}}
		a.Normalize()
		once := a
		once.Extra = map[string]string{}
		for k, v := range a.Extra {
			once.Extra[k] = v
		}
		a.Normalize()
		if a.Address1 != once.Address1 || a.City != once.City || a.CountryCode != once.CountryCode || a.Phone != once.Phone ||
			a.ProvinceCode != once.ProvinceCode || a.Zip != once.Zip || len(a.Extra) != len(once.Extra) {
			t.Fatalf("Normalize isn't stable: %+v then %+v", once, a)
		}
		_ = a.Validate()
		for _, loc := range []string{"en", "ar"} {
			_ = a.Lines(loc, func(code string) string { return code })
		}
	})
}

// Package factory makes realistic, deterministic fixture data (specs 32 §4):
// GCC-style people in English and Arabic, phone numbers, addresses that
// pass each country's address rules, @example.com emails (RFC 2606, never a
// real domain) and in-store EAN-13 barcodes. The sample data module and
// tests share it; the same seed gives the same data.
package factory

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"unicode"

	"github.com/sooquna/sooquna/internal/platform/address"
)

// Gen is a deterministic generator.
type Gen struct{ r *rand.Rand }

// New returns a generator for seed.
func New(seed uint64) *Gen {
	return &Gen{r: rand.New(rand.NewPCG(seed, seed^0x5eed5eed5eed5eed))} //nolint:gosec // fixtures: deterministic on purpose
}

// Rand exposes the underlying source for callers' own choices.
func (g *Gen) Rand() *rand.Rand { return g.r }

// Intn returns 0 <= n < max.
func (g *Gen) Intn(n int) int { return g.r.IntN(n) }

// Between returns lo <= n <= hi.
func (g *Gen) Between(lo, hi int) int { return lo + g.r.IntN(hi-lo+1) }

// Chance is true with probability p.
func (g *Gen) Chance(p float64) bool { return g.r.Float64() < p }

// Pick returns one element of list.
func Pick[T any](g *Gen, list []T) T { return list[g.r.IntN(len(list))] }

// ---------- people ----------

type name struct{ en, ar string }

var (
	maleFirst = []name{{"Ahmed", "أحمد"}, {"Mohammed", "محمد"}, {"Khalid", "خالد"}, {"Abdullah", "عبدالله"}, {"Omar", "عمر"},
		{"Hamad", "حمد"}, {"Saeed", "سعيد"}, {"Yousef", "يوسف"}, {"Faisal", "فيصل"}, {"Nasser", "ناصر"}, {"Rashid", "راشد"},
		{"Sultan", "سلطان"}, {"Tariq", "طارق"}, {"Ali", "علي"}, {"Hassan", "حسن"}, {"Majed", "ماجد"}, {"Fahad", "فهد"}, {"Jassim", "جاسم"}}
	femaleFirst = []name{{"Fatima", "فاطمة"}, {"Maryam", "مريم"}, {"Aisha", "عائشة"}, {"Noura", "نورة"}, {"Hessa", "حصة"},
		{"Sara", "سارة"}, {"Latifa", "لطيفة"}, {"Reem", "ريم"}, {"Mariam", "مريم"}, {"Shaikha", "شيخة"}, {"Amal", "أمل"},
		{"Lulwa", "لولوة"}, {"Dana", "دانة"}, {"Hind", "هند"}, {"Jawaher", "جواهر"}, {"Alanoud", "العنود"}, {"Mona", "منى"}, {"Huda", "هدى"}}
	lastNames = []name{{"Al Thani", "آل ثاني"}, {"Al Kuwari", "الكواري"}, {"Al Marri", "المري"}, {"Al Sulaiti", "السليطي"},
		{"Al Mansoori", "المنصوري"}, {"Al Hashimi", "الهاشمي"}, {"Al Qahtani", "القحطاني"}, {"Al Otaibi", "العتيبي"},
		{"Al Shamsi", "الشامسي"}, {"Al Nuaimi", "النعيمي"}, {"Al Harbi", "الحربي"}, {"Al Dosari", "الدوسري"}, {"Al Muhannadi", "المهندي"},
		{"Al Kaabi", "الكعبي"}, {"Al Zaabi", "الزعابي"}, {"Al Ghamdi", "الغامدي"}, {"Al Emadi", "العمادي"}, {"Al Ansari", "الأنصاري"}}
)

// Person is a fictional customer.
type Person struct {
	FirstName, LastName     string // English
	FirstNameAr, LastNameAr string
	Female                  bool
}

func (p Person) Name() string   { return p.FirstName + " " + p.LastName }
func (p Person) NameAr() string { return p.FirstNameAr + " " + p.LastNameAr }

// Person returns a new fictional person.
func (g *Gen) Person() Person {
	female := g.Chance(0.55)
	first := Pick(g, maleFirst)
	if female {
		first = Pick(g, femaleFirst)
	}
	last := Pick(g, lastNames)
	return Person{FirstName: first.en, LastName: last.en, FirstNameAr: first.ar, LastNameAr: last.ar, Female: female}
}

// Email is an address on example.com (RFC 2606: it can never deliver).
// n keeps addresses unique when names repeat.
func Email(p Person, n int) string {
	local := asciiLower(p.FirstName) + "." + asciiLower(strings.TrimPrefix(p.LastName, "Al "))
	return fmt.Sprintf("%s%d@example.com", local, n)
}

func asciiLower(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---------- phones ----------

// Mobile number patterns per country: a valid mobile prefix followed by a
// 555 exchange (format-valid numbers, not published allocations), and how
// many subscriber digits follow.
var phoneFormats = map[string]struct {
	format string
	limit  int
}{
	"QA": {"+974555%05d", 100000},
	"AE": {"+97150555%04d", 10000},
	"SA": {"+96650555%04d", 10000},
	"KW": {"+965555%05d", 100000},
	"BH": {"+973355%05d", 100000},
	"OM": {"+968955%05d", 100000},
}

// PhoneCountries are the countries Phone knows.
var PhoneCountries = []string{"QA", "AE", "SA", "KW", "BH", "OM"}

// Phone returns a format-valid mobile number in E.164 for country (a Qatar
// number for other countries); n picks the subscriber digits.
func Phone(country string, n int) string {
	f, ok := phoneFormats[country]
	if !ok {
		f = phoneFormats["QA"]
	}
	return fmt.Sprintf(f.format, n%f.limit)
}

// ---------- addresses ----------

type place struct {
	city, cityAr, province string
	areas                  []name
	zip                    func(g *Gen) string
}

var places = map[string][]place{
	"QA": {
		{city: "Doha", cityAr: "الدوحة", areas: []name{{"Al Sadd", "السد"}, {"West Bay", "الخليج الغربي"}, {"Al Waab", "الوعب"},
			{"The Pearl", "اللؤلؤة"}, {"Bin Mahmoud", "بن محمود"}, {"Old Airport", "المطار القديم"}}},
		{city: "Al Rayyan", cityAr: "الريان", areas: []name{{"Muaither", "معيذر"}, {"Al Gharrafa", "الغرافة"}}},
		{city: "Al Wakrah", cityAr: "الوكرة", areas: []name{{"Al Wukair", "الوكير"}}},
	},
	"AE": {
		{city: "Dubai", cityAr: "دبي", province: "DU", areas: []name{{"Jumeirah", "جميرا"}, {"Al Barsha", "البرشاء"},
			{"Dubai Marina", "دبي مارينا"}, {"Deira", "ديرة"}, {"Mirdif", "مردف"}}},
		{city: "Abu Dhabi", cityAr: "أبوظبي", province: "AZ", areas: []name{{"Al Khalidiyah", "الخالدية"}, {"Al Reem Island", "جزيرة الريم"}}},
		{city: "Sharjah", cityAr: "الشارقة", province: "SH", areas: []name{{"Al Majaz", "المجاز"}}},
	},
	"SA": {
		{city: "Riyadh", cityAr: "الرياض", province: "01", areas: []name{{"Al Olaya", "العليا"}, {"Al Malqa", "الملقا"}, {"Al Nakheel", "النخيل"}},
			zip: func(g *Gen) string { return fmt.Sprintf("12%03d", g.Intn(1000)) }},
		{city: "Jeddah", cityAr: "جدة", province: "02", areas: []name{{"Al Rawdah", "الروضة"}, {"Al Shati", "الشاطئ"}},
			zip: func(g *Gen) string { return fmt.Sprintf("23%03d", g.Intn(1000)) }},
	},
	"KW": {{city: "Kuwait City", cityAr: "مدينة الكويت", province: "KU", areas: []name{{"Sharq", "شرق"}, {"Dasman", "دسمان"}}}},
	"BH": {{city: "Manama", cityAr: "المنامة", province: "13", areas: []name{{"Seef", "السيف"}, {"Juffair", "الجفير"}}}},
	"OM": {{city: "Muscat", cityAr: "مسقط", province: "MA", areas: []name{{"Al Khuwair", "الخوير"}, {"Qurum", "القرم"}},
		zip: func(g *Gen) string { return fmt.Sprintf("1%02d", g.Intn(100)) }}},
}

// AddressCountries are the countries Address knows; others get a generic
// address in their own country code.
var AddressCountries = []string{"QA", "AE", "SA", "KW", "BH", "OM"}

// Address returns an address for p in country, in English (arabic: the
// street line and city in Arabic).
func (g *Gen) Address(country string, p Person, phone string, arabic bool) address.Address {
	list, ok := places[country]
	if !ok {
		return address.Address{FirstName: p.FirstName, LastName: p.LastName, Address1: fmt.Sprintf("%d Market Street", g.Between(1, 400)),
			City: "Capital City", Zip: fmt.Sprintf("%05d", g.Intn(100000)), CountryCode: country, Phone: phone}
	}
	pl := Pick(g, list)
	area := Pick(g, pl.areas)
	a := address.Address{FirstName: p.FirstName, LastName: p.LastName, City: pl.city, ProvinceCode: pl.province, CountryCode: country, Phone: phone}
	building, street := g.Between(1, 120), g.Between(100, 990)
	switch country {
	case "QA":
		zone := g.Between(10, 90)
		a.Address1 = fmt.Sprintf("Building %d, Street %d, Zone %d", building, street, zone)
		if arabic {
			a.Address1 = fmt.Sprintf("مبنى %d، شارع %d، منطقة %d", building, street, zone)
		}
	case "SA":
		a.Address1 = fmt.Sprintf("%d %s Road", g.Between(1000, 9999), area.en)
		if arabic {
			a.Address1 = fmt.Sprintf("%d طريق %s", g.Between(1000, 9999), area.ar)
		}
	default:
		a.Address1 = fmt.Sprintf("Villa %d, Street %d", building, g.Between(1, 40))
		if arabic {
			a.Address1 = fmt.Sprintf("فيلا %d، شارع %d", building, g.Between(1, 40))
		}
	}
	a.Address2 = area.en
	if arabic {
		a.FirstName, a.LastName, a.City, a.Address2 = p.FirstNameAr, p.LastNameAr, pl.cityAr, area.ar
	}
	if pl.zip != nil {
		a.Zip = pl.zip(g)
	}
	return a
}

// ---------- barcodes ----------

// EAN13 returns a valid EAN-13 in the 200–299 in-store range (never
// assigned to a real product), from n.
func EAN13(n int) string {
	base := fmt.Sprintf("2%011d", n%100000000000)
	sum := 0
	for i, c := range base {
		d := int(c - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return base + fmt.Sprint((10-sum%10)%10)
}

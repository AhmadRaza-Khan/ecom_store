package render

import (
	"fmt"
	"strings"
	"time"
)

// Prices, digits and dates per language (specs 28 §4).

// arabicCurrency: how Arabic storefronts name the Gulf currencies.
var arabicCurrency = map[string]string{"QAR": "ر.ق", "AED": "د.إ", "SAR": "ر.س", "KWD": "د.ك", "BHD": "د.ب", "OMR": "ر.ع", "JOD": "د.أ", "EGP": "ج.م"}

// money formats a price in the page's language: the merchant's pattern for
// the language when set, the Arabic currency name in Arabic, else the
// standard format; Arabic-Indic digits when the store chose them.
func (st *state) money(v any, withCode, trim, noSymbol bool) string {
	if st == nil {
		return formatMoney(v, "QAR", withCode, trim, noSymbol)
	}
	cur := st.sc.Currency
	set := st.locSettings()
	var out string
	if f, ok := set.MoneyFormats[st.lang]; ok && !noSymbol && (f.Money != "" || withCode && f.MoneyWithCurrency != "") {
		pattern := f.Money
		if withCode && f.MoneyWithCurrency != "" {
			pattern = f.MoneyWithCurrency
		}
		n := toInt(v)
		out = strings.NewReplacer("{{amount}}", amount(n, cur, trim), "{{amount_no_decimals}}", amount(n-n%pow10(decimals(cur)), cur, true)).Replace(pattern)
	} else if name, ok := arabicCurrency[cur]; ok && strings.HasPrefix(st.lang, "ar") && !noSymbol {
		out = amount(toInt(v), cur, trim) + " " + name
	} else {
		out = formatMoney(v, cur, withCode, trim, noSymbol)
	}
	return st.digits(out)
}

func pow10(n int) int64 {
	p := int64(1)
	for range n {
		p *= 10
	}
	return p
}

// digits turns Latin digits into Arabic-Indic ones (٠١٢٣) on Arabic pages
// when the store chose them.
func (st *state) digits(s string) string {
	if st == nil || !strings.HasPrefix(st.lang, "ar") || !st.locSettings().ArabicDigits {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return '٠' + (r - '0')
		}
		return r
	}, s)
}

var hijriMonths = [...]string{"محرم", "صفر", "ربيع الأول", "ربيع الآخر", "جمادى الأولى", "جمادى الآخرة", "رجب", "شعبان", "رمضان", "شوال", "ذو القعدة", "ذو الحجة"}
var hijriMonthsEn = [...]string{"Muharram", "Safar", "Rabi al-Awwal", "Rabi al-Thani", "Jumada al-Ula", "Jumada al-Akhirah", "Rajab", "Shaban", "Ramadan", "Shawwal", "Dhu al-Qadah", "Dhu al-Hijjah"}

// hijri converts a date to the tabular (arithmetical) Islamic calendar. It
// can differ from Saudi Umm al-Qura by a day; storefront dates are a
// display aid, the admin uses the browser's Umm al-Qura calendar.
func hijri(t time.Time) (year, month, day int) {
	y, m, d := t.Date()
	a := (14 - int(m)) / 12
	yy := y + 4800 - a
	mm := int(m) + 12*a - 3
	jdn := d + (153*mm+2)/5 + 365*yy + yy/4 - yy/100 + yy/400 - 32045
	l := jdn - 1948440 + 10632
	n := (l - 1) / 10631
	l = l - 10631*n + 354
	j := ((10985-l)/5316)*((50*l)/17719) + (l/5670)*((43*l)/15238)
	l = l - ((30-j)/15)*((17719*j)/50) - (j/16)*((15238*j)/43) + 29
	month = (24 * l) / 709
	day = l - (709*month)/24
	year = 30*n + j - 30
	return
}

// hijriString: "23 ربيع الآخر 1447 هـ" (Arabic) or "23 Rabi al-Thani 1447 AH".
func hijriString(t time.Time, lang string) string {
	y, m, d := hijri(t)
	if m < 1 || m > 12 {
		return ""
	}
	if strings.HasPrefix(lang, "ar") {
		return fmt.Sprintf("%d %s %d هـ", d, hijriMonths[m-1], y)
	}
	return fmt.Sprintf("%d %s %d AH", d, hijriMonthsEn[m-1], y)
}

// dateString formats a date for the page: Hijri alongside on Arabic pages
// when the store chose it, or alone with calendar: 'hijri'.
func (st *state) dateString(t time.Time, format string, calendar string) string {
	t = st.inZone(t)
	if calendar == "hijri" {
		return st.digits(hijriString(t, st.lang))
	}
	out := strftime(t, format, st.lang)
	if strings.HasPrefix(st.lang, "ar") && st.locSettings().HijriDates && calendar != "gregorian" {
		if h := hijriString(t, st.lang); h != "" {
			out += " (" + h + ")"
		}
	}
	return st.digits(out)
}

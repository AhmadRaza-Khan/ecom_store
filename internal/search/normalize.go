package search

import (
	"strings"
	"unicode"
)

// Normalize prepares text for matching (specs 25 §1), applied the same way
// to documents and queries: lowercase; Arabic diacritics (tashkeel) and
// tatweel removed; alef variants (أ إ آ ٱ) -> ا; taa marbuta ة -> ه;
// alef maqsura ى -> ي; hamza seats ؤ ئ -> و ي; Arabic-Indic and Persian
// digits -> 0-9. So "عبايه" matches "عباية", "أحمد" matches "احمد".
func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 0x064B && r <= 0x065F, r == 0x0670, r == 0x0640: // tashkeel, superscript alef, tatweel
			continue
		case r == 'أ' || r == 'إ' || r == 'آ' || r == 'ٱ':
			r = 'ا'
		case r == 'ة':
			r = 'ه'
		case r == 'ى':
			r = 'ي'
		case r == 'ؤ':
			r = 'و'
		case r == 'ئ':
			r = 'ي'
		case r >= '٠' && r <= '٩':
			r = '0' + (r - '٠')
		case r >= '۰' && r <= '۹':
			r = '0' + (r - '۰')
		default:
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func normAll(xs []string) []string {
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if n := Normalize(x); n != "" {
			out = append(out, n)
		}
	}
	return out
}

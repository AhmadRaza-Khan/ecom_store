package docsfeedback

import "testing"

func TestPaths(t *testing.T) {
	for p, ok := range map[string]bool{
		"/docs": true, "/ar/docs/liquid/filters": true, "/help": true, "/ar/help/orders/cash-on-delivery": true,
		"/pricing": false, "/helpers": false, "/help/Orders": false,
	} {
		if pathRe.MatchString(p) != ok {
			t.Errorf("%s: want %v", p, ok)
		}
	}
}

func TestNormQuery(t *testing.T) {
	for in, want := range map[string]string{
		"  Connect   DOMAIN ": "connect domain",
		"ربط النطاق":          "ربط النطاق",
		"a":                   "",
		"mona@example.com":    "",
		"order 1234567":       "",
		"+974 5555 1234":      "",
		"order #1042":         "order #1042",
	} {
		if got := normQuery(in); got != want {
			t.Errorf("normQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

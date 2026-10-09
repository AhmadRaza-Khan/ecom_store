package tenancy

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeHost(t *testing.T) {
	valid := map[string]string{
		"demo.sooquna.store":         "demo.sooquna.store",
		"Demo.Sooquna.STORE":         "demo.sooquna.store",
		"demo.sooquna.store:8443":    "demo.sooquna.store",
		"demo.sooquna.store.":        "demo.sooquna.store",
		"demo.sooquna.store.:443":    "demo.sooquna.store",
		"shop.example.qa":            "shop.example.qa",
		"münchen.example.com":        "xn--mnchen-3ya.example.com",
		"xn--mnchen-3ya.example.com": "xn--mnchen-3ya.example.com",
		"متجر.example.com":           "xn--pgbep1f.example.com",
		"a-b.example.com":            "a-b.example.com",
	}
	for in, want := range valid {
		got, err := NormalizeHost(in)
		if assert.NoError(t, err, in) {
			assert.Equal(t, want, got, in)
		}
	}

	invalid := []string{
		"", ".", "localhost", "127.0.0.1", "127.0.0.1:8080", "[::1]", "[::1]:443", "::1",
		"demo..sooquna.store", ".demo.sooquna.store", "-demo.sooquna.store", "demo-.sooquna.store",
		"demo_shop.sooquna.store", "demo.sooquna.store:", "demo.sooquna.store:abc", "demo.sooquna.store:80:80",
		"demo sooquna.store", "demo/x.sooquna.store", strings.Repeat("a", 64) + ".com",
		strings.Repeat("abcdefghi.", 30) + "com", "evil.com\x00.sooquna.store",
	}
	for _, in := range invalid {
		_, err := NormalizeHost(in)
		assert.ErrorIs(t, err, ErrInvalidHost, "%q", in)
	}
}

// FuzzNormalizeHost checks invariants of the storefront host resolver input
// (specs 02 §9): output is canonical, idempotent and safe to use as a key.
func FuzzNormalizeHost(f *testing.F) {
	for _, s := range []string{
		"demo.sooquna.store", "DEMO.sooquna.store:443", "demo.sooquna.store.", "xn--mnchen-3ya.de",
		"münchen.de", "127.0.0.1", "[::1]:80", "a..b", "ex\u00e9mple.com", "\u202edemo.com",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out, err := NormalizeHost(in)
		if err != nil {
			return
		}
		if len(out) > 253 || !strings.Contains(out, ".") || strings.HasSuffix(out, ".") {
			t.Fatalf("%q -> %q: bad shape", in, out)
		}
		for i := 0; i < len(out); i++ {
			c := out[i]
			if !isLDH(c) && c != '.' {
				t.Fatalf("%q -> %q: illegal byte %q", in, out, c)
			}
		}
		again, err := NormalizeHost(out)
		if err != nil || again != out {
			t.Fatalf("not idempotent: %q -> %q -> %q (%v)", in, out, again, err)
		}
	})
}

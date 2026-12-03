package themepkg_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
	"github.com/sooquna/sooquna/themes"
)

func bundled(t *testing.T, key string) themepkg.Files {
	t.Helper()
	f, err := themepkg.ReadFS(themes.FS, key)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func status(cs []themepkg.ReviewCheck) map[string]themepkg.ReviewCheck {
	out := map[string]themepkg.ReviewCheck{}
	for _, c := range cs {
		out[c.Key] = c
	}
	return out
}

// Sooquna's own themes meet the theme store's bar.
func TestReviewBundledThemesPass(t *testing.T) {
	entries, err := fs.ReadDir(themes.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		cs := themepkg.Review(bundled(t, e.Name()))
		for _, c := range cs {
			if c.Status == "fail" {
				t.Errorf("%s: %s failed: %s", e.Name(), c.Key, c.Detail)
			}
		}
		if themepkg.ReviewFailed(cs) {
			t.Errorf("%s: ReviewFailed", e.Name())
		}
	}
	if n < 4 {
		t.Fatalf("found %d bundled themes", n)
	}
}

func TestReviewFailures(t *testing.T) {
	f := bundled(t, "sahil")
	f["theme.json"] = []byte(`{"name": "X", "version": "1.0"}`)
	delete(f, "templates/search.json")
	delete(f, "templates/search.liquid")
	for p := range f {
		if strings.HasPrefix(p, "locales/ar") {
			delete(f, p)
		}
	}
	f["snippets/pixel.liquid"] = []byte(`<script async src="https://www.googletagmanager.com/gtag/js?id=G-1"></script>`)
	f["snippets/widget.liquid"] = []byte(`<script src="https://cdn.example.com/w.js"></script>`)
	f["assets/app.min.js"] = []byte(strings.Repeat("var a=1;", 500))
	f["assets/ok.min.js"] = []byte(strings.Repeat("var b=2;", 500) + "\n//# sourceMappingURL=ok.min.js.map")
	css := strings.Repeat(".a{margin-left:1px;padding-right:2px}\n", 15)
	f["assets/rtl.css"] = []byte(css)

	got := status(themepkg.Review(f))
	want := map[string]string{"manifest": "fail", "license": "fail", "templates": "fail", "arabic": "fail", "tracking": "fail",
		"external_scripts": "warn", "minified_js": "fail", "rtl_css": "warn"}
	for k, st := range want {
		if got[k].Status != st {
			t.Errorf("%s = %q (%s), want %s", k, got[k].Status, got[k].Detail, st)
		}
	}
	if !strings.Contains(got["templates"].Detail, "search") || !strings.Contains(got["minified_js"].Detail, "app.min.js") ||
		strings.Contains(got["minified_js"].Detail, "ok.min.js") {
		t.Errorf("details: %+v", got)
	}
	if !themepkg.ReviewFailed(themepkg.Review(f)) {
		t.Error("ReviewFailed = false")
	}
}

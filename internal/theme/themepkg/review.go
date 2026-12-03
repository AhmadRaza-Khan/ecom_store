package themepkg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Theme store review (specs-v2/47 §3): the checks run on every version a
// partner submits. Lighthouse, accessibility and Arabic quality are judged
// by a reviewer on the demo store; these are the ones a program can decide.

// ReviewCheck is one automated check: pass, warn (the reviewer looks) or
// fail (the version can't be approved).
type ReviewCheck struct {
	Key    string `json:"key"`
	Status string `json:"status"` // pass | warn | fail
	Detail string `json:"detail,omitempty"`
}

// RequiredTemplates every theme store theme has (json or liquid).
var RequiredTemplates = []string{"404", "article", "blog", "cart", "collection", "index", "list-collections", "page", "password", "product", "search"}

// trackers: hosts of analytics and ad scripts a theme may not load itself
// (merchants add those through the platform's pixels, with consent).
var trackers = []string{
	"google-analytics.com", "googletagmanager.com", "googleadservices.com", "doubleclick.net", "connect.facebook.net",
	"facebook.com/tr", "analytics.tiktok.com", "snap.licdn.com", "static.hotjar.com", "script.hotjar.com", "cdn.segment.com",
	"api.segment.io", "mixpanel.com", "amplitude.com", "clarity.ms", "sc-static.net", "static.ads-twitter.com", "mc.yandex.ru",
	"cdn.heapanalytics.com", "js.hs-scripts.com", "plausible.io", "matomo", "fullstory.com",
}

var (
	semverRe     = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)
	extScriptRe  = regexp.MustCompile(`(?i)<script\b[^>]*\bsrc\s*=\s*["']?(https?:)?//([^/"'\s>]+)`)
	physicalCSS  = regexp.MustCompile(`(?i)(?:^|[;{\s])(margin-left|margin-right|padding-left|padding-right|border-left|border-right|text-align:\s*(?:left|right)|float:\s*(?:left|right)|left:|right:)`)
	sourceMapRef = regexp.MustCompile(`//[#@]\s*sourceMappingURL=\S+`)
)

// Review runs the automated checks on a theme package.
func Review(f Files) []ReviewCheck {
	var out []ReviewCheck
	add := func(key, status, detail string) {
		out = append(out, ReviewCheck{Key: key, Status: status, Detail: detail})
	}

	// Theme check (18 §10) clean.
	if errs := Errors(Check(f)); len(errs) > 0 {
		msgs := make([]string, 0, 5)
		for i, p := range errs {
			if i == 5 {
				break
			}
			msgs = append(msgs, p.Error())
		}
		add("theme_check", "fail", fmt.Sprintf("%d errors: %s", len(errs), strings.Join(msgs, "; ")))
	} else {
		add("theme_check", "pass", "")
	}

	// theme.json: name, version and license.
	var m struct {
		Manifest
		License string `json:"license"`
	}
	switch err := json.Unmarshal(f["theme.json"], &m); {
	case err != nil || m.Name == "":
		add("manifest", "fail", "theme.json needs a name, a version (like 1.0.0) and a license.")
	case !semverRe.MatchString(m.Version):
		add("manifest", "fail", "theme.json's version must look like 1.0.0.")
	default:
		add("manifest", "pass", "")
	}
	if strings.TrimSpace(m.License) == "" {
		add("license", "fail", `theme.json has no "license" (for example "commercial" or an SPDX id like "MIT").`)
	} else {
		add("license", "pass", m.License)
	}

	// Every template a store needs.
	var missing []string
	for _, t := range RequiredTemplates {
		if !f.has("templates/"+t+".json") && !f.has("templates/"+t+".liquid") {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		add("templates", "fail", "Missing templates: "+strings.Join(missing, ", "))
	} else {
		add("templates", "pass", "")
	}

	// Arabic and right-to-left: Arabic strings, and logical CSS properties.
	hasAr := false
	for p := range f {
		if strings.HasPrefix(p, "locales/ar") {
			hasAr = true
		}
	}
	if !hasAr {
		add("arabic", "fail", "No Arabic translations (locales/ar.json).")
	} else {
		add("arabic", "pass", "")
	}
	physical := 0
	var physicalIn []string
	for _, p := range f.Paths() {
		if strings.HasSuffix(p, ".css") || strings.HasSuffix(p, ".css.liquid") {
			if n := len(physicalCSS.FindAll(f[p], -1)); n > 0 {
				physical += n
				physicalIn = append(physicalIn, p)
			}
		}
	}
	if physical > 20 {
		add("rtl_css", "warn", fmt.Sprintf("%d left/right CSS properties in %s: use logical ones (margin-inline-start…) so the layout mirrors in Arabic.",
			physical, strings.Join(first(physicalIn), ", ")))
	} else {
		add("rtl_css", "pass", "")
	}

	// No tracking, and scripts only from the theme's own assets.
	tracked := map[string]bool{}
	external := map[string]bool{}
	for _, p := range f.Paths() {
		if IsBinary(p) {
			continue
		}
		low := bytes.ToLower(f[p])
		for _, t := range trackers {
			if bytes.Contains(low, []byte(t)) {
				tracked[p+" ("+t+")"] = true
			}
		}
		for _, m := range extScriptRe.FindAllSubmatch(f[p], -1) {
			external[p+" ("+string(m[2])+")"] = true
		}
	}
	if len(tracked) > 0 {
		add("tracking", "fail", "Loads tracking: "+strings.Join(first(keys(tracked)), ", ")+". Merchants add pixels themselves, with shoppers' consent.")
	} else {
		add("tracking", "pass", "")
	}
	if len(external) > 0 {
		add("external_scripts", "warn", "Loads scripts from other sites: "+strings.Join(first(keys(external)), ", "))
	} else {
		add("external_scripts", "pass", "")
	}

	// Minified JavaScript needs its source map.
	var minified []string
	for _, p := range f.Paths() {
		if path.Ext(p) != ".js" {
			continue
		}
		if isMinified(f[p]) && !sourceMapRef.Match(f[p]) {
			minified = append(minified, p)
		}
	}
	if len(minified) > 0 {
		add("minified_js", "fail", "Minified without a source map: "+strings.Join(first(minified), ", ")+
			". Ship readable code, or add a //# sourceMappingURL= to the published source.")
	} else {
		add("minified_js", "pass", "")
	}
	return out
}

// ReviewFailed reports whether any check failed.
func ReviewFailed(cs []ReviewCheck) bool {
	for _, c := range cs {
		if c.Status == "fail" {
			return true
		}
	}
	return false
}

// isMinified: long lines and few of them.
func isMinified(b []byte) bool {
	if len(b) < 2000 {
		return false
	}
	lines := bytes.Count(b, []byte("\n")) + 1
	return len(b)/lines > 300
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func first(s []string) []string {
	const n = 5
	if len(s) > n {
		return append(s[:n:n], fmt.Sprintf("and %d more", len(s)-n))
	}
	return s
}

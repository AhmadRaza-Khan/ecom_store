package apps

// App versions (specs-v2/43, pass 2): a partner app's bundle is a zip with
// sooquna.app.toml at its root and the app's extensions:
//
//	sooquna.app.toml
//	extensions/theme/blocks/<handle>.liquid   app blocks merchants add in the theme editor
//	extensions/theme/embeds/<handle>.liquid   app embeds (head or body), switched on per store
//	extensions/theme/assets/<file>            their CSS, JS and images (served by Sooquna)
//	extensions/theme/locales/<lang>.json      their strings
//
// The checks below run on upload; a version with a failed check is refused.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/sooquna/sooquna/internal/theme/liquidsyntax"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// ManifestFile is the manifest's name in a bundle.
const ManifestFile = "sooquna.app.toml"

// Bundle limits (the performance budget of 43 §6).
const (
	MaxBundleBytes = 10 << 20
	maxFileBytes   = 2 << 20
	maxLiquidBytes = 100 << 10
	maxScriptBytes = 200 << 10 // all JS assets together: they load on storefront pages
	maxBlocks      = 30
	maxEmbeds      = 10
	maxAdminLinks  = 5
)

// Manifest is sooquna.app.toml.
type Manifest struct {
	Name         string   `toml:"name" json:"name"`
	Handle       string   `toml:"handle" json:"handle"`
	Version      string   `toml:"version" json:"version"`
	AppURL       string   `toml:"app_url" json:"app_url"`
	RedirectURLs []string `toml:"redirect_urls" json:"redirect_urls"`
	Scopes       []string `toml:"scopes" json:"scopes"`
	APIVersion   string   `toml:"api_version" json:"api_version"`
	// Embedded: the app's admin pages open inside Sooquna's admin.
	Embedded bool             `toml:"embedded" json:"embedded"`
	Webhooks ManifestWebhooks `toml:"webhooks" json:"webhooks"`
	AppProxy *AppProxy        `toml:"app_proxy" json:"app_proxy,omitempty"`
	Admin    struct {
		Links []AdminLink `toml:"links" json:"links"`
	} `toml:"admin" json:"admin"`
}

type ManifestWebhooks struct {
	APIVersion    string                `toml:"api_version" json:"api_version"`
	Subscriptions []ManifestWebhookSubs `toml:"subscriptions" json:"subscriptions"`
	// Privacy: where the GDPR requests go (shop/redact 48 hours after an
	// uninstall, customers/redact, customers/data_request).
	Privacy struct {
		ShopRedactURL      string `toml:"shop_redact_url" json:"shop_redact_url,omitempty"`
		CustomersRedactURL string `toml:"customers_redact_url" json:"customers_redact_url,omitempty"`
	} `toml:"privacy" json:"privacy"`
}

type ManifestWebhookSubs struct {
	Topics []string `toml:"topics" json:"topics"`
	URI    string   `toml:"uri" json:"uri"`
}

// AppProxy forwards https://{store}/apps/{subpath}/… to URL, signed.
type AppProxy struct {
	URL     string `toml:"url" json:"url"`
	Subpath string `toml:"subpath" json:"subpath"`
}

// AdminLink is a page of the app in the store's admin (Apps › the app).
type AdminLink struct {
	Label string `toml:"label" json:"label"`
	Path  string `toml:"path" json:"path"`
}

// Check is one automated check of a version.
type Check struct {
	Key    string `json:"key"`
	Status string `json:"status"` // pass | warn | fail
	Detail string `json:"detail,omitempty"`
}

// Failed reports whether any check failed.
func Failed(cs []Check) bool {
	return slices.ContainsFunc(cs, func(c Check) bool { return c.Status == "fail" })
}

// Extension is what a version adds to a store.
type Extension struct {
	Kind   string         `json:"kind"` // theme_block | theme_embed | admin_link
	Handle string         `json:"handle"`
	Name   string         `json:"name"`
	Target string         `json:"target,omitempty"`
	Config map[string]any `json:"config,omitempty"`
}

// Bundle is a parsed, checked version.
type Bundle struct {
	Manifest   Manifest
	Files      map[string][]byte // extensions/… (not the manifest)
	Extensions []Extension
	Checks     []Check
	Size       int64
}

var (
	handleRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,48}[a-z0-9]$`)
	semverRe     = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	subpathRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,30}$`)
	assetRe      = regexp.MustCompile(`^extensions/theme/assets/[A-Za-z0-9._-]+\.(js|css|svg|png|jpe?g|webp|gif|woff2?|json)$`)
	localeRe     = regexp.MustCompile(`^extensions/theme/locales/[a-z]{2}(-[A-Z]{2})?(\.default)?\.json$`)
	liquidFileRe = regexp.MustCompile(`^extensions/theme/(blocks|embeds)/([a-z0-9][a-z0-9_-]{0,48})\.liquid$`)
	// Credentials that must never ship in a bundle stores download.
	secretRes = []*regexp.Regexp{
		regexp.MustCompile(`-----BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY-----`),
		regexp.MustCompile(`\b(sk|rk)_live_[0-9A-Za-z]{16,}`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bgh[pousr]_[0-9A-Za-z]{36}\b`),
		regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		regexp.MustCompile(`\bsooquna_(at|sk|code)_[0-9A-Za-z]{20,}`),
	}
	// Sooquna's own storefront paths under /apps/ (store features) are
	// reserved too: an app proxy never takes them over.
	reservedSubpaths = []string{"cart", "checkout", "account", "admin", "api", "cdn", "sooquna", "products", "collections", "pages", "blogs", "search",
		"wishlist", "reviews", "back-in-stock", "cod", "returns", "preorders", "order-changes", "rewards", "loyalty", "gift-cards", "offers"}
)

// ReadBundle unpacks and checks a version's zip. An error means the zip
// itself is unusable; check failures are in Bundle.Checks.
func ReadBundle(raw []byte) (Bundle, error) {
	b := Bundle{Files: map[string][]byte{}, Size: int64(len(raw))}
	if len(raw) > MaxBundleBytes {
		return b, fmt.Errorf("the bundle is over %d MB", MaxBundleBytes>>20)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return b, fmt.Errorf("not a zip file")
	}
	// One top folder (a zipped project directory) is fine.
	prefix := ""
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/"+ManifestFile) && strings.Count(f.Name, "/") == 1 {
			prefix = strings.TrimSuffix(f.Name, ManifestFile)
		}
	}
	var manifest []byte
	var unknown []string
	var total int64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := strings.TrimPrefix(f.Name, prefix)
		base := path.Base(name)
		if strings.HasPrefix(base, ".") || base == "README.md" || base == "LICENSE" || strings.HasPrefix(name, "__MACOSX/") {
			continue
		}
		if f.UncompressedSize64 > maxFileBytes {
			return b, fmt.Errorf("%s is over %d MB", name, maxFileBytes>>20)
		}
		total += int64(f.UncompressedSize64)
		if total > MaxBundleBytes {
			return b, fmt.Errorf("the bundle is over %d MB unpacked", MaxBundleBytes>>20)
		}
		if name != ManifestFile && !liquidFileRe.MatchString(name) && !assetRe.MatchString(name) && !localeRe.MatchString(name) && !fnFileRe.MatchString(name) &&
			!checkoutFileRe.MatchString(name) && !pixelFileRe.MatchString(name) {
			unknown = append(unknown, name)
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return b, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxFileBytes+1))
		_ = rc.Close()
		if err != nil {
			return b, err
		}
		if name == ManifestFile {
			manifest = data
		} else {
			b.Files[name] = data
		}
	}
	if manifest == nil {
		return b, fmt.Errorf("%s is missing at the bundle's root", ManifestFile)
	}
	add := func(key, status, detail string) {
		b.Checks = append(b.Checks, Check{Key: key, Status: status, Detail: detail})
	}
	if len(unknown) > 0 {
		add("files", "fail", "Not part of an app bundle: "+strings.Join(first(unknown, 5), ", "))
	} else {
		add("files", "pass", "")
	}
	if err := toml.Unmarshal(manifest, &b.Manifest); err != nil {
		add("manifest", "fail", "sooquna.app.toml: "+err.Error())
		return b, nil //nolint:nilerr // a manifest that doesn't parse is a failed check, reported in b.Checks
	}
	b.checkManifest(add)
	b.checkExtensions(add)
	b.checkCheckoutUI(add)
	b.checkPixels(add)
	b.checkSecrets(add)
	return b, nil
}

func first(xs []string, n int) []string {
	if len(xs) > n {
		return append(xs[:n:n], fmt.Sprintf("and %d more", len(xs)-n))
	}
	return xs
}

func httpsURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && u.Scheme == "https" && u.Host != "" && u.Fragment == "" && len(s) <= 2048
}

func (b *Bundle) checkManifest(add func(key, status, detail string)) {
	m := &b.Manifest
	m.Name, m.Handle, m.Version = strings.TrimSpace(m.Name), strings.TrimSpace(m.Handle), strings.TrimSpace(m.Version)
	var probs []string
	switch n := utf8.RuneCountInString(m.Name); {
	case n == 0:
		probs = append(probs, "name is missing")
	case n > 100:
		probs = append(probs, "name is over 100 characters")
	}
	if m.Handle != "" && !handleRe.MatchString(m.Handle) {
		probs = append(probs, "handle must be 3–50 lowercase letters, digits and dashes")
	}
	if !semverRe.MatchString(m.Version) {
		probs = append(probs, "version must look like 1.2.3")
	}
	if !httpsURL(m.AppURL) {
		probs = append(probs, "app_url must be an https:// address")
	}
	if len(m.RedirectURLs) == 0 || len(m.RedirectURLs) > 10 {
		probs = append(probs, "redirect_urls needs 1 to 10 addresses")
	}
	for _, r := range m.RedirectURLs {
		if !httpsURL(r) {
			probs = append(probs, "redirect_urls must be https:// addresses without a #fragment")
			break
		}
	}
	if m.APIVersion == "" {
		m.APIVersion = CurrentVersion
	}
	if _, ok := VersionOf(m.APIVersion); !ok {
		probs = append(probs, "api_version "+m.APIVersion+" isn't a Sooquna API version")
	}
	if len(probs) > 0 {
		add("manifest", "fail", strings.Join(probs, "; ")+".")
	} else {
		add("manifest", "pass", "")
	}

	// Access: every scope must exist; asking for a lot is flagged.
	scopes, err := cleanScopes(m.Scopes)
	switch {
	case err != nil:
		add("scopes", "fail", err.Error())
	case len(scopes) == 0:
		add("scopes", "fail", "scopes is empty: list the access the app needs.")
	default:
		m.Scopes = scopes
		writes := 0
		for _, s := range scopes {
			if strings.HasPrefix(s, "write_") {
				writes++
			}
		}
		if writes > 8 {
			add("scopes", "warn", fmt.Sprintf("The app asks to change %d kinds of data: merchants trust apps that ask for less.", writes))
		} else {
			add("scopes", "pass", "")
		}
	}

	// Webhooks.
	var wp []string
	if m.Webhooks.APIVersion == "" {
		m.Webhooks.APIVersion = m.APIVersion
	}
	seen := map[string]bool{}
	for _, sub := range m.Webhooks.Subscriptions {
		if !httpsURL(sub.URI) {
			wp = append(wp, "uri "+sub.URI+" must be https://")
		}
		for _, t := range sub.Topics {
			if _, ok := TopicOf(t); !ok {
				wp = append(wp, "unknown topic "+t)
			}
			if seen[t+" "+sub.URI] {
				wp = append(wp, "topic "+t+" is listed twice for the same uri")
			}
			seen[t+" "+sub.URI] = true
		}
	}
	for _, u := range []string{m.Webhooks.Privacy.ShopRedactURL, m.Webhooks.Privacy.CustomersRedactURL} {
		if u != "" && !httpsURL(u) {
			wp = append(wp, "privacy addresses must be https://")
		}
	}
	switch {
	case len(wp) > 0:
		add("webhooks", "fail", strings.Join(first(wp, 5), "; ")+".")
	case m.Webhooks.Privacy.ShopRedactURL == "":
		add("webhooks", "warn", "No webhooks.privacy.shop_redact_url: you won't hear when to delete a store's data after it uninstalls.")
	default:
		add("webhooks", "pass", "")
	}

	// App proxy.
	if p := m.AppProxy; p != nil {
		p.Subpath = strings.Trim(strings.TrimSpace(p.Subpath), "/")
		switch {
		case !httpsURL(p.URL):
			add("app_proxy", "fail", "app_proxy.url must be an https:// address.")
		case !subpathRe.MatchString(p.Subpath) || slices.Contains(reservedSubpaths, p.Subpath):
			add("app_proxy", "fail", "app_proxy.subpath must be 2–31 lowercase letters, digits and dashes, and not a reserved word.")
		default:
			add("app_proxy", "pass", "")
		}
	}

	// Admin links.
	var ap []string
	if len(m.Admin.Links) > maxAdminLinks {
		ap = append(ap, fmt.Sprintf("at most %d admin links", maxAdminLinks))
	}
	for i := range m.Admin.Links {
		l := &m.Admin.Links[i]
		l.Label, l.Path = strings.TrimSpace(l.Label), strings.TrimSpace(l.Path)
		if n := utf8.RuneCountInString(l.Label); n == 0 || n > 40 {
			ap = append(ap, "admin link labels are 1–40 characters")
		}
		if !strings.HasPrefix(l.Path, "/") || strings.HasPrefix(l.Path, "//") || len(l.Path) > 500 {
			ap = append(ap, "admin link paths start with / (on the app_url)")
		}
		b.Extensions = append(b.Extensions, Extension{Kind: "admin_link", Handle: fmt.Sprintf("link-%d", i+1), Name: l.Label, Target: l.Path})
	}
	if len(ap) > 0 {
		add("admin", "fail", strings.Join(first(ap, 3), "; ")+".")
	} else if len(m.Admin.Links) > 0 && !m.Embedded {
		add("admin", "warn", "Admin links open in a new tab: set embedded = true to show them inside Sooquna.")
	}
}

// embedSchema is an embed's {% schema %}: a theme schema plus where it goes.
type embedSchema struct {
	Name      string `json:"name"`
	Target    string `json:"target"`
	DefaultOn bool   `json:"default_on"`
}

func (b *Bundle) checkExtensions(add func(key, status, detail string)) {
	var lp, perf []string
	blocks, embeds := 0, 0
	var scripts int64
	names := make([]string, 0, len(b.Files))
	for p := range b.Files {
		names = append(names, p)
	}
	slices.Sort(names)
	for _, p := range names {
		src := b.Files[p]
		switch {
		case strings.HasSuffix(p, ".js") && assetRe.MatchString(p): // storefront assets (extensions have their own budgets)
			scripts += int64(len(src))
		case localeRe.MatchString(p):
			if !json.Valid(src) {
				lp = append(lp, p+": invalid JSON")
			}
		}
		m := liquidFileRe.FindStringSubmatch(p)
		if m == nil {
			continue
		}
		kind, handle := m[1], m[2]
		if len(src) > maxLiquidBytes {
			perf = append(perf, fmt.Sprintf("%s is over %d KB", p, maxLiquidBytes>>10))
		}
		if !utf8.Valid(src) {
			lp = append(lp, p+": not UTF-8")
			continue
		}
		if err := liquidsyntax.Check(p, src); err != nil {
			lp = append(lp, err.Error())
		}
		schema, probs := themepkg.ParseSchema(p, src)
		for _, pr := range probs {
			if pr.Severity == "error" {
				lp = append(lp, fmt.Sprintf("%s: %s", p, pr.Message))
			}
		}
		if schema == nil {
			schema = &themepkg.Schema{}
		}
		name := schema.Name
		if name == "" {
			name = handle
		}
		cfg := map[string]any{"settings": schema.Settings}
		if schema.Settings == nil {
			cfg["settings"] = []themepkg.Setting{}
		}
		if kind == "blocks" {
			blocks++
			b.Extensions = append(b.Extensions, Extension{Kind: "theme_block", Handle: handle, Name: name, Config: cfg})
			continue
		}
		embeds++
		var es embedSchema
		if raw, _, ok := themepkg.SchemaJSON(src); ok {
			_ = json.Unmarshal(raw, &es)
		}
		if es.Target != "head" && es.Target != "body" {
			lp = append(lp, p+`: an embed's schema needs "target": "head" or "body"`)
		}
		cfg["default_on"] = es.DefaultOn
		b.Extensions = append(b.Extensions, Extension{Kind: "theme_embed", Handle: handle, Name: name, Target: es.Target, Config: cfg})
	}
	if blocks > maxBlocks || embeds > maxEmbeds {
		perf = append(perf, fmt.Sprintf("at most %d blocks and %d embeds", maxBlocks, maxEmbeds))
	}
	if scripts > maxScriptBytes {
		perf = append(perf, fmt.Sprintf("JavaScript assets add up to %d KB (the budget is %d KB)", scripts>>10, maxScriptBytes>>10))
	}
	if len(lp) > 0 {
		add("theme_extension", "fail", strings.Join(first(lp, 5), "; ")+".")
	} else if blocks+embeds > 0 {
		add("theme_extension", "pass", fmt.Sprintf("%d blocks, %d embeds", blocks, embeds))
	}
	if len(perf) > 0 {
		add("performance", "fail", strings.Join(perf, "; ")+".")
	} else {
		add("performance", "pass", "")
	}
}

func (b *Bundle) checkSecrets(add func(key, status, detail string)) {
	var found []string
	for p, src := range b.Files {
		for _, re := range secretRes {
			if re.Match(src) {
				found = append(found, p)
				break
			}
		}
	}
	slices.Sort(found)
	if len(found) > 0 {
		add("secrets", "fail", "Looks like a key or password: "+strings.Join(first(found, 5), ", ")+". Keep credentials on your server.")
	} else {
		add("secrets", "pass", "")
	}
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

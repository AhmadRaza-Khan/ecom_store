// Package themepkg is the theme package format (specs 18 §1-4, §10): paths,
// schemas, JSON templates, the theme check, .zip import/export and loading
// the first-party library. No store or HTTP dependencies (tests and migrate
// use it).
package themepkg

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Limits (specs 18 §1).
const (
	MaxFiles      = 2000
	MaxTextBytes  = 5 << 20
	MaxAssetBytes = 20 << 20
	MaxThemes     = 20
	MaxBlocks     = 50
	MaxSections   = 256
)

var (
	dirs = map[string]*regexp.Regexp{
		"layout":       regexp.MustCompile(`^layout/[a-z0-9_-]+\.liquid$`),
		"templates":    regexp.MustCompile(`^templates/(customers/|metaobject/)?[a-z0-9_-]+(\.[a-z0-9_-]+)?\.(json|liquid)$|^templates/robots\.txt\.liquid$`),
		"sections":     regexp.MustCompile(`^sections/[a-z0-9_-]+\.(liquid|json)$`),
		"blocks":       regexp.MustCompile(`^blocks/_?[a-z0-9_-]+\.liquid$`),
		"snippets":     regexp.MustCompile(`^snippets/[a-z0-9_-]+\.liquid$`),
		"custom_pages": regexp.MustCompile(`^custom_pages/[a-z0-9-]+\.liquid$`),
		"assets":       regexp.MustCompile(`^assets/[A-Za-z0-9_.-]+\.(css|js|json|svg|png|jpg|jpeg|gif|webp|avif|ico|woff|woff2|ttf|otf|txt|liquid|mp4|webm|pdf)$`),
		"config":       regexp.MustCompile(`^config/settings_(schema|data)\.json$`),
		"locales":      regexp.MustCompile(`^locales/[a-z]{2}(-[A-Z]{2})?((\.default)?(\.schema)?|\.content)\.json$`),
	}
	binaryExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".ico": true,
		".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".mp4": true, ".webm": true, ".pdf": true}
)

// ValidPath reports whether p may be part of a theme.
func ValidPath(p string) bool {
	if p == "theme.json" {
		return true
	}
	dir, _, ok := strings.Cut(p, "/")
	re := dirs[dir]
	return ok && re != nil && re.MatchString(p) && !strings.Contains(p, "..")
}

// IsBinary: images and fonts (served as assets, never parsed).
func IsBinary(p string) bool { return binaryExt[strings.ToLower(path.Ext(p))] }

func Sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Manifest is theme.json.
type Manifest struct {
	Name             string   `json:"name"`
	Version          string   `json:"version"`
	Author           string   `json:"author"`
	SupportURL       string   `json:"support_url"`
	Description      string   `json:"description"`
	SupportedLocales []string `json:"supported_locales"`
	RTL              bool     `json:"rtl"`
	Default          bool     `json:"default"` // library: installed on new stores
}

// Files is a theme in memory: path → content.
type Files map[string][]byte

func (f Files) Paths() []string {
	out := make([]string, 0, len(f))
	for p := range f {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// ---------- schema ----------

var schemaRe = regexp.MustCompile(`(?s)\{%-?\s*schema\s*-?%\}(.*?)\{%-?\s*endschema\s*-?%\}`)

// SchemaJSON returns the {% schema %} body of a section, block or custom
// page, with the line it starts on (errors point at file + line).
func SchemaJSON(src []byte) (raw []byte, line int, ok bool) {
	m := schemaRe.FindSubmatchIndex(src)
	if m == nil {
		return nil, 0, false
	}
	return src[m[2]:m[3]], bytes.Count(src[:m[2]], []byte("\n")) + 1, true
}

// Setting is one input in a schema (specs 18 §4).
type Setting struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Label   string          `json:"label"`
	Default any             `json:"default"`
	Info    string          `json:"info"`
	Content string          `json:"content"`
	Options []SettingOption `json:"options"`
	Min     *float64        `json:"min"`
	Max     *float64        `json:"max"`
	Step    *float64        `json:"step"`
	Unit    string          `json:"unit"`
}

type SettingOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type BlockDef struct {
	Type     string    `json:"type"`
	Name     string    `json:"name"`
	Limit    int       `json:"limit"`
	Settings []Setting `json:"settings"`
	// Capability: the store feature this block belongs to (specs 39); it
	// renders only while that feature is on.
	Capability string `json:"capability,omitempty"`
}

type Preset struct {
	Name     string           `json:"name"`
	Settings map[string]any   `json:"settings"`
	Blocks   []map[string]any `json:"blocks"`
}

// Schema is a section's, theme block's or custom page's schema.
type Schema struct {
	Name       string            `json:"name"`
	Tag        string            `json:"tag"`
	Class      string            `json:"class"`
	Limit      int               `json:"limit"`
	Settings   []Setting         `json:"settings"`
	Blocks     []BlockDef        `json:"blocks"`
	MaxBlocks  int               `json:"max_blocks"`
	Presets    []Preset          `json:"presets"`
	EnabledOn  map[string]any    `json:"enabled_on"`
	DisabledOn map[string]any    `json:"disabled_on"`
	Layout     *string           `json:"layout"` // custom pages: "theme" or false/none
	SEO        map[string]string `json:"seo"`
	// Capability: the store feature this section/block belongs to (specs
	// 39); it renders only while that feature is on.
	Capability string `json:"capability,omitempty"`
}

var settingTypes = map[string]bool{
	"checkbox": true, "number": true, "radio": true, "range": true, "select": true, "text": true, "textarea": true,
	"article": true, "blog": true, "collection": true, "collection_list": true, "color": true, "color_background": true,
	"color_scheme": true, "color_scheme_group": true, "font_picker": true, "html": true, "image_picker": true, "video": true,
	"video_url": true, "link_list": true, "liquid": true, "metaobject": true, "metaobject_list": true, "page": true, "product": true,
	"product_list": true, "richtext": true, "inline_richtext": true, "text_alignment": true, "url": true, "custom_page": true,
	"header": true, "paragraph": true,
}

// SettingTypes lists the input setting types schemas can use (the docs
// reference must cover each, internal/render TestLiquidSpecCoversSettings).
func SettingTypes() []string {
	out := make([]string, 0, len(settingTypes))
	for t := range settingTypes {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

var idRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// Problem is one theme-check finding (file + line).
type Problem struct {
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Severity string `json:"severity"` // error | warning
	Message  string `json:"message"`
}

func (p Problem) Error() string {
	if p.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", p.Path, p.Line, p.Message)
	}
	return p.Path + ": " + p.Message
}

// ParseSchema decodes and validates a schema.
func ParseSchema(p string, src []byte) (*Schema, []Problem) {
	raw, line, ok := SchemaJSON(src)
	if !ok {
		return nil, nil
	}
	var s Schema
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&s); err != nil {
		l := line
		var se *json.SyntaxError
		if errorsAs(err, &se) {
			l += bytes.Count(raw[:min(int(se.Offset), len(raw))], []byte("\n"))
		}
		return nil, []Problem{{Path: p, Line: l, Severity: "error", Message: "invalid schema JSON: " + err.Error()}}
	}
	var probs []Problem
	bad := func(msg string) { probs = append(probs, Problem{Path: p, Line: line, Severity: "error", Message: msg}) }
	checkSettings := func(where string, ss []Setting) {
		seen := map[string]bool{}
		for _, st := range ss {
			if !settingTypes[st.Type] {
				bad(fmt.Sprintf("%s: unknown setting type %q", where, st.Type))
				continue
			}
			if st.Type == "header" || st.Type == "paragraph" {
				continue
			}
			if !idRe.MatchString(st.ID) {
				bad(fmt.Sprintf("%s: setting id %q must be lowercase letters, digits or _", where, st.ID))
			}
			if seen[st.ID] {
				bad(fmt.Sprintf("%s: duplicate setting id %q", where, st.ID))
			}
			seen[st.ID] = true
			if (st.Type == "select" || st.Type == "radio") && len(st.Options) == 0 {
				bad(fmt.Sprintf("%s: %q needs options", where, st.ID))
			}
		}
	}
	checkSettings("settings", s.Settings)
	for _, b := range s.Blocks {
		if b.Type == "" {
			bad("blocks: every block needs a type")
		}
		checkSettings("block "+b.Type, b.Settings)
	}
	if s.MaxBlocks > MaxBlocks {
		bad(fmt.Sprintf("max_blocks can be at most %d", MaxBlocks))
	}
	return &s, probs
}

func errorsAs(err error, target **json.SyntaxError) bool {
	se, ok := err.(*json.SyntaxError) //nolint:errorlint // json.Decoder returns it unwrapped
	if ok {
		*target = se
	}
	return ok
}

// Defaults returns a schema's setting defaults.
func Defaults(ss []Setting) map[string]any {
	out := map[string]any{}
	for _, s := range ss {
		if s.ID != "" {
			out[s.ID] = s.Default
		}
	}
	return out
}

// ---------- JSON templates ----------

type BlockData struct {
	Type       string               `json:"type"`
	Settings   map[string]any       `json:"settings,omitempty"`
	Disabled   bool                 `json:"disabled,omitempty"`
	Blocks     map[string]BlockData `json:"blocks,omitempty"`
	BlockOrder []string             `json:"block_order,omitempty"`
	Static     bool                 `json:"static,omitempty"`
}

type SectionData struct {
	Type       string               `json:"type"`
	Settings   map[string]any       `json:"settings,omitempty"`
	Disabled   bool                 `json:"disabled,omitempty"`
	Blocks     map[string]BlockData `json:"blocks,omitempty"`
	BlockOrder []string             `json:"block_order,omitempty"`
}

// Template is a JSON template (templates/*.json) or section group
// (sections/*-group.json).
type Template struct {
	Name     string                 `json:"name,omitempty"` // groups
	Type     string                 `json:"type,omitempty"` // groups: header | footer | overlay
	Layout   any                    `json:"layout,omitempty"`
	Wrapper  string                 `json:"wrapper,omitempty"`
	Sections map[string]SectionData `json:"sections"`
	Order    []string               `json:"order"`
}

func ParseTemplate(p string, src []byte) (*Template, []Problem) {
	var t Template
	if err := json.Unmarshal(src, &t); err != nil {
		return nil, []Problem{{Path: p, Severity: "error", Message: "invalid JSON: " + err.Error()}}
	}
	var probs []Problem
	if len(t.Order) > MaxSections {
		probs = append(probs, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("at most %d sections", MaxSections)})
	}
	for _, id := range t.Order {
		if _, ok := t.Sections[id]; !ok {
			probs = append(probs, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("order lists %q, which isn't in sections", id)})
		}
	}
	return &t, probs
}

// ---------- check ----------

// LiquidParser checks Liquid syntax; internal/render installs it (theme
// can't import render).
var LiquidParser func(path string, src []byte) error

// Check runs the theme check (specs 18 §10) over a whole theme.
func Check(f Files) []Problem {
	var probs []Problem
	add := func(p Problem) { probs = append(probs, p) }
	if len(f) > MaxFiles {
		add(Problem{Path: "/", Severity: "error", Message: fmt.Sprintf("a theme can have at most %d files", MaxFiles)})
	}
	for _, req := range []string{"layout/theme.liquid", "config/settings_schema.json"} {
		if _, ok := f[req]; !ok {
			add(Problem{Path: req, Severity: "error", Message: "required file is missing"})
		}
	}
	hasIndex := f["templates/index.json"] != nil || f["templates/index.liquid"] != nil
	if !hasIndex {
		add(Problem{Path: "templates/index.json", Severity: "error", Message: "required file is missing"})
	}
	for _, p := range f.Paths() {
		probs = append(probs, CheckFile(f, p)...)
	}
	return probs
}

// CheckFile checks one file in the context of its theme.
func CheckFile(f Files, p string) []Problem {
	src := f[p]
	var probs []Problem
	if !ValidPath(p) {
		return []Problem{{Path: p, Severity: "error", Message: "this file can't be part of a theme (unknown folder or file type)"}}
	}
	limit := MaxTextBytes
	if IsBinary(p) {
		limit = MaxAssetBytes
	}
	if len(src) > limit {
		probs = append(probs, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("file is larger than %d MB", limit>>20)})
	}
	if IsBinary(p) {
		return probs
	}
	switch {
	case strings.HasSuffix(p, ".json"):
		if strings.HasPrefix(p, "templates/") || (strings.HasPrefix(p, "sections/") && strings.HasSuffix(p, ".json")) {
			t, ps := ParseTemplate(p, src)
			probs = append(probs, ps...)
			if t != nil {
				for id, s := range t.Sections {
					if _, ok := f["sections/"+s.Type+".liquid"]; !ok {
						probs = append(probs, Problem{Path: p, Severity: "error", Message: fmt.Sprintf("section %q uses unknown type %q", id, s.Type)})
					}
				}
			}
		} else if !json.Valid(src) {
			probs = append(probs, Problem{Path: p, Severity: "error", Message: "invalid JSON"})
		}
	case strings.HasSuffix(p, ".liquid"):
		if LiquidParser != nil {
			if err := LiquidParser(p, src); err != nil {
				probs = append(probs, Problem{Path: p, Severity: "error", Message: err.Error(), Line: lineOf(err)})
			}
		}
		if strings.HasPrefix(p, "sections/") || strings.HasPrefix(p, "blocks/") || strings.HasPrefix(p, "custom_pages/") {
			_, ps := ParseSchema(p, src)
			probs = append(probs, ps...)
		}
		if bytes.Contains(src, []byte("{% include")) || bytes.Contains(src, []byte("{%- include")) {
			probs = append(probs, Problem{Path: p, Severity: "warning", Message: "include is deprecated: use render"})
		}
		for _, m := range imgTag.FindAllIndex(src, -1) {
			tag := src[m[0]:m[1]]
			if !bytes.Contains(tag, []byte("width")) || !bytes.Contains(tag, []byte("height")) {
				probs = append(probs, Problem{Path: p, Line: bytes.Count(src[:m[0]], []byte("\n")) + 1, Severity: "warning",
					Message: "<img> without width and height causes layout shift"})
			}
		}
	}
	return probs
}

var imgTag = regexp.MustCompile(`<img\b[^>]*>`)

var lineRe = regexp.MustCompile(`line (\d+)`)

func lineOf(err error) int {
	if m := lineRe.FindStringSubmatch(err.Error()); m != nil {
		var n int
		_, _ = fmt.Sscan(m[1], &n)
		return n
	}
	return 0
}

// Errors keeps the errors (warnings don't block a publish).
func Errors(ps []Problem) []Problem {
	out := []Problem{}
	for _, p := range ps {
		if p.Severity == "error" {
			out = append(out, p)
		}
	}
	return out
}

// ---------- zip ----------

// ReadZip unpacks an uploaded theme. A single top-level folder (how most
// themes are zipped) is stripped. Rejects traversal, links and unknown files.
func ReadZip(r io.ReaderAt, size int64) (Files, []Problem, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, nil, fmt.Errorf("not a zip file")
	}
	prefix := ""
	var names []string
	for _, zf := range zr.File {
		if !zf.FileInfo().IsDir() {
			names = append(names, zf.Name)
		}
	}
	if len(names) > 0 {
		first, _, ok := strings.Cut(names[0], "/")
		if ok && !slices.Contains([]string{"layout", "templates", "sections", "blocks", "snippets", "custom_pages", "assets", "config", "locales"}, first) {
			prefix = first + "/"
			for _, n := range names {
				if !strings.HasPrefix(n, prefix) {
					prefix = ""
					break
				}
			}
		}
	}
	files := Files{}
	var probs []Problem
	var total int64
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() || strings.HasPrefix(path.Base(zf.Name), ".") || strings.HasPrefix(zf.Name, "__MACOSX/") {
			continue
		}
		name := strings.TrimPrefix(zf.Name, prefix)
		if zf.Mode()&(1<<27) != 0 || zf.FileInfo().Mode().Type() != 0 { // symlinks and other non-regular files
			probs = append(probs, Problem{Path: name, Severity: "error", Message: "links aren't allowed in themes"})
			continue
		}
		if !ValidPath(name) {
			probs = append(probs, Problem{Path: name, Severity: "error", Message: "this file can't be part of a theme (unknown folder or file type)"})
			continue
		}
		if zf.UncompressedSize64 > MaxAssetBytes {
			probs = append(probs, Problem{Path: name, Severity: "error", Message: "file is too large"})
			continue
		}
		total += int64(zf.UncompressedSize64) //nolint:gosec // bounded above
		if total > 200<<20 {
			return nil, nil, fmt.Errorf("the theme is larger than 200 MB unpacked")
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, nil, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, MaxAssetBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, nil, err
		}
		files[name] = b
		if len(files) > MaxFiles {
			return nil, nil, fmt.Errorf("a theme can have at most %d files", MaxFiles)
		}
	}
	return files, probs, nil
}

// WriteZip packs a theme for download.
func WriteZip(w io.Writer, f Files) error {
	zw := zip.NewWriter(w)
	for _, p := range f.Paths() {
		fw, err := zw.Create(p)
		if err != nil {
			return err
		}
		if _, err := fw.Write(f[p]); err != nil {
			return err
		}
	}
	return zw.Close()
}

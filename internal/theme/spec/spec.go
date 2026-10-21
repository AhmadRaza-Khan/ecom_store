// Package spec is the machine-readable reference of Sooquna's theme
// language (specs 33 §2): every Liquid tag, filter and object, and every
// setting type a theme schema can use. One source feeds the code editor's
// autocomplete and hover docs (19) and the generated reference at
// sooquna.com/docs (web/marketing scripts/docs-reference.mjs).
//
// Tests in internal/render keep it honest: every filter and tag the
// renderer registers, every object it exposes and every setting type the
// theme validator accepts must have an entry, and every example must render
// to its recorded output (testdata/examples.golden.json).
package spec

import (
	"embed"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"sync"

	"gopkg.in/yaml.v3"
)

//go:embed *.yaml
var files embed.FS

// Param is one argument of a filter or tag.
type Param struct {
	Name        string `yaml:"name" json:"name"`
	Type        string `yaml:"type" json:"type"`
	Description string `yaml:"description" json:"description"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
}

// Example is Liquid that renders in the test theme. Its output is recorded
// in testdata/examples.golden.json under ID.
type Example struct {
	ID     string            `yaml:"-" json:"id"`
	Title  string            `yaml:"title,omitempty" json:"title,omitempty"`
	Liquid string            `yaml:"liquid" json:"liquid"`
	Files  map[string]string `yaml:"files,omitempty" json:"files,omitempty"` // extra theme files the example needs
	// Lang renders in another language (ar) to show localized output.
	Lang string `yaml:"lang,omitempty" json:"lang,omitempty"`
}

// Compatibility of an entry with other Liquid platforms (the porting guide's matrix).
const (
	CompatSame    = "same"    // works as on other Liquid platforms
	CompatPartial = "partial" // works, with the difference in Note
	CompatStub    = "stub"    // accepted so ported themes render; does nothing
	CompatOurs    = "sooquna" // Sooquna only
)

// Compat says how an entry relates to standard Liquid.
type Compat struct {
	Status string `yaml:"status" json:"status"`
	Note   string `yaml:"note,omitempty" json:"note,omitempty"`
}

// Entry is a tag or a filter.
type Entry struct {
	Name        string    `yaml:"name" json:"name"`
	Category    string    `yaml:"category" json:"category"`
	Summary     string    `yaml:"summary" json:"summary"`
	Description string    `yaml:"description,omitempty" json:"description,omitempty"`
	Syntax      string    `yaml:"syntax,omitempty" json:"syntax,omitempty"`
	Returns     string    `yaml:"returns,omitempty" json:"returns,omitempty"`
	Params      []Param   `yaml:"params,omitempty" json:"params,omitempty"`
	Examples    []Example `yaml:"examples,omitempty" json:"examples,omitempty"`
	Related     []string  `yaml:"related,omitempty" json:"related,omitempty"`
	Since       string    `yaml:"since" json:"since"`
	Deprecated  string    `yaml:"deprecated,omitempty" json:"deprecated,omitempty"` // what to use instead
	Compat      Compat    `yaml:"compat" json:"compat"`
}

// Property is one attribute of an object.
type Property struct {
	Name    string `yaml:"name" json:"name"`
	Type    string `yaml:"type" json:"type"`
	Summary string `yaml:"summary" json:"summary"`
}

// Object is a global variable or a type of value themes read.
type Object struct {
	Name        string     `yaml:"name" json:"name"`
	Category    string     `yaml:"category" json:"category"` // global | resource | template | theme | form
	Summary     string     `yaml:"summary" json:"summary"`
	Description string     `yaml:"description,omitempty" json:"description,omitempty"`
	Access      string     `yaml:"access" json:"access"` // where it's available
	Properties  []Property `yaml:"properties,omitempty" json:"properties,omitempty"`
	Examples    []Example  `yaml:"examples,omitempty" json:"examples,omitempty"`
	Related     []string   `yaml:"related,omitempty" json:"related,omitempty"`
	Since       string     `yaml:"since" json:"since"`
	Compat      Compat     `yaml:"compat" json:"compat"`
}

// Setting is an input setting type of a schema (settings_schema.json,
// section and block schemas).
type Setting struct {
	Type        string `yaml:"type" json:"type"`
	Category    string `yaml:"category" json:"category"` // basic | specialized | sidebar
	Summary     string `yaml:"summary" json:"summary"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Value       string `yaml:"value" json:"value"` // what Liquid receives
	JSON        string `yaml:"json" json:"json"`   // a schema example
	Liquid      string `yaml:"liquid,omitempty" json:"liquid,omitempty"`
	Since       string `yaml:"since" json:"since"`
	Compat      Compat `yaml:"compat" json:"compat"`
}

// Spec is the whole reference.
type Spec struct {
	Tags     []Entry   `json:"tags"`
	Filters  []Entry   `json:"filters"`
	Objects  []Object  `json:"objects"`
	Settings []Setting `json:"settings"`
}

var (
	once   sync.Once
	loaded Spec
	err    error
)

// Load parses the embedded reference (once).
func Load() (Spec, error) {
	once.Do(func() { loaded, err = load() })
	return loaded, err
}

// MustLoad is Load for callers that run after the tests guarantee the
// files parse.
func MustLoad() Spec {
	s, err := Load()
	if err != nil {
		panic(err)
	}
	return s
}

func read[T any](name string) ([]T, error) {
	b, err := files.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var out []T
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("spec: %s: %w", name, err)
	}
	return out, nil
}

var (
	nameRe    = regexp.MustCompile(`^[a-z_][a-z0-9_?]*$`)
	versionRe = regexp.MustCompile(`^\d+\.\d+$`)
	compats   = []string{CompatSame, CompatPartial, CompatStub, CompatOurs}
	// Categories group the docs sidebar (web/marketing scripts/docs-reference.mjs lists the same).
	categories = map[string][]string{
		"tag":     {"theme", "control", "iteration", "variable", "utility", "html"},
		"filter":  {"string", "math", "array", "html", "url", "media", "money", "date", "color", "font", "localization", "format", "hash"},
		"object":  {"global", "template", "resource", "theme", "form"},
		"setting": {"basic", "specialized", "sidebar"},
	}
)

func load() (Spec, error) {
	var s Spec
	var err error
	if s.Tags, err = read[Entry]("tags.yaml"); err != nil {
		return s, err
	}
	if s.Filters, err = read[Entry]("filters.yaml"); err != nil {
		return s, err
	}
	if s.Objects, err = read[Object]("objects.yaml"); err != nil {
		return s, err
	}
	if s.Settings, err = read[Setting]("settings.yaml"); err != nil {
		return s, err
	}
	check := func(kind, name, category, summary, since string, c Compat) error {
		switch {
		case !slices.Contains(categories[kind], category):
			return fmt.Errorf("spec: %s %q: category must be one of %v", kind, name, categories[kind])
		case !nameRe.MatchString(name):
			return fmt.Errorf("spec: %s %q: bad name", kind, name)
		case summary == "":
			return fmt.Errorf("spec: %s %q: no summary", kind, name)
		case !versionRe.MatchString(since):
			return fmt.Errorf("spec: %s %q: since must be like 1.0", kind, name)
		case !slices.Contains(compats, c.Status):
			return fmt.Errorf("spec: %s %q: compat.status must be one of %v", kind, name, compats)
		case c.Status != CompatSame && c.Note == "":
			return fmt.Errorf("spec: %s %q: compat.note explains a %s entry", kind, name, c.Status)
		}
		return nil
	}
	seen := map[string]bool{}
	for kind, list := range map[string][]Entry{"tag": s.Tags, "filter": s.Filters} {
		for i := range list {
			e := &list[i]
			if seen[kind+e.Name] {
				return s, fmt.Errorf("spec: %s %q listed twice", kind, e.Name)
			}
			seen[kind+e.Name] = true
			if err := check(kind, e.Name, e.Category, e.Summary, e.Since, e.Compat); err != nil {
				return s, err
			}
			for j := range e.Examples {
				e.Examples[j].ID = fmt.Sprintf("%s/%s/%d", kind, e.Name, j+1)
			}
		}
	}
	for i := range s.Objects {
		o := &s.Objects[i]
		if seen["object"+o.Name] {
			return s, fmt.Errorf("spec: object %q listed twice", o.Name)
		}
		seen["object"+o.Name] = true
		if err := check("object", o.Name, o.Category, o.Summary, o.Since, o.Compat); err != nil {
			return s, err
		}
		for j := range o.Examples {
			o.Examples[j].ID = fmt.Sprintf("object/%s/%d", o.Name, j+1)
		}
	}
	for _, st := range s.Settings {
		if seen["setting"+st.Type] {
			return s, fmt.Errorf("spec: setting %q listed twice", st.Type)
		}
		seen["setting"+st.Type] = true
		if err := check("setting", st.Type, st.Category, st.Summary, st.Since, st.Compat); err != nil {
			return s, err
		}
	}
	sort.Slice(s.Tags, func(i, j int) bool { return s.Tags[i].Name < s.Tags[j].Name })
	sort.Slice(s.Filters, func(i, j int) bool { return s.Filters[i].Name < s.Filters[j].Name })
	sort.Slice(s.Objects, func(i, j int) bool { return s.Objects[i].Name < s.Objects[j].Name })
	sort.Slice(s.Settings, func(i, j int) bool { return s.Settings[i].Type < s.Settings[j].Type })
	return s, nil
}

// Examples lists every example with its ID.
func (s Spec) Examples() []Example {
	var out []Example
	for _, l := range [][]Entry{s.Tags, s.Filters} {
		for _, e := range l {
			out = append(out, e.Examples...)
		}
	}
	for _, o := range s.Objects {
		out = append(out, o.Examples...)
	}
	return out
}

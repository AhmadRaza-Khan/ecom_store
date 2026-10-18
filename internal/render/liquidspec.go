package render

import (
	"sync"

	"github.com/osteele/liquid"

	"github.com/sooquna/sooquna/internal/theme/spec"
)

// The Liquid reference the code editor uses for autocomplete and hover
// docs (specs 19 §1) comes from internal/theme/spec, which also feeds the
// docs site (33). Every filter and tag registered here must be listed there
// (TestLiquidSpecCovers*).

var (
	registeredFilters sync.Map // name → true; filled by addFilters and the standard filters
	registeredTags    sync.Map // name → true; filled by addTags
)

func registerTag(e *liquid.Engine, name string, fn liquid.Renderer) {
	registeredTags.Store(name, true)
	e.RegisterTag(name, fn)
}

func registerBlock(e *liquid.Engine, name string, fn liquid.Renderer) {
	registeredTags.Store(name, true)
	e.RegisterBlock(name, fn)
}

type SpecItem struct {
	Name       string `json:"name"`
	Summary    string `json:"summary"`
	Syntax     string `json:"syntax,omitempty"`
	Deprecated string `json:"deprecated,omitempty"`
}

type SpecObject struct {
	Name       string     `json:"name"`
	Summary    string     `json:"summary"`
	Properties []SpecItem `json:"properties,omitempty"`
}

type LiquidSpecDoc struct {
	Tags    []SpecItem   `json:"tags"`
	Filters []SpecItem   `json:"filters"`
	Objects []SpecObject `json:"objects"`
}

var editorSpec = sync.OnceValue(func() LiquidSpecDoc {
	s := spec.MustLoad()
	entries := func(l []spec.Entry) []SpecItem {
		out := make([]SpecItem, 0, len(l))
		for _, e := range l {
			out = append(out, SpecItem{Name: e.Name, Summary: e.Summary, Syntax: e.Syntax, Deprecated: e.Deprecated})
		}
		return out
	}
	doc := LiquidSpecDoc{Tags: entries(s.Tags), Filters: entries(s.Filters), Objects: make([]SpecObject, 0, len(s.Objects))}
	for _, o := range s.Objects {
		so := SpecObject{Name: o.Name, Summary: o.Summary}
		for _, p := range o.Properties {
			so.Properties = append(so.Properties, SpecItem{Name: p.Name, Summary: p.Summary})
		}
		doc.Objects = append(doc.Objects, so)
	}
	return doc
})

// LiquidSpec is the editor's Liquid reference.
func LiquidSpec() LiquidSpecDoc { return editorSpec() }

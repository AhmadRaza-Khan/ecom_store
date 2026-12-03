package functions

// The input query: a function says which data it needs, in GraphQL
// selection syntax, and gets exactly that as JSON. Only reading is possible
// (it's projected over a snapshot the platform builds), so the query has no
// variables, fragments or mutations: fields, nested selections, aliases,
// and string arguments for metafield(namespace: "…", key: "…").
//
//	query Input {
//	  cart {
//	    lines { id quantity merchandise { sku product { handle vip: metafield(namespace: "custom", key: "vip") { value } } } }
//	    cost { subtotal }
//	  }
//	  settings
//	}

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// Field is one selected field.
type Field struct {
	Alias string
	Name  string
	Args  map[string]string
	Sel   []Field
}

func (f Field) key() string {
	if f.Alias != "" {
		return f.Alias
	}
	return f.Name
}

// Query is a parsed input query.
type Query struct{ Fields []Field }

const maxQueryDepth = 8

// ParseQuery parses an input query.
func ParseQuery(src string) (Query, error) {
	p := &parser{src: src}
	p.skip()
	if p.word("query") {
		p.skip()
		if p.peekName() {
			p.name()
			p.skip()
		}
	}
	fields, err := p.selection(0)
	if err != nil {
		return Query{}, err
	}
	p.skip()
	if p.i < len(p.src) {
		return Query{}, p.errf("unexpected %q", p.src[p.i:min(len(p.src), p.i+10)])
	}
	return Query{Fields: fields}, nil
}

type parser struct {
	src string
	i   int
}

func (p *parser) errf(format string, a ...any) error {
	line := 1 + strings.Count(p.src[:p.i], "\n")
	return fmt.Errorf("input query, line %d: %s", line, fmt.Sprintf(format, a...))
}

func (p *parser) skip() {
	for p.i < len(p.src) {
		c := p.src[p.i]
		switch c {
		case '#':
			for p.i < len(p.src) && p.src[p.i] != '\n' {
				p.i++
			}
		case ' ', '\t', '\n', '\r', ',':
			p.i++
		default:
			return
		}
	}
}

func (p *parser) peekName() bool {
	return p.i < len(p.src) && (p.src[p.i] == '_' || unicode.IsLetter(rune(p.src[p.i])))
}

func (p *parser) name() string {
	start := p.i
	for p.i < len(p.src) {
		c := rune(p.src[p.i])
		if c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			break
		}
		p.i++
	}
	return p.src[start:p.i]
}

func (p *parser) word(w string) bool {
	if strings.HasPrefix(p.src[p.i:], w) {
		end := p.i + len(w)
		if end == len(p.src) || (p.src[end] != '_' && !unicode.IsLetter(rune(p.src[end])) && !unicode.IsDigit(rune(p.src[end]))) {
			p.i = end
			return true
		}
	}
	return false
}

func (p *parser) selection(depth int) ([]Field, error) {
	if depth > maxQueryDepth {
		return nil, p.errf("the query is nested too deeply")
	}
	if p.i >= len(p.src) || p.src[p.i] != '{' {
		return nil, p.errf("expected {")
	}
	p.i++
	var out []Field
	seen := map[string]bool{}
	for {
		p.skip()
		if p.i >= len(p.src) {
			return nil, p.errf("missing }")
		}
		if p.src[p.i] == '}' {
			p.i++
			if len(out) == 0 {
				return nil, p.errf("an empty selection")
			}
			return out, nil
		}
		if !p.peekName() {
			return nil, p.errf("expected a field name")
		}
		f := Field{Name: p.name()}
		p.skip()
		if p.i < len(p.src) && p.src[p.i] == ':' {
			p.i++
			p.skip()
			if !p.peekName() {
				return nil, p.errf("expected a field name after %s:", f.Name)
			}
			f.Alias, f.Name = f.Name, p.name()
			p.skip()
		}
		if p.i < len(p.src) && p.src[p.i] == '(' {
			args, err := p.args()
			if err != nil {
				return nil, err
			}
			f.Args = args
			p.skip()
		}
		if p.i < len(p.src) && p.src[p.i] == '{' {
			sel, err := p.selection(depth + 1)
			if err != nil {
				return nil, err
			}
			f.Sel = sel
		}
		if seen[f.key()] {
			return nil, p.errf("%s is selected twice (use an alias)", f.key())
		}
		seen[f.key()] = true
		out = append(out, f)
	}
}

func (p *parser) args() (map[string]string, error) {
	p.i++ // (
	out := map[string]string{}
	for {
		p.skip()
		if p.i >= len(p.src) {
			return nil, p.errf("missing )")
		}
		if p.src[p.i] == ')' {
			p.i++
			return out, nil
		}
		if !p.peekName() {
			return nil, p.errf("expected an argument name")
		}
		n := p.name()
		p.skip()
		if p.i >= len(p.src) || p.src[p.i] != ':' {
			return nil, p.errf("expected : after %s", n)
		}
		p.i++
		p.skip()
		if p.i >= len(p.src) || p.src[p.i] != '"' {
			return nil, p.errf("argument %s needs a \"string\"", n)
		}
		p.i++
		start := p.i
		for p.i < len(p.src) && p.src[p.i] != '"' {
			if p.src[p.i] == '\\' || p.src[p.i] == '\n' {
				return nil, p.errf("argument %s: no escapes or line breaks", n)
			}
			p.i++
		}
		if p.i >= len(p.src) {
			return nil, p.errf("unterminated string")
		}
		out[n] = p.src[start:p.i]
		p.i++
	}
}

// ---------- schema ----------

// Type describes what a field holds, for checking a query at upload.
type Type struct {
	Leaf   bool             // a value (string, number, bool, or any JSON)
	List   bool             // a list of Of
	Of     *Type            // list element
	Fields map[string]*Type // an object's fields
	// Metafields: the object takes metafield(namespace, key) { value type }.
	Metafields bool
}

func obj(fields map[string]*Type) *Type { return &Type{Fields: fields} }
func list(of *Type) *Type               { return &Type{List: true, Of: of} }

var leaf = &Type{Leaf: true}

var metafieldType = obj(map[string]*Type{"value": leaf, "type": leaf})

func withMeta(t *Type) *Type { t.Metafields = true; return t }

// Check reports the fields a query asks for that the target doesn't have.
func (q Query) Check(root *Type) error {
	return checkSel(root, q.Fields, "")
}

func checkSel(t *Type, fields []Field, path string) error {
	for t.List {
		t = t.Of
	}
	for _, f := range fields {
		where := strings.TrimPrefix(path+"."+f.Name, ".")
		if f.Name == "metafield" && t.Metafields {
			if f.Args["namespace"] == "" || f.Args["key"] == "" || len(f.Args) != 2 {
				return fmt.Errorf("input query: %s needs namespace and key", where)
			}
			if len(f.Sel) == 0 {
				return fmt.Errorf("input query: select value or type of %s", where)
			}
			if err := checkSel(metafieldType, f.Sel, where); err != nil {
				return err
			}
			continue
		}
		ft, ok := t.Fields[f.Name]
		if !ok {
			return fmt.Errorf("input query: there's no field %s", where)
		}
		if len(f.Args) > 0 {
			return fmt.Errorf("input query: %s takes no arguments", where)
		}
		inner := ft
		for inner.List {
			inner = inner.Of
		}
		switch {
		case inner.Leaf && len(f.Sel) > 0:
			return fmt.Errorf("input query: %s has no fields to select", where)
		case !inner.Leaf && len(f.Sel) == 0:
			return fmt.Errorf("input query: select fields of %s", where)
		case !inner.Leaf:
			if err := checkSel(ft, f.Sel, where); err != nil {
				return err
			}
		}
	}
	return nil
}

// Metafields lists the metafields a query asks for, by the object's path
// (e.g. "cart.lines.merchandise.product") → "namespace.key".
func (q Query) Metafields() map[string][]string {
	out := map[string][]string{}
	var walk func(fields []Field, path string)
	walk = func(fields []Field, path string) {
		for _, f := range fields {
			if f.Name == "metafield" {
				out[path] = append(out[path], f.Args["namespace"]+"."+f.Args["key"])
				continue
			}
			walk(f.Sel, strings.TrimPrefix(path+"."+f.Name, "."))
		}
	}
	walk(q.Fields, "")
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// ---------- projection ----------

// Node is the snapshot: maps, slices and values. An object can carry its
// metafields under the "__metafields" key: "namespace.key" → {value, type}.
type Node = map[string]any

const metafieldsKey = "__metafields"

// Project returns what the query selects from the snapshot.
func (q Query) Project(root Node) map[string]any {
	return projectObj(root, q.Fields)
}

func projectObj(n Node, fields []Field) map[string]any {
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		if f.Name == "metafield" {
			mf, _ := n[metafieldsKey].(map[string]Node)
			if m, ok := mf[f.Args["namespace"]+"."+f.Args["key"]]; ok {
				out[f.key()] = projectObj(m, f.Sel)
			} else {
				out[f.key()] = nil
			}
			continue
		}
		out[f.key()] = projectValue(n[f.Name], f.Sel)
	}
	return out
}

func projectValue(v any, sel []Field) any {
	if len(sel) == 0 {
		return v
	}
	switch x := v.(type) {
	case Node:
		return projectObj(x, sel)
	case []Node:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = projectObj(e, sel)
		}
		return out
	}
	return nil
}

// ---------- what to build ----------

// Need is what a target's functions ask for together, so the snapshot only
// loads that: metafields by object path, and the paths selected.
type Need struct {
	Metafields map[string][]string // "cart.lines.merchandise.product" → ["custom.vip", …]
	paths      map[string]bool
}

// NeedOf merges the queries of fns.
func NeedOf(fns []Function) Need {
	n := Need{Metafields: map[string][]string{}, paths: map[string]bool{}}
	for _, f := range fns {
		for path, keys := range f.Query.Metafields() {
			for _, k := range keys {
				if !slices.Contains(n.Metafields[path], k) {
					n.Metafields[path] = append(n.Metafields[path], k)
				}
			}
		}
		var walk func(fields []Field, path string)
		walk = func(fields []Field, path string) {
			for _, fd := range fields {
				p := strings.TrimPrefix(path+"."+fd.Name, ".")
				n.paths[p] = true
				walk(fd.Sel, p)
			}
		}
		walk(f.Query.Fields, "")
	}
	return n
}

// Wants reports whether any function selects path (e.g. "cart.buyer.customer").
func (n Need) Wants(path string) bool { return n.paths[path] }

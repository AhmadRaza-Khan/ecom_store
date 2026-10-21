package render

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/osteele/liquid/values"
)

// Obj is a Liquid object (Sooquna "drop"): fixed fields plus lazily loaded
// ones, computed once per render. It implements values.Value so templates
// can use snake_case properties.
type Obj struct {
	kind   string
	fields map[string]any
	lazy   func(key string) (any, bool)
	str    string // what {{ obj }} prints
	// page loads one page of a list property (paginate tag).
	page func(key string, offset, limit int) ([]any, int)
	// iter makes the object iterable too ({% for c in collections %}).
	iter  func() []any
	items []any
}

func (o *Obj) list() []any {
	if o.items == nil && o.iter != nil {
		o.items = nonNil(o.iter())
	}
	return o.items
}

// Len and Index make iterable objects work in for loops.
func (o *Obj) Len() int        { return len(o.list()) }
func (o *Obj) Index(i int) any { return o.list()[i] }

func newObj(kind, str string, fields map[string]any) *Obj {
	if fields == nil {
		fields = map[string]any{}
	}
	// Sooquna's object_type on searchable resources (search results mix them).
	switch kind {
	case "product", "collection", "page", "article", "blog":
		if _, ok := fields["object_type"]; !ok {
			fields["object_type"] = kind
		}
	}
	return &Obj{kind: kind, str: str, fields: fields}
}

// Get returns a property (nil when missing).
func (o *Obj) Get(key string) any {
	if o == nil {
		return nil
	}
	if v, ok := o.fields[key]; ok {
		return v
	}
	if o.iter != nil {
		switch key {
		case "size":
			return len(o.list())
		case "first":
			if l := o.list(); len(l) > 0 {
				return l[0]
			}
		}
	}
	if o.lazy != nil {
		if v, ok := o.lazy(key); ok {
			o.fields[key] = v
			return v
		}
	}
	return nil
}

func (o *Obj) Set(key string, v any) {
	if p, ok := v.(*Obj); ok && p == nil {
		v = nil // a typed nil would be truthy-looking and crash json
	}
	o.fields[key] = v
}

func (o *Obj) Str(key string) string {
	if s, ok := o.Get(key).(string); ok {
		return s
	}
	return ""
}

// ---------- values.Value ----------

func (o *Obj) Interface() any { return o }
func (o *Obj) Int() int       { return 0 }
func (o *Obj) Equal(v values.Value) bool {
	other, ok := v.Interface().(*Obj)
	if ok {
		return other == o || (o.fields["id"] != nil && fmt.Sprint(other.fields["id"]) == fmt.Sprint(o.fields["id"]))
	}
	if s, ok := v.Interface().(string); ok {
		return s == o.str
	}
	return false
}
func (o *Obj) Less(values.Value) bool { return false }
func (o *Obj) Contains(v values.Value) bool {
	k, ok := v.Interface().(string)
	return ok && o.Get(k) != nil
}
func (o *Obj) IndexValue(v values.Value) values.Value { return o.PropertyValue(v) }
func (o *Obj) PropertyValue(v values.Value) values.Value {
	k, ok := v.Interface().(string)
	if !ok || strings.HasPrefix(k, "__") { // internal fields stay internal
		return values.ValueOf(nil)
	}
	return values.ValueOf(o.Get(k))
}
func (o *Obj) Test() bool { return o != nil }

// String is what {{ obj }} prints. Value receiver: the library prints the
// struct behind the pointer.
func (o Obj) String() string { return o.str }
func (o *Obj) MarshalJSON() ([]byte, error) {
	out := map[string]any{}
	keys := make([]string, 0, len(o.fields))
	for k := range o.fields {
		if strings.HasPrefix(k, "__") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch v := o.fields[k].(type) {
		case *Obj: // nested objects are referenced, not inlined (cycles)
			if v == nil {
				out[k] = nil
			} else if id, ok := v.fields["id"]; ok {
				out[k+"_id"] = id
			}
		case values.SafeValue:
			out[k] = v.Value
		default:
			out[k] = v
		}
	}
	return json.Marshal(out)
}

var _ values.Value = (*Obj)(nil)

// list converts typed slices into []any for Liquid.
func list[T any](in []T) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

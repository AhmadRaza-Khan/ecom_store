package flows

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

// Data is a run's data: the trigger's record ("order", "customer"…), "shop",
// "now", and in a loop the current element ("item").
type Data map[string]any

// lookup resolves a dotted path ("order.shipping_address.city").
func (d Data) lookup(path string) (any, bool) {
	var cur any = map[string]any(d)
	for _, part := range strings.Split(strings.TrimSpace(path), ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// with returns a copy of d with key set (a loop's current element).
func (d Data) with(key string, v any) Data {
	out := make(Data, len(d)+1)
	for k, x := range d {
		out[k] = x
	}
	out[key] = v
	return out
}

// toData turns a service's value into Data (its JSON shape).
func toData(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return map[string]any{}
	}
	return m
}

// Eval checks a condition against the data.
func Eval(c Cond, d Data) bool {
	switch {
	case len(c.All) > 0:
		for _, sub := range c.All {
			if !Eval(sub, d) {
				return false
			}
		}
		return true
	case len(c.Any) > 0:
		for _, sub := range c.Any {
			if Eval(sub, d) {
				return true
			}
		}
		return false
	}
	v, ok := d.lookup(c.Field)
	switch c.Op {
	case "is_empty":
		return !ok || empty(v)
	case "is_not_empty":
		return ok && !empty(v)
	case "any", "all", "none":
		list, _ := v.([]any)
		if c.Where == nil {
			return false
		}
		matched := 0
		for _, el := range list {
			if Eval(*c.Where, d.with("item", el)) {
				matched++
			}
		}
		switch c.Op {
		case "any":
			return matched > 0
		case "all":
			return len(list) > 0 && matched == len(list)
		default:
			return matched == 0
		}
	}
	if !ok {
		// A missing field equals nothing: only "not equal" and "doesn't
		// contain" hold.
		return c.Op == "neq" || c.Op == "not_contains" || c.Op == "not_in"
	}
	want := render(fmt.Sprint(valueOr(c.Value, "")), d)
	switch c.Op {
	case "eq":
		return equal(v, want)
	case "neq":
		return !equal(v, want)
	case "gt", "gte", "lt", "lte":
		a, okA := number(v)
		b, okB := number(want)
		if !okA || !okB {
			return false
		}
		cmp := a.Cmp(b)
		return map[string]bool{"gt": cmp > 0, "gte": cmp >= 0, "lt": cmp < 0, "lte": cmp <= 0}[c.Op]
	case "contains", "not_contains":
		has := contains(v, want)
		return has == (c.Op == "contains")
	case "starts_with":
		return strings.HasPrefix(strings.ToLower(text(v)), strings.ToLower(want))
	case "in", "not_in":
		in := false
		for _, x := range strings.Split(want, ",") {
			if equal(v, strings.TrimSpace(x)) {
				in = true
			}
		}
		return in == (c.Op == "in")
	}
	return false
}

func valueOr(v, def any) any {
	if v == nil {
		return def
	}
	return v
}

func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

func text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		r := new(big.Rat).SetFloat64(x)
		if r != nil && r.IsInt() {
			return r.Num().String()
		}
		return fmt.Sprint(x)
	case []any:
		parts := make([]string, 0, len(x))
		for _, el := range x {
			parts = append(parts, text(el))
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
	return fmt.Sprint(v)
}

func number(v any) (*big.Rat, bool) {
	switch x := v.(type) {
	case float64:
		r := new(big.Rat).SetFloat64(x)
		return r, r != nil
	case string:
		return new(big.Rat).SetString(strings.TrimSpace(x))
	case bool:
		if x {
			return big.NewRat(1, 1), true
		}
		return new(big.Rat), true
	}
	return nil, false
}

// equal: numbers compare as numbers, booleans as "true"/"false", text
// ignoring case; a list equals when any element does.
func equal(v any, want string) bool {
	if list, ok := v.([]any); ok {
		for _, el := range list {
			if equal(el, want) {
				return true
			}
		}
		return false
	}
	if a, ok := number(v); ok {
		if b, ok := number(want); ok {
			return a.Cmp(b) == 0
		}
	}
	return strings.EqualFold(strings.TrimSpace(text(v)), strings.TrimSpace(want))
}

// contains: a list contains the element; text contains the substring.
func contains(v any, want string) bool {
	if list, ok := v.([]any); ok {
		for _, el := range list {
			if equal(el, want) {
				return true
			}
		}
		return false
	}
	return strings.Contains(strings.ToLower(text(v)), strings.ToLower(want))
}

var placeholder = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.]+)\s*\}\}`)

// render fills {{path}} placeholders with the data's values.
func render(s string, d Data) string {
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		path := placeholder.FindStringSubmatch(m)[1]
		v, ok := d.lookup(path)
		if !ok {
			return ""
		}
		return text(v)
	})
}

// renderParams fills the placeholders in an action's inputs.
func renderParams(p map[string]any, d Data) map[string]any {
	out := make(map[string]any, len(p))
	for k, v := range p {
		switch x := v.(type) {
		case string:
			out[k] = render(x, d)
		case []any:
			list := make([]any, 0, len(x))
			for _, el := range x {
				if s, ok := el.(string); ok {
					list = append(list, render(s, d))
				} else {
					list = append(list, el)
				}
			}
			out[k] = list
		default:
			out[k] = v
		}
	}
	return out
}

// strParam, intParam, boolParam, tagsParam read rendered inputs.
func strParam(p map[string]any, k string) string { return strings.TrimSpace(text(p[k])) }

func intParam(p map[string]any, k string, def int) int {
	r, ok := number(p[k])
	if !ok {
		return def
	}
	f, _ := r.Float64()
	return int(f)
}

func boolParam(p map[string]any, k string) bool {
	switch x := p[k].(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1" || x == "yes"
	}
	return false
}

func tagsParam(p map[string]any) []string {
	const k = "tags"
	var raw []string
	switch x := p[k].(type) {
	case []any:
		for _, el := range x {
			raw = append(raw, text(el))
		}
	case string:
		raw = strings.Split(x, ",")
	}
	var out []string
	seen := map[string]bool{}
	for _, t := range raw {
		t = strings.TrimSpace(t)
		if t != "" && len(t) <= 255 && !seen[strings.ToLower(t)] {
			seen[strings.ToLower(t)] = true
			out = append(out, t)
		}
	}
	return out
}

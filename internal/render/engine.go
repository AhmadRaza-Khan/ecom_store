// Package render is the storefront renderer (specs 17/18): it runs a store's
// theme — Liquid templates, JSON templates, sections and blocks — against
// lazy store data and serves the Sooquna-compatible storefront routes.
package render

import (
	"fmt"
	"io"
	"reflect"

	"github.com/osteele/liquid"
	"github.com/osteele/liquid/filters"
	"github.com/osteele/liquid/render"
	"github.com/osteele/liquid/values"

	"github.com/sooquna/sooquna/internal/theme/liquidsyntax"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// html marks trusted output (our own filters, sanitized rich text): it isn't
// escaped. Themes can't make it: `safe` and `raw` output are locked down.
func html(s string) values.SafeValue { return values.SafeValue{Value: s} }

// unsafe returns the plain value behind trusted output, so filters see text.
func unsafe(v any) any {
	if sv, ok := v.(values.SafeValue); ok {
		return sv.Value
	}
	return v
}

var anyType = reflect.TypeOf((*any)(nil)).Elem()

// wrapFilter lets every filter accept trusted HTML (and our objects) as its
// input: the value is unwrapped and converted to the filter's own type.
func wrapFilter(fn any) any {
	fv := reflect.ValueOf(fn)
	ft := fv.Type()
	if ft.Kind() != reflect.Func || ft.NumIn() == 0 {
		return fn
	}
	in := make([]reflect.Type, ft.NumIn())
	for i := range in {
		in[i] = ft.In(i)
	}
	first := in[0]
	in[0] = anyType
	out := make([]reflect.Type, ft.NumOut())
	for i := range out {
		out[i] = ft.Out(i)
	}
	nt := reflect.FuncOf(in, out, ft.IsVariadic())
	return reflect.MakeFunc(nt, func(args []reflect.Value) []reflect.Value {
		a := unsafe(args[0].Interface())
		var v reflect.Value
		switch {
		case first == anyType:
			v = reflect.New(anyType).Elem()
			if a != nil {
				v.Set(reflect.ValueOf(a))
			}
		case a == nil:
			v = reflect.Zero(first)
		case first.Kind() == reflect.String && isObj(a):
			v = reflect.ValueOf(a.(*Obj).String()).Convert(first)
		default:
			c, err := values.Convert(a, first)
			if err != nil || c == nil {
				v = reflect.Zero(first)
			} else {
				v = reflect.ValueOf(c)
				if v.Type() != first && v.Type().ConvertibleTo(first) {
					v = v.Convert(first)
				}
			}
		}
		safe, wasSafe := args[0].Interface().(values.SafeValue)
		args[0] = v
		var res []reflect.Value
		if ft.IsVariadic() {
			res = fv.CallSlice(args)
		} else {
			res = fv.Call(args)
		}
		// A filter that hands trusted HTML back unchanged (default, strip on
		// clean markup…) keeps it trusted: `img | image_tag | default: x`
		// must not print the tag as text.
		if wasSafe && len(res) > 0 && out[0] == anyType {
			if r, ok := res[0].Interface().(string); ok && r == str(safe.Value) {
				res[0] = reflect.New(anyType).Elem()
				res[0].Set(reflect.ValueOf(html(r)))
			}
		}
		return res
	}).Interface()
}

func isObj(v any) bool {
	_, ok := v.(*Obj)
	return ok
}

type wrappedDict struct{ e *liquid.Engine }

func (d wrappedDict) AddFilter(name string, fn any) {
	registeredFilters.Store(name, true)
	d.e.RegisterFilter(name, wrapFilter(fn))
}

var engine *liquid.Engine

func newEngine() *liquid.Engine {
	e := liquid.NewEngine()
	// Standard filters again, wrapped so they accept trusted HTML input.
	filters.AddStandardFilters(wrappedDict{e})
	e.RegisterTemplateStore(noFiles{})
	e.SetAutoEscapeReplacer(render.HtmlEscaper)
	// render resolves snippets in the store's theme; include isn't supported
	// (specs 18 §5).
	e.UnregisterTag("include")
	e.UnregisterTag("render")
	addFilters(e)
	addTags(e)
	// `safe` would let themes print unescaped data: it only passes through
	// output that is already trusted.
	registeredFilters.Store("safe", true)
	e.RegisterFilter("safe", func(v any) any { return v })
	return e
}

// noFiles: themes never read the filesystem (render/section load from the theme).
type noFiles struct{}

func (noFiles) ReadTemplate(string) ([]byte, error) {
	return nil, fmt.Errorf("file access isn't available")
}

// Parse compiles a theme file. The Liquid library panics on some input
// (an identifier with a character like "³", found by FuzzParse): that is a
// syntax error in the merchant's file, not a crash.
func Parse(path string, src []byte) (t *liquid.Template, err error) {
	defer func() {
		if r := recover(); r != nil {
			t, err = nil, fmt.Errorf("liquid syntax error in %s: %v", path, r)
		}
	}()
	t, err = engine.ParseTemplateLocation([]byte(liquidsyntax.Preprocess(string(src))), path, 1)
	if err != nil {
		return nil, err
	}
	return t, nil
}

func init() {
	engine = newEngine()
	themepkg.LiquidParser = func(path string, src []byte) error {
		_, err := Parse(path, src)
		return err
	}
}

// limitWriter stops a render that writes too much (specs 17 §4: 5 MB).
type limitWriter struct {
	w io.Writer
	n int
}

var errTooLarge = fmt.Errorf("the page is larger than 5 MB")

func (l *limitWriter) Write(p []byte) (int, error) {
	l.n += len(p)
	if l.n > 5<<20 {
		return 0, errTooLarge
	}
	return l.w.Write(p)
}

// kwMarker fills the positional slot before keyword-only filter arguments.
type kwMarker struct{}

func (kwMarker) String() string { return "" }

var kwMark = kwMarker{}

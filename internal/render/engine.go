// Package render is the storefront renderer (specs 17/18): it runs a store's
// theme — Liquid templates, JSON templates, sections and blocks — against
// lazy store data and serves the Sooquna-compatible storefront routes.
package render

import (
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"

	"github.com/osteele/liquid"
	"github.com/osteele/liquid/filters"
	"github.com/osteele/liquid/render"
	"github.com/osteele/liquid/values"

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

// ---------- preprocessing ----------

var (
	liquidTagRe = regexp.MustCompile(`(?s)\{%(-?)\s*liquid\b(.*?)(-?)%\}`)
	echoTagRe   = regexp.MustCompile(`(?s)\{%(-?)\s*echo\b(.*?)(-?)%\}`)
	stripRe     = regexp.MustCompile(`(?s)\{%-?\s*(schema|doc)\s*-?%\}.*?\{%-?\s*end(schema|doc)\s*-?%\}`)
	// {% # an inline comment %} (Sooquna's), possibly over several lines.
	inlineCommentRe = regexp.MustCompile(`(?s)\{%(-?)\s*#.*?(-?)%\}`)
)

// preprocess rewrites tags the parser doesn't know into ones it does:
// `{% liquid %}` blocks become one tag per line, `echo` becomes output, and
// {% schema %}/{% doc %} and inline comments are removed (line numbers are kept).
func preprocess(src string) string {
	src = stripRe.ReplaceAllStringFunc(src, func(m string) string { return strings.Repeat("\n", strings.Count(m, "\n")) })
	src = inlineCommentRe.ReplaceAllStringFunc(src, func(m string) string {
		sm := inlineCommentRe.FindStringSubmatch(m)
		return "{%" + sm[1] + " comment %}" + strings.Repeat("\n", strings.Count(m, "\n")) + "{% endcomment " + sm[2] + "%}"
	})
	src = liquidTagRe.ReplaceAllStringFunc(src, func(m string) string {
		sm := liquidTagRe.FindStringSubmatch(m)
		var b strings.Builder
		lines := strings.Split(sm[2], "\n")
		for i, line := range lines {
			line = strings.TrimSpace(line)
			switch {
			case line == "" || strings.HasPrefix(line, "#"):
			case strings.HasPrefix(line, "echo "):
				b.WriteString("{{- " + strings.TrimSpace(line[5:]) + " -}}")
			default:
				b.WriteString("{%- " + line + " -%}")
			}
			if i < len(lines)-1 {
				b.WriteString("\n")
			}
		}
		return b.String()
	})
	src = echoTagRe.ReplaceAllString(src, "{{$1 $2 $3}}")
	// Captured markup prints as markup (Sooquna doesn't escape it): bare
	// outputs of a variable this file captures go through __captured, which
	// trusts exactly the text captured during this render.
	for _, m := range captureRe.FindAllStringSubmatch(src, -1) {
		name := regexp.QuoteMeta(m[1])
		src = regexp.MustCompile(`\{\{(-?)\s*`+name+`\s*(-?)\}\}`).ReplaceAllString(src, "{{$1 "+m[1]+" | __captured: __state $2}}")
	}
	// The library's capture can't be replaced: ours is __capture.
	src = captureTagRe.ReplaceAllString(src, "{%$1$2${3}__capture")
	// Filters that need the render (locale, theme, currency) get the hidden
	// state as their first argument.
	src = delimRe.ReplaceAllStringFunc(src, func(m string) string {
		if strings.HasPrefix(m, "{%") {
			// Every loop goes through the render limits (see guardLoop).
			m = loopRe.ReplaceAllString(m, "${1}${2} $3 in ($4 | __loop: __state)")
			m = blankRe.ReplaceAllString(m, "($1 | __$3) $2 true")
		}
		// `| f: key: v` → `| f: __kw, key: v` (keyword-first arguments).
		m = kwFirstRe.ReplaceAllString(m, "| $1: __kw, $2:")
		return ctxFilterRe.ReplaceAllStringFunc(m, func(f string) string {
			sm := ctxFilterRe.FindStringSubmatch(f)
			if sm[2] != "" {
				return "| " + sm[1] + ": __state,"
			}
			return "| " + sm[1] + ": __state"
		})
	})
	return src
}

var (
	// `x == blank` / `x != empty`: Sooquna's special literals become filter
	// calls (the library has no blank/empty).
	blankRe      = regexp.MustCompile(`([\w.\[\]'"?-]+)\s*(==|!=)\s*(blank|empty)\b`)
	loopRe       = regexp.MustCompile(`^(\{%-?\s*)(for|tablerow)\s+(\w+)\s+in\s+(\S+)`)
	kwFirstRe    = regexp.MustCompile(`\|\s*([a-z_][a-z0-9_]*)\s*:\s*([a-z_][a-z0-9_-]*)\s*:`)
	delimRe      = regexp.MustCompile(`(?s)\{\{.*?\}\}|\{%.*?%\}`)
	captureRe    = regexp.MustCompile(`\{%-?\s*capture\s+([A-Za-z_][\w-]*)\s*-?%\}`)
	captureTagRe = regexp.MustCompile(`\{%(-?)(\s*)(end)?capture\b`)
	ctxFilterRe  = regexp.MustCompile(`\|\s*(` + strings.Join(contextFilters, "|") + `)\b(\s*:)?`)
)

// contextFilters take the render state as their first argument.
var contextFilters = []string{"t", "asset_url", "asset_img_url", "file_url", "file_img_url", "image_url", "img_url", "money", "money_with_currency",
	"money_without_currency", "money_without_trailing_zeros", "date", "time_tag", "structured_data", "font_face", "font_url",
	"product_img_url", "format_address", "global_asset_url", "sooquna_asset_url", "within", "link_to_type", "link_to_vendor",
	"media_tag", "model_viewer_tag", "video_tag"}

// Parse compiles a theme file. The Liquid library panics on some input
// (an identifier with a character like "³", found by FuzzParse): that is a
// syntax error in the merchant's file, not a crash.
func Parse(path string, src []byte) (t *liquid.Template, err error) {
	defer func() {
		if r := recover(); r != nil {
			t, err = nil, fmt.Errorf("liquid syntax error in %s: %v", path, r)
		}
	}()
	t, err = engine.ParseTemplateLocation([]byte(preprocess(string(src))), path, 1)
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

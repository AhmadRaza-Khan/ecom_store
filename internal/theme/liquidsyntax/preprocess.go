// Package liquidsyntax is Sooquna Liquid without the storefront: the
// preprocessing the renderer applies before parsing, and a parse-only
// engine that knows Sooquna's tags. The renderer (internal/render) uses
// Preprocess; the CLI's theme check (internal/cli) uses Check, so a syntax
// error is found on the developer's computer exactly as the platform would
// find it, without the renderer's dependencies.
package liquidsyntax

import (
	"regexp"
	"strings"
)

var (
	liquidTagRe = regexp.MustCompile(`(?s)\{%(-?)\s*liquid\b(.*?)(-?)%\}`)
	echoTagRe   = regexp.MustCompile(`(?s)\{%(-?)\s*echo\b(.*?)(-?)%\}`)
	stripRe     = regexp.MustCompile(`(?s)\{%-?\s*(schema|doc)\s*-?%\}.*?\{%-?\s*end(schema|doc)\s*-?%\}`)
	// {% # an inline comment %} (Sooquna's), possibly over several lines.
	inlineCommentRe = regexp.MustCompile(`(?s)\{%(-?)\s*#.*?(-?)%\}`)
)

// Preprocess rewrites tags the parser doesn't know into ones it does:
// `{% liquid %}` blocks become one tag per line, `echo` becomes output, and
// {% schema %}/{% doc %} and inline comments are removed (line numbers are kept).
func Preprocess(src string) string {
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

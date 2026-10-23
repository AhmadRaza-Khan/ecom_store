// Package validate is the AI Builder's "stay in the rules" engine (brief
// section 6): code checks for sections and theme files, value checks for
// theme settings, and content checks for copy and SEO fields. The model sees
// the issues as tool results and must fix them; nothing applies while an
// error is left. The checks are plain functions so theme CI can reuse them.
package validate

import (
	"fmt"
	"strings"
)

type Severity string

const (
	Error   Severity = "error"
	Warning Severity = "warning"
)

// Issue is one finding.
type Issue struct {
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	Severity Severity `json:"severity"`
	Path     string   `json:"path,omitempty"`  // theme file
	Field    string   `json:"field,omitempty"` // content field (product:<id>.seo_title@ar)
	Line     int      `json:"line,omitempty"`
}

func errf(code, path string, line int, format string, a ...any) Issue {
	return Issue{Code: code, Severity: Error, Path: path, Line: line, Message: fmt.Sprintf(format, a...)}
}

func warnf(code, path string, line int, format string, a ...any) Issue {
	return Issue{Code: code, Severity: Warning, Path: path, Line: line, Message: fmt.Sprintf(format, a...)}
}

// Errors keeps the issues that block applying.
func Errors(in []Issue) []Issue {
	var out []Issue
	for _, i := range in {
		if i.Severity == Error {
			out = append(out, i)
		}
	}
	return out
}

// lineOf is the 1-based line of byte offset off in src.
func lineOf(src string, off int) int { return strings.Count(src[:min(off, len(src))], "\n") + 1 }

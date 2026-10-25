package ai

import (
	_ "embed"
	"fmt"
	"strings"
	"time"
)

// The system prompt is a versioned file (brief section 3). PromptVersion
// goes into every job's routing log, so evals compare like with like.
//
//go:embed prompts/system.md
var systemPrompt string

const PromptVersion = "2026-10-23.1"

// stablePrefix is the cached part: the system prompt and the theme contract
// (both stable for a theme version). Everything per store or per request
// goes in dynamicContext, after the cache breakpoint.
func stablePrefix(contract string) string {
	if contract == "" {
		return systemPrompt
	}
	return systemPrompt + "\n# The theme\n\n" + contract
}

func dynamicContext(p StoreProfile, themeName string, canCode bool, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Store: %s. Country %s, currency %s. Primary language %s; published languages: %s.\n",
		p.Name, p.Country, p.Currency, p.PrimaryLocale, strings.Join(p.Languages, ", "))
	if themeName != "" {
		fmt.Fprintf(&b, "Theme being edited: %s (the one the merchant picked).\n", themeName)
	}
	if canCode {
		b.WriteString("This merchant may have new custom sections created.\n")
	} else {
		b.WriteString("This merchant can't have new custom sections created (no code editing permission): build with existing section types.\n")
	}
	fmt.Fprintf(&b, "Today is %s.", now.Format("2 January 2006"))
	return b.String()
}

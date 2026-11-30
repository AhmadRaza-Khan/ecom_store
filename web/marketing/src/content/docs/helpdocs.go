// Package helpdocs embeds the help center's articles (English and Arabic) so
// the admin assistant can answer "how do I" questions from them
// (specs-v2/54 §2e). The website builds the same files into its help center.
package helpdocs

import "embed"

//go:embed help ar/help
var Files embed.FS

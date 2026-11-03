// Package themes holds the first-party themes (specs 18 §9). They are the
// source of truth for the theme library: `migrate up` loads them into the
// library_* tables, and stores install them from there.
package themes

import "embed"

// FS has one folder per theme key.
//
//go:embed all:sahil all:sufra all:anbar all:dukkan
var FS embed.FS

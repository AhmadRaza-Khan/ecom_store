package themepkg

import (
	"path"
	"strings"
)

// IgnoreFile is the file listing theme paths tools leave alone: the CLI's
// pushes, pulls and packages, and GitHub sync (specs-v2/47). One glob per
// line, # for comments.
const IgnoreFile = ".sooqunaignore"

// ParseIgnore reads an ignore file's globs.
func ParseIgnore(b []byte) []string {
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// MatchGlob: a glob against the path or its name; "dir/" for a folder;
// "**" for any depth.
func MatchGlob(pattern, p string) bool {
	pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "/")
	if pattern == "" || strings.HasPrefix(pattern, "#") {
		return false
	}
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(p, pattern)
	}
	if strings.Contains(pattern, "**") {
		pre, post, _ := strings.Cut(pattern, "**")
		if !strings.HasPrefix(p, pre) {
			return false
		}
		post = strings.TrimPrefix(post, "/")
		if post == "" {
			return true
		}
		rest := strings.TrimPrefix(p, pre)
		for {
			if ok, _ := path.Match(post, rest); ok {
				return true
			}
			i := strings.IndexByte(rest, '/')
			if i < 0 {
				return false
			}
			rest = rest[i+1:]
		}
	}
	if ok, _ := path.Match(pattern, p); ok {
		return true
	}
	ok, _ := path.Match(pattern, path.Base(p))
	return ok
}

// Ignored reports whether any glob matches p.
func Ignored(globs []string, p string) bool {
	for _, g := range globs {
		if MatchGlob(g, p) {
			return true
		}
	}
	return false
}

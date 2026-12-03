package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

func absDir(dir string) string {
	if a, err := filepath.Abs(dir); err == nil {
		return a
	}
	return dir
}

func removeLocal(dir, p string) error {
	err := os.Remove(filepath.Join(dir, filepath.FromSlash(p)))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// admin is the admin's address (for editor links).
func (e Endpoints) admin() string {
	if v := os.Getenv("SOOQUNA_ADMIN_URL"); v != "" {
		return strings.TrimRight(v, "/")
	}
	return strings.Replace(e.API, "://api.", "://admin.", 1)
}

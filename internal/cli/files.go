package cli

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Local theme files: the theme's own paths under a folder, minus what
// .sooqunaignore and --ignore leave out (and limited by --only).

// Filter decides which theme paths a command touches.
type Filter struct {
	Only   []string // globs; empty = everything
	Ignore []string // globs, plus .sooqunaignore
}

func match(pattern, p string) bool { return themepkg.MatchGlob(pattern, p) }

func (f Filter) Keep(p string) bool {
	for _, g := range f.Ignore {
		if match(g, p) {
			return false
		}
	}
	if len(f.Only) == 0 {
		return true
	}
	for _, g := range f.Only {
		if match(g, p) {
			return true
		}
	}
	return false
}

// WithIgnoreFile adds a folder's .sooqunaignore.
func (f Filter) WithIgnoreFile(dir string) Filter {
	b, err := os.ReadFile(filepath.Join(dir, themepkg.IgnoreFile)) //nolint:gosec // the developer's own folder
	if err != nil {
		return f
	}
	f.Ignore = append(f.Ignore, themepkg.ParseIgnore(b)...)
	return f
}

// LocalFile is a theme file on disk.
type LocalFile struct {
	Path string
	Sha  string
	Data []byte
}

// ReadLocal reads the theme files under dir (only theme paths, filtered).
func ReadLocal(dir string, f Filter) (map[string]LocalFile, error) {
	out := map[string]LocalFile{}
	err := filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, full)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && rel != "." || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !themepkg.ValidPath(rel) || !f.Keep(rel) {
			return nil
		}
		b, err := os.ReadFile(full) //nolint:gosec // a file under the developer's theme folder
		if err != nil {
			return err
		}
		out[rel] = LocalFile{Path: rel, Sha: themepkg.Sha(b), Data: b}
		return nil
	})
	return out, err
}

// Files makes themepkg.Files from local files (for theme check and zips).
func Files(local map[string]LocalFile) themepkg.Files {
	out := themepkg.Files{}
	for p, f := range local {
		out[p] = f.Data
	}
	return out
}

// Zip packs files, sorted, for upload or the theme store.
func Zip(files themepkg.Files) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		w, err := zw.Create(p)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(files[p]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeLocal writes a file under dir, making its folder. A theme folder is
// a normal project folder (committed, shared): usual permissions.
//
//nolint:gosec // G301/G306: see above
func writeLocal(dir, p string, b []byte) error {
	full := filepath.Join(dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, b, 0o644)
}

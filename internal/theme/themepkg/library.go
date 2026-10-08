package themepkg

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"

	"github.com/jackc/pgx/v5"
)

// ReadFS reads one theme folder from fs.
func ReadFS(fsys fs.FS, dir string) (Files, error) {
	files := Files{}
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := p[len(dir)+1:]
		if path.Base(rel)[0] == '.' {
			return nil
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		files[rel] = b
		return nil
	})
	return files, err
}

// LoadLibrary installs the first-party themes found in fsys (one folder per
// theme key) as library themes. Run by `migrate up` with the owner role,
// like the taxonomy. A version whose files changed (local development) is
// rewritten; returns the keys that changed.
func LoadLibrary(ctx context.Context, conn *pgx.Conn, fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		files, err := ReadFS(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		var m Manifest
		if err := json.Unmarshal(files["theme.json"], &m); err != nil || m.Name == "" || m.Version == "" {
			return nil, fmt.Errorf("theme %s: theme.json needs name and version", e.Name())
		}
		if probs := Errors(Check(files)); len(probs) > 0 {
			return nil, fmt.Errorf("theme %s: %s (and %d more)", e.Name(), probs[0].Error(), len(probs)-1)
		}
		did, err := loadOne(ctx, conn, e.Name(), m, files)
		if err != nil {
			return nil, fmt.Errorf("theme %s: %w", e.Name(), err)
		}
		if did {
			changed = append(changed, e.Name())
		}
	}
	return changed, nil
}

func loadOne(ctx context.Context, conn *pgx.Conn, key string, m Manifest, files Files) (bool, error) {
	// Fingerprint: the sorted list of (path, sha).
	paths := files.Paths()
	sort.Strings(paths)
	fp := ""
	for _, p := range paths {
		fp += p + ":" + Sha(files[p]) + "\n"
	}
	fp = Sha([]byte(fp))
	var have string
	err := conn.QueryRow(ctx, `SELECT coalesce(manifest->>'_fingerprint', '') FROM library_themes WHERE key = $1 AND version = $2`, key, m.Version).Scan(&have)
	if err == nil && have == fp {
		return false, nil
	}
	if err != nil && err != pgx.ErrNoRows { //nolint:errorlint // pgx returns it unwrapped
		return false, err
	}
	manifest, _ := json.Marshal(m)
	return true, pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, p := range paths {
			if _, err := tx.Exec(ctx, `INSERT INTO library_blobs (sha, size, data) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
				Sha(files[p]), len(files[p]), files[p]); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE library_themes SET latest = false WHERE key = $1`, key); err != nil {
			return err
		}
		if m.Default {
			if _, err := tx.Exec(ctx, `UPDATE library_themes SET is_default = false WHERE key <> $1`, key); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO library_themes (key, version, name, manifest, is_default, latest)
			VALUES ($1, $2, $3, $4::jsonb || jsonb_build_object('_fingerprint', $5::text), $6, true)
			ON CONFLICT (key, version) DO UPDATE SET name = excluded.name, manifest = excluded.manifest, is_default = excluded.is_default, latest = true`,
			key, m.Version, m.Name, manifest, fp, m.Default); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM library_theme_files WHERE key = $1 AND version = $2`, key, m.Version); err != nil {
			return err
		}
		for _, p := range paths {
			if _, err := tx.Exec(ctx, `INSERT INTO library_theme_files (key, version, path, sha, size) VALUES ($1, $2, $3, $4, $5)`,
				key, m.Version, p, Sha(files[p]), len(files[p])); err != nil {
				return err
			}
		}
		return nil
	})
}

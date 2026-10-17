// Package taxonomy seeds the global product taxonomy (specs 08 §5) from
// Shopify's open product taxonomy (MIT licensed, github.com/Shopify/product-taxonomy),
// embedded here in English. Other languages are phrasebooks keyed by the
// English name, names/<code>.json (Arabic covers the top two levels);
// untranslated names stay English. Adding a language is adding a file.
package taxonomy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/i18n"
)

//go:embed categories_en.txt.gz
var categoriesGz []byte

//go:embed names
var namesFS embed.FS

var phrases = i18n.MustLoadPhrases(namesFS, "names")

type Category struct {
	ID, ParentID    string
	Level, Position int
	NameEn          string
	FullNameEn      string
	// Names and FullNames: the translations (language -> text); a path
	// keeps English where a level isn't translated.
	Names, FullNames map[string]string
}

// Parse reads the embedded taxonomy into categories, parents before children.
func Parse() ([]Category, error) {
	zr, err := gzip.NewReader(bytes.NewReader(categoriesGz))
	if err != nil {
		return nil, err
	}
	langs := phrases.Languages()
	var out []Category
	pos := map[string]int{}
	full := map[string]map[string]string{} // id -> language -> path
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		gid, path, ok := strings.Cut(line, " : ")
		if !ok {
			return nil, fmt.Errorf("taxonomy: bad line %q", line)
		}
		id := strings.TrimPrefix(strings.TrimSpace(gid), "gid://shopify/TaxonomyCategory/")
		path = strings.TrimSpace(path)
		names := strings.Split(path, " > ")
		c := Category{ID: id, Level: len(names), NameEn: names[len(names)-1], FullNameEn: path, Names: map[string]string{}, FullNames: map[string]string{}}
		if i := strings.LastIndex(id, "-"); i > 0 {
			c.ParentID = id[:i]
		}
		c.Position = pos[c.ParentID]
		pos[c.ParentID]++
		full[id] = map[string]string{}
		for _, l := range langs {
			local := phrases.Translate(c.NameEn, l)
			if local != "" {
				c.Names[l] = local
			} else {
				local = c.NameEn
			}
			p := local
			if c.ParentID != "" {
				parent := full[c.ParentID][l]
				if parent == "" {
					parent = parentPathEn(path)
				}
				p = parent + " > " + local
			}
			full[id][l] = p
			// A path is only "translated" when some level of it is.
			if p != path {
				c.FullNames[l] = p
			}
		}
		out = append(out, c)
	}
	return out, sc.Err()
}

func parentPathEn(path string) string {
	if i := strings.LastIndex(path, " > "); i >= 0 {
		return path[:i]
	}
	return path
}

// namesHash identifies the phrasebooks' content: a new or changed
// translation file makes migrate refresh the names.
func namesHash() (string, error) {
	h := sha256.New()
	err := fs.WalkDir(namesFS, "names", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(namesFS, p)
		h.Write([]byte(p))
		h.Write(raw)
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

// Load upserts the taxonomy (run by `migrate up`; as the owner role).
// Categories removed upstream are kept: products may still reference them.
func Load(ctx context.Context, conn *pgx.Conn) (int, error) {
	cats, err := Parse()
	if err != nil {
		return 0, err
	}
	hash, err := namesHash()
	if err != nil {
		return 0, err
	}
	var have int
	var loaded string
	if err := conn.QueryRow(ctx, `SELECT count(*), coalesce((SELECT value #>> '{}' FROM platform_settings WHERE key = 'taxonomy_names'), '')
		FROM taxonomy_categories`).Scan(&have, &loaded); err != nil {
		return 0, err
	}
	if have >= len(cats) && loaded == hash {
		return 0, nil // already loaded, translations unchanged
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for _, c := range cats {
			var parent *string
			if c.ParentID != "" {
				parent = &c.ParentID
			}
			names, _ := json.Marshal(c.Names)
			fulls, _ := json.Marshal(c.FullNames)
			batch.Queue(`INSERT INTO taxonomy_categories (id, parent_id, level, position, name_en, full_name_en, names, full_names)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (id) DO UPDATE SET parent_id = excluded.parent_id, level = excluded.level, position = excluded.position,
				  name_en = excluded.name_en, full_name_en = excluded.full_name_en, names = excluded.names, full_names = excluded.full_names`,
				c.ID, parent, c.Level, c.Position, c.NameEn, c.FullNameEn, names, fulls)
		}
		hashJSON, _ := json.Marshal(hash)
		batch.Queue(`INSERT INTO platform_settings (key, value, updated_by) VALUES ('taxonomy_names', $1, 'migrate')
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = now()`, hashJSON)
		return tx.SendBatch(ctx, batch).Close()
	})
	return len(cats), err
}

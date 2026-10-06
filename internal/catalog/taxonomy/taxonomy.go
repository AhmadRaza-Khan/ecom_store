// Package taxonomy seeds the global product taxonomy (specs 08 §5) from
// Shopify's open product taxonomy (MIT licensed, github.com/Shopify/product-taxonomy),
// embedded here. Shopify publishes no Arabic edition: the top two levels are
// translated in names_ar.json; deeper levels fall back to English.
package taxonomy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

//go:embed categories_en.txt.gz
var categoriesGz []byte

//go:embed names_ar.json
var namesAr []byte

type Category struct {
	ID, ParentID         string
	Level, Position      int
	NameEn, NameAr       string
	FullNameEn, FullName string // FullName: Arabic path (English where untranslated)
}

// Parse reads the embedded taxonomy into categories, parents before children.
func Parse() ([]Category, error) {
	zr, err := gzip.NewReader(bytes.NewReader(categoriesGz))
	if err != nil {
		return nil, err
	}
	ar := map[string]string{}
	if err := json.Unmarshal(namesAr, &ar); err != nil {
		return nil, err
	}
	var out []Category
	pos := map[string]int{}
	fullAr := map[string]string{}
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
		c := Category{ID: id, Level: len(names), NameEn: names[len(names)-1], FullNameEn: path}
		if i := strings.LastIndex(id, "-"); i > 0 {
			c.ParentID = id[:i]
		}
		c.Position = pos[c.ParentID]
		pos[c.ParentID]++
		c.NameAr = ar[c.NameEn]
		local := c.NameAr
		if local == "" {
			local = c.NameEn
		}
		if c.ParentID != "" {
			c.FullName = fullAr[c.ParentID] + " > " + local
		} else {
			c.FullName = local
		}
		fullAr[id] = c.FullName
		out = append(out, c)
	}
	return out, sc.Err()
}

// Load upserts the taxonomy (run by `migrate up`; as the owner role).
// Categories removed upstream are kept: products may still reference them.
func Load(ctx context.Context, conn *pgx.Conn) (int, error) {
	cats, err := Parse()
	if err != nil {
		return 0, err
	}
	var have int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM taxonomy_categories`).Scan(&have); err != nil {
		return 0, err
	}
	if have >= len(cats) {
		return 0, nil // already loaded
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for _, c := range cats {
			var parent *string
			if c.ParentID != "" {
				parent = &c.ParentID
			}
			fullAr := ""
			if c.NameAr != "" || c.Level > 1 {
				fullAr = c.FullName
			}
			batch.Queue(`INSERT INTO taxonomy_categories (id, parent_id, level, position, name_en, name_ar, full_name_en, full_name_ar)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (id) DO UPDATE SET parent_id = excluded.parent_id, level = excluded.level, position = excluded.position,
				  name_en = excluded.name_en, name_ar = excluded.name_ar, full_name_en = excluded.full_name_en, full_name_ar = excluded.full_name_ar`,
				c.ID, parent, c.Level, c.Position, c.NameEn, c.NameAr, c.FullNameEn, fullAr)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
	return len(cats), err
}

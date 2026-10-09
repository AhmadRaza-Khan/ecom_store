package search

import (
	"context"
	"strings"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// synonyms are a store's groups ("عباية, abaya, abaaya"). Meilisearch
// synonyms are per index and our indexes are shared, so expansion happens
// at index time: a document mentioning any word of a group also gets the
// others (field kw), and searching any of them finds it.
type synonyms struct{ groups [][]string }

func loadSynonyms(ctx context.Context, tx db.TenantTx) (*synonyms, error) {
	rows, err := tx.Query(ctx, `SELECT terms FROM search_synonyms`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	s := &synonyms{}
	for rows.Next() {
		var terms []string
		if err := rows.Scan(&terms); err != nil {
			return nil, err
		}
		if g := normAll(terms); len(g) > 1 {
			s.groups = append(s.groups, g)
		}
	}
	return s, rows.Err()
}

// expand returns the synonyms of phrases found in text (already normalized).
func (s *synonyms) expand(text string) string {
	if len(s.groups) == 0 {
		return ""
	}
	padded := " " + text + " "
	var out []string
	for _, g := range s.groups {
		hit := false
		for _, term := range g {
			if strings.Contains(padded, " "+term+" ") {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		for _, term := range g {
			if !strings.Contains(padded, " "+term+" ") {
				out = append(out, term)
			}
		}
	}
	return strings.Join(out, " ")
}

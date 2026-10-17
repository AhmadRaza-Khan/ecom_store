package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
)

type CategoryView struct {
	ID       string  `json:"id"`
	ParentID *string `json:"parent_id"`
	Level    int16   `json:"level"`
	Name     string  `json:"name"`
	FullName string  `json:"full_name"`
	NameEn   string  `json:"name_en"`
}

// categoryView names the category in locale (English where untranslated).
func categoryView(c catalogdb.TaxonomyCategory, locale string) CategoryView {
	names, fulls := i18n.Text{}, i18n.Text{}
	_ = json.Unmarshal(c.Names, &names)
	_ = json.Unmarshal(c.FullNames, &fulls)
	names[i18n.Default], fulls[i18n.Default] = c.NameEn, c.FullNameEn
	return CategoryView{ID: c.ID, ParentID: c.ParentID, Level: c.Level, Name: names.Get(locale), FullName: fulls.Get(locale), NameEn: c.NameEn}
}

// Taxonomy searches categories (q) or lists a level (parent, "" = roots).
func (s *Service) Taxonomy(ctx context.Context, q, parent, locale string) ([]CategoryView, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, err
	}
	out := []CategoryView{}
	err := s.inStore(ctx, func(_ db.TenantTx, cq *catalogdb.Queries) error {
		var rows []catalogdb.TaxonomyCategory
		var err error
		if q = strings.TrimSpace(q); q != "" {
			rows, err = cq.TaxonomySearch(ctx, escapeLike(q))
		} else {
			var p *string
			if parent != "" {
				p = &parent
			}
			rows, err = cq.TaxonomyChildren(ctx, p)
		}
		for _, r := range rows {
			out = append(out, categoryView(r, locale))
		}
		return err
	})
	return out, err
}

func (s *Service) Category(ctx context.Context, id, locale string) (CategoryView, error) {
	var out CategoryView
	err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
		c, err := q.GetTaxonomyCategory(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("category_not_found", "Category not found.")
		}
		out = categoryView(c, locale)
		return err
	})
	return out, err
}

package catalog

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/catalog/catalogdb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
)

type CategoryView struct {
	ID       string  `json:"id"`
	ParentID *string `json:"parent_id"`
	Level    int16   `json:"level"`
	Name     string  `json:"name"`
	FullName string  `json:"full_name"`
	NameEn   string  `json:"name_en"`
}

func categoryView(c catalogdb.TaxonomyCategory, locale string) CategoryView {
	v := CategoryView{ID: c.ID, ParentID: c.ParentID, Level: c.Level, Name: c.NameEn, FullName: c.FullNameEn, NameEn: c.NameEn}
	if locale == "ar" {
		if c.NameAr != "" {
			v.Name = c.NameAr
		}
		if c.FullNameAr != "" {
			v.FullName = c.FullNameAr
		}
	}
	return v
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

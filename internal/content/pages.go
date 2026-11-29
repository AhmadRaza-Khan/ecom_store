package content

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/storelinks"
)

var ErrPageNotFound = errs.NotFound("page_not_found", "Page not found.")

type Page struct {
	ID             uuid.UUID  `json:"id"`
	Title          string     `json:"title"`
	Handle         string     `json:"handle"`
	BodyHTML       string     `json:"body_html"`
	TemplateSuffix string     `json:"template_suffix"`
	CustomPage     string     `json:"custom_page_name"`
	Visible        bool       `json:"visible"`
	PublishedAt    *time.Time `json:"published_at"`
	PublishAt      *time.Time `json:"publish_at"`
	UnpublishAt    *time.Time `json:"unpublish_at"` // hidden again then (specs-v2/57)
	SEOTitle       string     `json:"seo_title"`
	SEODescription string     `json:"seo_description"`
	Author         string     `json:"author"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Version        int        `json:"version"`
}

type PageInput struct {
	Version        int        `json:"version"`
	Title          string     `json:"title"`
	Handle         string     `json:"handle"`
	BodyHTML       string     `json:"body_html"`
	TemplateSuffix string     `json:"template_suffix"`
	CustomPage     string     `json:"custom_page_name"`
	Visible        bool       `json:"visible"`
	PublishAt      *time.Time `json:"publish_at"`
	UnpublishAt    *time.Time `json:"unpublish_at"`
	SEOTitle       string     `json:"seo_title"`
	SEODescription string     `json:"seo_description"`
}

const pageCols = `id, title, handle, body_html, template_suffix, custom_page_name, published_at, publish_at, unpublish_at, seo_title, seo_description,
	author, created_at, updated_at, version`

func scanPage(r pgx.Row) (Page, error) {
	var p Page
	err := r.Scan(&p.ID, &p.Title, &p.Handle, &p.BodyHTML, &p.TemplateSuffix, &p.CustomPage, &p.PublishedAt, &p.PublishAt, &p.UnpublishAt, &p.SEOTitle,
		&p.SEODescription, &p.Author, &p.CreatedAt, &p.UpdatedAt, &p.Version)
	p.Visible = p.PublishedAt != nil
	return p, err
}

func getPage(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Page, error) {
	q := `SELECT ` + pageCols + ` FROM pages WHERE id = $1 AND deleted_at IS NULL`
	if lock {
		q += " FOR UPDATE"
	}
	p, err := scanPage(tx.QueryRow(ctx, q, id))
	if noRows(err) {
		return p, ErrPageNotFound
	}
	return p, err
}

func (in *PageInput) normalize() error {
	in.Title = clean(in.Title, 255)
	if in.Title == "" {
		return fieldErr("title", "required", "Enter a title.")
	}
	in.BodyHTML = Sanitize(in.BodyHTML)
	in.SEOTitle, in.SEODescription = clean(in.SEOTitle, 70), clean(in.SEODescription, 320)
	in.TemplateSuffix = strings.TrimSpace(in.TemplateSuffix)
	if in.TemplateSuffix != "" && !handleRe.MatchString(in.TemplateSuffix) {
		return fieldErr("template_suffix", "invalid", "Choose a template from your theme.")
	}
	in.CustomPage = strings.TrimSpace(in.CustomPage)
	if in.CustomPage != "" && !handleRe.MatchString(in.CustomPage) {
		return fieldErr("custom_page_name", "invalid", "Choose a custom page from your theme.")
	}
	return nil
}

type PageFilter struct {
	Query      string
	Visibility string // visible | hidden
	Limit      int
	Offset     int
}

type PageList struct {
	Data  []Page `json:"data"`
	Total int64  `json:"total"`
}

func (s *Service) Pages(ctx context.Context, f PageFilter) (PageList, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return PageList{}, err
	}
	if f.Limit <= 0 || f.Limit > 250 {
		f.Limit = 50
	}
	out := PageList{Data: []Page{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		where := `deleted_at IS NULL AND (lower(title) LIKE $1 OR handle LIKE $1)`
		switch f.Visibility {
		case "visible":
			where += ` AND published_at IS NOT NULL`
		case "hidden":
			where += ` AND published_at IS NULL`
		}
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(strings.TrimSpace(f.Query))) + "%"
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM pages WHERE `+where, like).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+pageCols+` FROM pages WHERE `+where+` ORDER BY updated_at DESC, id LIMIT $2 OFFSET $3`,
			like, f.Limit, max(f.Offset, 0))
		if err != nil {
			return err
		}
		out.Data, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Page, error) { return scanPage(r) })
		return err
	})
	return out, err
}

func (s *Service) Page(ctx context.Context, id uuid.UUID) (Page, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Page{}, err
	}
	var p Page
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		p, err = getPage(ctx, tx, id, false)
		return err
	})
	return p, err
}

// SavePage creates (id nil) or updates a page. A handle change leaves a
// redirect from the old URL.
func (s *Service) SavePage(ctx context.Context, id *uuid.UUID, in PageInput) (Page, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Page{}, err
	}
	if err := in.normalize(); err != nil {
		return Page{}, err
	}
	var p Page
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var cur Page
		self := uuid.Nil
		if id != nil {
			var err error
			if cur, err = getPage(ctx, tx, *id, true); err != nil {
				return err
			}
			if cur.Version != in.Version {
				return ErrVersionConflict
			}
			self = *id
		}
		h, err := normHandle(in.Handle, in.Title, "page")
		if err != nil {
			return err
		}
		if h, err = uniqueHandle(ctx, tx, "pages", "", nil, h, self); err != nil {
			return err
		}
		published, publishAt := publishState(in.Visible, in.PublishAt, cur.PublishedAt)
		if err := checkUnpublish(publishAt, in.UnpublishAt); err != nil {
			return err
		}
		if id == nil {
			p, err = scanPage(tx.QueryRow(ctx, `INSERT INTO pages (store_id, id, title, handle, body_html, template_suffix, custom_page_name,
				published_at, publish_at, seo_title, seo_description, author) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING `+pageCols,
				tx.StoreID(), ids.New(), in.Title, h, in.BodyHTML, in.TemplateSuffix, in.CustomPage, published, publishAt, in.SEOTitle,
				in.SEODescription, audit.ActorFrom(ctx).Name))
		} else {
			p, err = scanPage(tx.QueryRow(ctx, `UPDATE pages SET title = $2, handle = $3, body_html = $4, template_suffix = $5, custom_page_name = $6,
				published_at = $7, publish_at = $8, seo_title = $9, seo_description = $10, version = version + 1 WHERE id = $1 RETURNING `+pageCols,
				*id, in.Title, h, in.BodyHTML, in.TemplateSuffix, in.CustomPage, published, publishAt, in.SEOTitle, in.SEODescription))
			if err == nil && cur.Handle != h {
				err = s.AutoRedirect(ctx, tx, storelinks.PagePath(cur.Handle), storelinks.PagePath(h))
			}
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pages SET unpublish_at = $2 WHERE id = $1`, p.ID, in.UnpublishAt); err != nil {
			return err
		}
		p.UnpublishAt = in.UnpublishAt
		action := "page.updated"
		if id == nil {
			action = "page.created"
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "page", ResourceID: p.ID.String(),
			Metadata: map[string]any{"title": p.Title, "handle": p.Handle}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, action, "page", p.ID)
	})
	return p, err
}

// DeletePages soft-deletes pages (menus pointing at them are flagged).
func (s *Service) DeletePages(ctx context.Context, ids []uuid.UUID) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE pages SET deleted_at = now() WHERE id = ANY($1) AND deleted_at IS NULL`, ids); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "page.deleted", ResourceType: "page", Metadata: map[string]any{"ids": ids}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "page.deleted", "page", uuid.Nil)
	})
}

// SetPagesVisible shows or hides pages (bulk action).
func (s *Service) SetPagesVisible(ctx context.Context, ids []uuid.UUID, visible bool) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		q := `UPDATE pages SET published_at = NULL, publish_at = NULL, version = version + 1 WHERE id = ANY($1) AND deleted_at IS NULL`
		if visible {
			q = `UPDATE pages SET published_at = coalesce(published_at, now()), publish_at = NULL, version = version + 1 WHERE id = ANY($1) AND deleted_at IS NULL`
		}
		if _, err := tx.Exec(ctx, q, ids); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "page.visibility", ResourceType: "page", Metadata: map[string]any{"ids": ids, "visible": visible}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "page.updated", "page", uuid.Nil)
	})
}

// checkUnpublish: hiding comes after publishing.
func checkUnpublish(publishAt, unpublishAt *time.Time) error {
	if unpublishAt != nil && publishAt != nil && !unpublishAt.After(*publishAt) {
		return fieldErr("unpublish_at", "before_publish", "Hide it after it's published.")
	}
	return nil
}

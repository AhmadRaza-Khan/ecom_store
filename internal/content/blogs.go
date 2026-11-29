package content

import (
	"context"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/storelinks"
)

var (
	ErrBlogNotFound    = errs.NotFound("blog_not_found", "Blog not found.")
	ErrArticleNotFound = errs.NotFound("article_not_found", "Blog post not found.")
	ErrCommentsClosed  = errs.Forbidden("comments_closed", "Comments are turned off for this blog.")
)

// ---------- blogs ----------

type Blog struct {
	ID             uuid.UUID `json:"id"`
	Title          string    `json:"title"`
	Handle         string    `json:"handle"`
	Comments       string    `json:"comments"` // disabled | moderated | auto_published
	TemplateSuffix string    `json:"template_suffix"`
	SEOTitle       string    `json:"seo_title"`
	SEODescription string    `json:"seo_description"`
	ArticlesCount  int       `json:"articles_count"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Version        int       `json:"version"`
}

type BlogInput struct {
	Version        int    `json:"version"`
	Title          string `json:"title"`
	Handle         string `json:"handle"`
	Comments       string `json:"comments"`
	TemplateSuffix string `json:"template_suffix"`
	SEOTitle       string `json:"seo_title"`
	SEODescription string `json:"seo_description"`
}

const blogCols = `b.id, b.title, b.handle, b.comments, b.template_suffix, b.seo_title, b.seo_description,
	(SELECT count(*) FROM articles a WHERE a.store_id = b.store_id AND a.blog_id = b.id), b.created_at, b.updated_at, b.version`

func scanBlog(r pgx.Row) (Blog, error) {
	var b Blog
	err := r.Scan(&b.ID, &b.Title, &b.Handle, &b.Comments, &b.TemplateSuffix, &b.SEOTitle, &b.SEODescription, &b.ArticlesCount,
		&b.CreatedAt, &b.UpdatedAt, &b.Version)
	return b, err
}

func getBlog(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Blog, error) {
	q := `SELECT ` + blogCols + ` FROM blogs b WHERE b.id = $1`
	if lock {
		q += " FOR UPDATE OF b"
	}
	b, err := scanBlog(tx.QueryRow(ctx, q, id))
	if noRows(err) {
		return b, ErrBlogNotFound
	}
	return b, err
}

func (s *Service) Blogs(ctx context.Context) ([]Blog, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	out := []Blog{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+blogCols+` FROM blogs b ORDER BY b.created_at, b.id`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Blog, error) { return scanBlog(r) })
		return err
	})
	return out, err
}

func (s *Service) SaveBlog(ctx context.Context, id *uuid.UUID, in BlogInput) (Blog, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Blog{}, err
	}
	in.Title = clean(in.Title, 255)
	if in.Title == "" {
		return Blog{}, fieldErr("title", "required", "Enter a title.")
	}
	if in.Comments == "" {
		in.Comments = "disabled"
	}
	if in.Comments != "disabled" && in.Comments != "moderated" && in.Comments != "auto_published" {
		return Blog{}, fieldErr("comments", "invalid", "Choose how comments work.")
	}
	var b Blog
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var cur Blog
		self := uuid.Nil
		if id != nil {
			var err error
			if cur, err = getBlog(ctx, tx, *id, true); err != nil {
				return err
			}
			if cur.Version != in.Version {
				return ErrVersionConflict
			}
			self = *id
		}
		h, err := normHandle(in.Handle, in.Title, "news")
		if err != nil {
			return err
		}
		if h, err = uniqueHandle(ctx, tx, "blogs", "", nil, h, self); err != nil {
			return err
		}
		var bid uuid.UUID
		if id == nil {
			bid = ids.New()
			_, err = tx.Exec(ctx, `INSERT INTO blogs (store_id, id, title, handle, comments, template_suffix, seo_title, seo_description)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, tx.StoreID(), bid, in.Title, h, in.Comments, strings.TrimSpace(in.TemplateSuffix),
				clean(in.SEOTitle, 70), clean(in.SEODescription, 320))
		} else {
			bid = *id
			_, err = tx.Exec(ctx, `UPDATE blogs SET title = $2, handle = $3, comments = $4, template_suffix = $5, seo_title = $6, seo_description = $7,
				version = version + 1 WHERE id = $1`, bid, in.Title, h, in.Comments, strings.TrimSpace(in.TemplateSuffix), clean(in.SEOTitle, 70),
				clean(in.SEODescription, 320))
			if err == nil && cur.Handle != h {
				if err = s.AutoRedirect(ctx, tx, storelinks.BlogPath(cur.Handle), storelinks.BlogPath(h)); err != nil {
					return err
				}
				// Every post moves too.
				rows, qerr := tx.Query(ctx, `SELECT handle FROM articles WHERE blog_id = $1`, bid)
				if qerr != nil {
					return qerr
				}
				handles, qerr := pgx.CollectRows(rows, pgx.RowTo[string])
				if qerr != nil {
					return qerr
				}
				for _, ah := range handles {
					if err = s.AutoRedirect(ctx, tx, storelinks.ArticlePath(cur.Handle, ah), storelinks.ArticlePath(h, ah)); err != nil {
						return err
					}
				}
			}
		}
		if err != nil {
			return err
		}
		if b, err = getBlog(ctx, tx, bid, false); err != nil {
			return err
		}
		action := map[bool]string{true: "blog.created", false: "blog.updated"}[id == nil]
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "blog", ResourceID: bid.String(), Metadata: map[string]any{"title": b.Title}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, action, "blog", bid)
	})
	return b, err
}

func (s *Service) DeleteBlog(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := getBlog(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM blogs WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "blog.deleted", ResourceType: "blog", ResourceID: id.String(), Metadata: map[string]any{"title": b.Title}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "blog.deleted", "blog", id)
	})
}

// ---------- articles ----------

type Article struct {
	ID             uuid.UUID  `json:"id"`
	BlogID         uuid.UUID  `json:"blog_id"`
	BlogTitle      string     `json:"blog_title"`
	BlogHandle     string     `json:"blog_handle"`
	Title          string     `json:"title"`
	Handle         string     `json:"handle"`
	Author         string     `json:"author"`
	BodyHTML       string     `json:"body_html"`
	SummaryHTML    string     `json:"summary_html"`
	ImageAssetID   *uuid.UUID `json:"image_asset_id"`
	ImageURL       string     `json:"image_url,omitempty"`
	ImageAlt       string     `json:"image_alt"`
	Tags           []string   `json:"tags"`
	TemplateSuffix string     `json:"template_suffix"`
	Visible        bool       `json:"visible"`
	PublishedAt    *time.Time `json:"published_at"`
	PublishAt      *time.Time `json:"publish_at"`
	UnpublishAt    *time.Time `json:"unpublish_at"` // hidden again then (specs-v2/57)
	SEOTitle       string     `json:"seo_title"`
	SEODescription string     `json:"seo_description"`
	CommentsCount  int        `json:"comments_count"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Version        int        `json:"version"`
}

type ArticleInput struct {
	Version      int        `json:"version"`
	BlogID       uuid.UUID  `json:"blog_id"`
	Title        string     `json:"title"`
	Handle       string     `json:"handle"`
	Author       string     `json:"author"`
	BodyHTML     string     `json:"body_html"`
	SummaryHTML  string     `json:"summary_html"`
	ImageAssetID *uuid.UUID `json:"image_asset_id"`
	ImageAlt     string     `json:"image_alt"`
	// ImageURL fetches the image from a URL (in the background) and sets
	// image_asset_id; the two are alternatives.
	ImageURL       string     `json:"image_url,omitempty"`
	Tags           []string   `json:"tags"`
	TemplateSuffix string     `json:"template_suffix"`
	Visible        bool       `json:"visible"`
	PublishAt      *time.Time `json:"publish_at"`
	UnpublishAt    *time.Time `json:"unpublish_at"`
	SEOTitle       string     `json:"seo_title"`
	SEODescription string     `json:"seo_description"`
}

const articleCols = `a.id, a.blog_id, b.title, b.handle, a.title, a.handle, a.author, a.body_html, a.summary_html, a.image_asset_id, a.image_alt,
	a.tags, a.template_suffix, a.published_at, a.publish_at, a.unpublish_at, a.seo_title, a.seo_description,
	(SELECT count(*) FROM comments c WHERE c.store_id = a.store_id AND c.article_id = a.id AND c.status = 'published'),
	a.created_at, a.updated_at, a.version`

func scanArticle(r pgx.Row) (Article, error) {
	var a Article
	err := r.Scan(&a.ID, &a.BlogID, &a.BlogTitle, &a.BlogHandle, &a.Title, &a.Handle, &a.Author, &a.BodyHTML, &a.SummaryHTML, &a.ImageAssetID,
		&a.ImageAlt, &a.Tags, &a.TemplateSuffix, &a.PublishedAt, &a.PublishAt, &a.UnpublishAt, &a.SEOTitle, &a.SEODescription, &a.CommentsCount,
		&a.CreatedAt, &a.UpdatedAt, &a.Version)
	a.Visible = a.PublishedAt != nil
	return a, err
}

func getArticle(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Article, error) {
	q := `SELECT ` + articleCols + ` FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id WHERE a.id = $1`
	if lock {
		q += " FOR UPDATE OF a"
	}
	a, err := scanArticle(tx.QueryRow(ctx, q, id))
	if noRows(err) {
		return a, ErrArticleNotFound
	}
	return a, err
}

func (s *Service) withImage(ctx context.Context, tx db.TenantTx, list []Article) error {
	var assetIDs []uuid.UUID
	for _, a := range list {
		if a.ImageAssetID != nil {
			assetIDs = append(assetIDs, *a.ImageAssetID)
		}
	}
	if len(assetIDs) == 0 || s.media == nil {
		return nil
	}
	views, err := s.media.Views(ctx, tx, assetIDs)
	if err != nil {
		return err
	}
	for i, a := range list {
		if a.ImageAssetID != nil {
			list[i].ImageURL = views[*a.ImageAssetID].URL
		}
	}
	return nil
}

type ArticleFilter struct {
	BlogID     *uuid.UUID
	Query      string
	Visibility string
	Limit      int
	Offset     int
}

type ArticleList struct {
	Data  []Article `json:"data"`
	Total int64     `json:"total"`
}

func (s *Service) Articles(ctx context.Context, f ArticleFilter) (ArticleList, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return ArticleList{}, err
	}
	if f.Limit <= 0 || f.Limit > 250 {
		f.Limit = 50
	}
	out := ArticleList{Data: []Article{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		where := `(lower(a.title) LIKE $1 OR lower(a.author) LIKE $1) AND ($2::uuid IS NULL OR a.blog_id = $2)`
		switch f.Visibility {
		case "visible":
			where += ` AND a.published_at IS NOT NULL`
		case "hidden":
			where += ` AND a.published_at IS NULL`
		}
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(strings.TrimSpace(f.Query))) + "%"
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM articles a WHERE `+where, like, f.BlogID).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+articleCols+` FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
			WHERE `+where+` ORDER BY a.updated_at DESC, a.id LIMIT $3 OFFSET $4`, like, f.BlogID, f.Limit, max(f.Offset, 0))
		if err != nil {
			return err
		}
		if out.Data, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Article, error) { return scanArticle(r) }); err != nil {
			return err
		}
		return s.withImage(ctx, tx, out.Data)
	})
	return out, err
}

func (s *Service) Article(ctx context.Context, id uuid.UUID) (Article, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Article{}, err
	}
	var a Article
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if a, err = getArticle(ctx, tx, id, false); err != nil {
			return err
		}
		list := []Article{a}
		err = s.withImage(ctx, tx, list)
		a = list[0]
		return err
	})
	return a, err
}

func normTags(tags []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tags {
		t = clean(t, 255)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	if len(out) > 250 {
		return nil, fieldErr("tags", "too_many", "A post can have at most 250 tags.")
	}
	return out, nil
}

// SaveArticle creates or updates a blog post (moving between blogs too).
func (s *Service) SaveArticle(ctx context.Context, id *uuid.UUID, in ArticleInput) (Article, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Article{}, err
	}
	in.Title = clean(in.Title, 255)
	if in.Title == "" {
		return Article{}, fieldErr("title", "required", "Enter a title.")
	}
	in.BodyHTML, in.SummaryHTML = Sanitize(in.BodyHTML), Sanitize(in.SummaryHTML)
	in.Author = clean(in.Author, 100)
	if in.Author == "" {
		in.Author = audit.ActorFrom(ctx).Name
	}
	tags, err := normTags(in.Tags)
	if err != nil {
		return Article{}, err
	}
	var a Article
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		blog, err := getBlog(ctx, tx, in.BlogID, false)
		if err != nil {
			return fieldErr("blog_id", "invalid", "Choose a blog.")
		}
		if u := strings.TrimSpace(in.ImageURL); u != "" {
			if in.ImageAssetID != nil {
				return fieldErr("image_url", "invalid", "Give image_url or image_asset_id, not both.")
			}
			a, err := s.media.ImportURLTx(ctx, tx, u, "library")
			if err != nil {
				return fieldErr("image_url", "invalid", errs.As(err).Message)
			}
			in.ImageAssetID = &a.ID
		}
		var cur Article
		self := uuid.Nil
		if id != nil {
			if cur, err = getArticle(ctx, tx, *id, true); err != nil {
				return err
			}
			if cur.Version != in.Version {
				return ErrVersionConflict
			}
			self = *id
		}
		h, err := normHandle(in.Handle, in.Title, "post")
		if err != nil {
			return err
		}
		if h, err = uniqueHandle(ctx, tx, "articles", "blog_id", in.BlogID, h, self); err != nil {
			return err
		}
		published, publishAt := publishState(in.Visible, in.PublishAt, cur.PublishedAt)
		if err := checkUnpublish(publishAt, in.UnpublishAt); err != nil {
			return err
		}
		if in.ImageAssetID != nil {
			if _, ok := s.assetOK(ctx, tx, *in.ImageAssetID); !ok {
				return fieldErr("image_asset_id", "invalid", "Choose an image from your files.")
			}
		}
		var aid uuid.UUID
		if id == nil {
			aid = ids.New()
			_, err = tx.Exec(ctx, `INSERT INTO articles (store_id, id, blog_id, title, handle, author, body_html, summary_html, image_asset_id, image_alt,
				tags, template_suffix, published_at, publish_at, seo_title, seo_description)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
				tx.StoreID(), aid, in.BlogID, in.Title, h, in.Author, in.BodyHTML, in.SummaryHTML, in.ImageAssetID, clean(in.ImageAlt, 512), tags,
				strings.TrimSpace(in.TemplateSuffix), published, publishAt, clean(in.SEOTitle, 70), clean(in.SEODescription, 320))
		} else {
			aid = *id
			_, err = tx.Exec(ctx, `UPDATE articles SET blog_id = $2, title = $3, handle = $4, author = $5, body_html = $6, summary_html = $7,
				image_asset_id = $8, image_alt = $9, tags = $10, template_suffix = $11, published_at = $12, publish_at = $13, seo_title = $14,
				seo_description = $15, version = version + 1 WHERE id = $1`,
				aid, in.BlogID, in.Title, h, in.Author, in.BodyHTML, in.SummaryHTML, in.ImageAssetID, clean(in.ImageAlt, 512), tags,
				strings.TrimSpace(in.TemplateSuffix), published, publishAt, clean(in.SEOTitle, 70), clean(in.SEODescription, 320))
			oldURL, newURL := storelinks.ArticlePath(cur.BlogHandle, cur.Handle), storelinks.ArticlePath(blog.Handle, h)
			if err == nil && oldURL != newURL {
				err = s.AutoRedirect(ctx, tx, oldURL, newURL)
			}
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE articles SET unpublish_at = $2 WHERE id = $1`, aid, in.UnpublishAt); err != nil {
			return err
		}
		if a, err = getArticle(ctx, tx, aid, false); err != nil {
			return err
		}
		action := map[bool]string{true: "article.created", false: "article.updated"}[id == nil]
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "article", ResourceID: aid.String(), Metadata: map[string]any{"title": a.Title}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, action, "article", aid)
	})
	return a, err
}

func (s *Service) assetOK(ctx context.Context, tx db.TenantTx, id uuid.UUID) (string, bool) {
	if s.media == nil {
		return "", true
	}
	v, err := s.media.Views(ctx, tx, []uuid.UUID{id})
	if err != nil {
		return "", false
	}
	a, ok := v[id]
	return a.URL, ok && a.Kind == "image"
}

func (s *Service) DeleteArticles(ctx context.Context, ids []uuid.UUID) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM articles WHERE id = ANY($1)`, ids); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "article.deleted", ResourceType: "article", Metadata: map[string]any{"ids": ids}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "article.deleted", "article", uuid.Nil)
	})
}

// ---------- comments ----------

type Comment struct {
	ID           uuid.UUID `json:"id"`
	ArticleID    uuid.UUID `json:"article_id"`
	ArticleTitle string    `json:"article_title"`
	Author       string    `json:"author"`
	Email        string    `json:"email"`
	Body         string    `json:"body"`
	Status       string    `json:"status"`
	SpamScore    int       `json:"spam_score"`
	CreatedAt    time.Time `json:"created_at"`
}

// Comments lists comments for moderation (default: pending first).
func (s *Service) Comments(ctx context.Context, status string, limit, offset int) ([]Comment, int64, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	out := []Comment{}
	var total int64
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM comments WHERE ($1 = '' OR status = $1)`, status).Scan(&total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.id, c.article_id, a.title, c.author, c.email, c.body, c.status, c.spam_score, c.created_at
			FROM comments c JOIN articles a ON a.store_id = c.store_id AND a.id = c.article_id
			WHERE ($1 = '' OR c.status = $1) ORDER BY c.status = 'pending' DESC, c.created_at DESC LIMIT $2 OFFSET $3`, status, limit, max(offset, 0))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Comment, error) {
			var c Comment
			return c, r.Scan(&c.ID, &c.ArticleID, &c.ArticleTitle, &c.Author, &c.Email, &c.Body, &c.Status, &c.SpamScore, &c.CreatedAt)
		})
		return err
	})
	return out, total, err
}

// ModerateComments publishes, marks as spam or removes comments.
func (s *Service) ModerateComments(ctx context.Context, ids []uuid.UUID, status string) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	if status != "published" && status != "spam" && status != "removed" && status != "pending" {
		return fieldErr("status", "invalid", "Choose publish, spam or remove.")
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE comments SET status = $2 WHERE id = ANY($1)`, ids, status); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "comment." + status, ResourceType: "comment", Metadata: map[string]any{"ids": ids}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "article.comments", "article", uuid.Nil)
	})
}

type CommentInput struct {
	Author string
	Email  string
	Body   string
	IP     netip.Addr
	UA     string
	Honey  string // hidden field a person never fills
}

var linkRe = regexp.MustCompile(`(?i)https?://|www\.`)
var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// spamScore: simple heuristics (specs 21 §2) — links, honeypot, shouting,
// repeated characters.
func spamScore(body, honey string) int {
	score := 0
	if honey != "" {
		score += 100
	}
	score += 25 * min(len(linkRe.FindAllString(body, -1)), 4)
	letters, upper := 0, 0
	for _, r := range body {
		if r >= 'A' && r <= 'Z' {
			upper++
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			letters++
		}
	}
	if letters > 20 && upper*10 > letters*7 {
		score += 30
	}
	for _, w := range []string{"viagra", "casino", "crypto", "loan", "bitcoin", "seo services"} {
		if strings.Contains(strings.ToLower(body), w) {
			score += 40
		}
	}
	return score
}

// PostComment adds a storefront comment (status from the blog's policy and
// the spam score) and tells staff when one awaits moderation.
func (s *Service) PostComment(ctx context.Context, tx db.TenantTx, articleID uuid.UUID, in CommentInput) (string, error) {
	var comments, title, blogHandle, handle string
	if err := tx.QueryRow(ctx, `SELECT b.comments, a.title, b.handle, a.handle FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
		WHERE a.id = $1 AND a.published_at IS NOT NULL`, articleID).Scan(&comments, &title, &blogHandle, &handle); err != nil {
		if noRows(err) {
			return "", ErrArticleNotFound
		}
		return "", err
	}
	if comments == "disabled" {
		return "", ErrCommentsClosed
	}
	in.Author, in.Email = clean(in.Author, 100), strings.ToLower(strings.TrimSpace(in.Email))
	in.Body = strings.TrimSpace(in.Body)
	switch {
	case in.Author == "":
		return "", fieldErr("author", "required", "Enter your name.")
	case !emailRe.MatchString(in.Email) || len(in.Email) > 254:
		return "", fieldErr("email", "invalid", "Enter a valid email address.")
	case in.Body == "" || len([]rune(in.Body)) > 5000:
		return "", fieldErr("body", "invalid", "Write a comment (up to 5,000 characters).")
	}
	score := spamScore(in.Body, in.Honey)
	status := "pending"
	switch {
	case score >= 60:
		status = "spam"
	case comments == "auto_published":
		status = "published"
	}
	var ip *netip.Addr
	if in.IP.IsValid() {
		ip = &in.IP
	}
	id := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO comments (store_id, id, article_id, author, email, body, status, spam_score, ip, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, tx.StoreID(), id, articleID, in.Author, in.Email, in.Body, status, score, ip,
		clean(in.UA, 300)); err != nil {
		return "", err
	}
	if status == "pending" && s.notify != nil {
		if err := s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "comment_pending", Title: "New comment on " + title,
			Body: in.Author + ": " + clean(in.Body, 120), Link: s.adminURL(ctx, "/content/blog-posts/comments"), Permission: authz.OnlineContent,
			Vars: map[string]string{"article": title, "author": in.Author}}); err != nil {
			return "", err
		}
	}
	if status == "published" {
		if err := s.emit(ctx, tx, "article.comments", "article", articleID); err != nil {
			return "", err
		}
	}
	return status, nil
}

func (s *Service) adminURL(ctx context.Context, path string) string {
	if s.cfg.AdminURL == "" {
		return ""
	}
	return strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + current(ctx).Handle + path
}

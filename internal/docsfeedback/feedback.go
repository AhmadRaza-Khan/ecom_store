// Package docsfeedback counts "Was this page helpful?" votes on
// sooquna.com/docs (specs 33 §1) and sooquna.com/help (specs-v2/59), and
// help searches that found nothing. Only totals per page (or query) and
// language are kept: no voter, IP or comment is stored.
package docsfeedback

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// pathRe matches docs and help pages (the table's CHECK is the same).
var pathRe = regexp.MustCompile(`^/(ar/)?(docs|help)(/[a-z0-9._-]+)*$`)

// perIP: a reader can vote on many pages, not flood one.
var perIP = ratelimit.Limit{Rate: 30.0 / 3600, Burst: 30}

type Service struct {
	pool     *pgxpool.Pool // platform pool
	limiter  *ratelimit.Limiter
	ipSource httpx.ClientIPSource
}

func NewService(pool *pgxpool.Pool, limiter *ratelimit.Limiter, ipSource httpx.ClientIPSource) *Service {
	return &Service{pool: pool, limiter: limiter, ipSource: ipSource}
}

// Vote is one answer.
type Vote struct {
	Path    string `json:"path"`
	Locale  string `json:"locale"`
	Helpful *bool  `json:"helpful"`
}

func (v Vote) check() error {
	switch {
	case len(v.Path) > 200 || !pathRe.MatchString(v.Path):
		return errs.Invalid("invalid_feedback", "Unknown page.", errs.FieldError{Field: "path", Code: "invalid", Message: "Unknown page."})
	case v.Locale != "en" && v.Locale != "ar":
		return errs.Invalid("invalid_feedback", "Unknown language.", errs.FieldError{Field: "locale", Code: "invalid", Message: "Unknown language."})
	case v.Helpful == nil:
		return errs.Invalid("invalid_feedback", "Say whether the page helped.", errs.FieldError{Field: "helpful", Code: "required", Message: "Required."})
	}
	return nil
}

// Record adds one vote.
func (s *Service) Record(ctx context.Context, v Vote, ip string) error {
	if err := v.check(); err != nil {
		return err
	}
	if res, err := s.limiter.Allow(ctx, "docs_feedback:ip:"+ip, perIP); err != nil {
		return err
	} else if !res.Allowed {
		return errs.RateLimited("too_many_votes", "Thanks — you've sent a lot of feedback. Try again later.", res.RetryAfter)
	}
	yes, no := 0, 1
	if *v.Helpful {
		yes, no = 1, 0
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO docs_feedback (path, locale, helpful, not_helpful) VALUES ($1, $2, $3, $4)
		ON CONFLICT (path, locale) DO UPDATE SET helpful = docs_feedback.helpful + $3, not_helpful = docs_feedback.not_helpful + $4, updated_at = now()`,
		v.Path, v.Locale, yes, no)
	if err != nil {
		return fmt.Errorf("docsfeedback: record: %w", err)
	}
	return nil
}

// Totals is a page's count.
type Totals struct {
	Path       string `json:"path"`
	Locale     string `json:"locale"`
	Helpful    int64  `json:"helpful"`
	NotHelpful int64  `json:"not_helpful"`
}

// Pages lists the totals, least helpful first (read by the docs team with
// SQL or a report; there's no screen for it).
func (s *Service) Pages(ctx context.Context) ([]Totals, error) {
	rows, err := s.pool.Query(ctx, `SELECT path, locale, helpful, not_helpful FROM docs_feedback ORDER BY not_helpful DESC, helpful, path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Totals
	for rows.Next() {
		var t Totals
		if err := rows.Scan(&t.Path, &t.Locale, &t.Helpful, &t.NotHelpful); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Handler serves POST /public/v1/docs-feedback.
func (s *Service) Handler(w http.ResponseWriter, r *http.Request) {
	var v Vote
	if err := httpx.DecodeJSON(w, r, &v, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.Record(r.Context(), v, httpx.ClientIP(r, s.ipSource).String()); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

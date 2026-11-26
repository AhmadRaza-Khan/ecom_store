package docsfeedback

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// Help searches with no result (specs-v2/59 §5: the content backlog). The
// help panel in the admin and the help site send them; only the query, its
// language and a count are kept.

// perIPSearch: a person types several searches, not hundreds.
var perIPSearch = ratelimit.Limit{Rate: 60.0 / 3600, Burst: 30}

// Miss is a search that found nothing.
type Miss struct {
	Query  string `json:"query"`
	Locale string `json:"locale"`
}

// normQuery lower-cases and collapses a query. Queries that look like
// personal data (an email address, a phone or order number) are dropped:
// "" means don't record.
func normQuery(q string) string {
	q = strings.ToLower(strings.Join(strings.Fields(strings.ToValidUTF8(q, "")), " "))
	if utf8.RuneCountInString(q) < 2 {
		return ""
	}
	if utf8.RuneCountInString(q) > 100 {
		q = string([]rune(q)[:100])
	}
	digits := 0
	for _, r := range q {
		if unicode.IsDigit(r) {
			digits++
		}
	}
	if strings.Contains(q, "@") || digits >= 6 {
		return ""
	}
	return q
}

// RecordMiss counts one search with no result.
func (s *Service) RecordMiss(ctx context.Context, m Miss, ip string) error {
	if m.Locale != "en" && m.Locale != "ar" {
		return errs.Invalid("invalid_search", "Unknown language.", errs.FieldError{Field: "locale", Code: "invalid", Message: "Unknown language."})
	}
	q := normQuery(m.Query)
	if q == "" {
		return nil
	}
	if res, err := s.limiter.Allow(ctx, "help_search:ip:"+ip, perIPSearch); err != nil {
		return err
	} else if !res.Allowed {
		return nil // not worth an error in the searcher's face
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO help_searches (query, locale, searches) VALUES ($1, $2, 1)
		ON CONFLICT (query, locale) DO UPDATE SET searches = help_searches.searches + 1, last_seen = now()`, q, m.Locale)
	if err != nil {
		return fmt.Errorf("docsfeedback: help search: %w", err)
	}
	return nil
}

// MissCount is one query in the backlog.
type MissCount struct {
	Query    string `json:"query"`
	Locale   string `json:"locale"`
	Searches int64  `json:"searches"`
}

// Misses lists the most searched queries with no result (read with SQL or
// a report, like Pages).
func (s *Service) Misses(ctx context.Context, limit int) ([]MissCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT query, locale, searches FROM help_searches ORDER BY searches DESC, last_seen DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MissCount
	for rows.Next() {
		var m MissCount
		if err := rows.Scan(&m.Query, &m.Locale, &m.Searches); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MissHandler serves POST /public/v1/help-searches.
func (s *Service) MissHandler(w http.ResponseWriter, r *http.Request) {
	var m Miss
	if err := httpx.DecodeJSON(w, r, &m, 2<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.RecordMiss(r.Context(), m, httpx.ClientIP(r, s.ipSource).String()); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

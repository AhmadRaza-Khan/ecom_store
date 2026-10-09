package content

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var ErrRedirectNotFound = errs.NotFound("redirect_not_found", "Redirect not found.")

type Redirect struct {
	ID        uuid.UUID `json:"id"`
	Path      string    `json:"path"`
	Target    string    `json:"target"`
	Kind      int       `json:"kind"`
	Force     bool      `json:"force"`
	Automatic bool      `json:"automatic"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type RedirectInput struct {
	Path   string `json:"path"`
	Target string `json:"target"`
	Kind   int    `json:"kind"`
	Force  bool   `json:"force"`
}

// normPath: "/old-page?x=1" (leading slash, no host, no fragment, no
// trailing slash).
func normPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if u, err := url.Parse(p); err == nil && u.Host != "" {
		p = u.RequestURI()
	}
	if i := strings.IndexByte(p, '#'); i >= 0 {
		p = p[:i]
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	if p == "/" || len(p) > 1024 || strings.ContainsAny(p, " \t\n") {
		return "", fieldErr("path", "invalid", "Enter the old path, like /old-page.")
	}
	return p, nil
}

// normTarget: a path on the store or an absolute http(s) URL.
func normTarget(t string) (string, error) {
	t = strings.TrimSpace(t)
	if strings.HasPrefix(t, "/") && !strings.HasPrefix(t, "//") && len(t) <= 2048 && !strings.ContainsAny(t, " \t\n") {
		return t, nil
	}
	u, err := url.Parse(t)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(t) > 2048 {
		return "", fieldErr("target", "invalid", "Enter a path like /new-page or a full https:// link.")
	}
	return t, nil
}

func scanRedirect(r pgx.Row) (Redirect, error) {
	var x Redirect
	err := r.Scan(&x.ID, &x.Path, &x.Target, &x.Kind, &x.Force, &x.Automatic, &x.CreatedAt, &x.UpdatedAt)
	return x, err
}

const redirectCols = `id, path, target, kind, force, automatic, created_at, updated_at`

// checkLoop refuses chains that come back to where they started.
func checkLoop(ctx context.Context, tx db.TenantTx, path, target string) error {
	seen := map[string]bool{strings.ToLower(path): true}
	cur := target
	for i := 0; i < 20; i++ {
		if !strings.HasPrefix(cur, "/") {
			return nil // leaves the store
		}
		p := strings.ToLower(strings.TrimSuffix(strings.SplitN(cur, "#", 2)[0], "/"))
		if seen[p] {
			return fieldErr("target", "loop", "This redirect would loop back to "+path+".")
		}
		seen[p] = true
		var next string
		err := tx.QueryRow(ctx, `SELECT target FROM redirects WHERE lower(path) = $1`, p).Scan(&next)
		if noRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		cur = next
	}
	return fieldErr("target", "loop", "This redirect chain is too long.")
}

func (s *Service) saveRedirect(ctx context.Context, tx db.TenantTx, id *uuid.UUID, in RedirectInput, automatic bool) (Redirect, error) {
	path, err := normPath(in.Path)
	if err != nil {
		return Redirect{}, err
	}
	target, err := normTarget(in.Target)
	if err != nil {
		return Redirect{}, err
	}
	if strings.EqualFold(strings.TrimSuffix(target, "/"), path) {
		return Redirect{}, fieldErr("target", "loop", "A page can't redirect to itself.")
	}
	if in.Kind == 0 {
		in.Kind = 301
	}
	if in.Kind != 301 && in.Kind != 302 {
		return Redirect{}, fieldErr("kind", "invalid", "Choose permanent (301) or temporary (302).")
	}
	if err := checkLoop(ctx, tx, path, target); err != nil {
		return Redirect{}, err
	}
	var r Redirect
	if id == nil {
		// A handle change replaces whatever redirect had the old path;
		// merchants get "already exists" instead.
		conflict := ``
		if automatic {
			conflict = ` ON CONFLICT (store_id, lower(path)) DO UPDATE SET target = excluded.target, kind = excluded.kind, force = excluded.force,
			  automatic = excluded.automatic`
		}
		r, err = scanRedirect(tx.QueryRow(ctx, `INSERT INTO redirects (store_id, id, path, target, kind, force, automatic) VALUES ($1, $2, $3, $4, $5, $6, $7)`+
			conflict+` RETURNING `+redirectCols, tx.StoreID(), ids.New(), path, target, in.Kind, in.Force, automatic))
	} else {
		r, err = scanRedirect(tx.QueryRow(ctx, `UPDATE redirects SET path = $2, target = $3, kind = $4, force = $5, automatic = false
			WHERE id = $1 RETURNING `+redirectCols, *id, path, target, in.Kind, in.Force))
		if noRows(err) {
			return r, ErrRedirectNotFound
		}
	}
	if err != nil {
		var pg interface{ SQLState() string }
		if errors.As(err, &pg) && pg.SQLState() == "23505" {
			return r, fieldErr("path", "taken", "There's already a redirect from this path.")
		}
		return r, err
	}
	return r, s.emit(ctx, tx, "redirect.updated", "redirect", r.ID)
}

// AutoRedirect is called when a handle changes (pages, products,
// collections, articles): the old URL keeps working. A redirect pointing at
// the old URL is repointed to avoid chains.
func (s *Service) AutoRedirect(ctx context.Context, tx db.TenantTx, from, to string) error {
	if from == to {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM redirects WHERE lower(path) = lower($1)`, to); err != nil { // the new URL is live again
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE redirects SET target = $2 WHERE lower(target) = lower($1)`, from, to); err != nil {
		return err
	}
	_, err := s.saveRedirect(ctx, tx, nil, RedirectInput{Path: from, Target: to, Kind: 301}, true)
	return err
}

func (s *Service) CreateRedirect(ctx context.Context, in RedirectInput) (Redirect, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Redirect{}, err
	}
	var r Redirect
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if r, err = s.saveRedirect(ctx, tx, nil, in, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "redirect.created", ResourceType: "redirect", ResourceID: r.ID.String(),
			Metadata: map[string]any{"path": r.Path, "target": r.Target}})
	})
	return r, err
}

func (s *Service) UpdateRedirect(ctx context.Context, id uuid.UUID, in RedirectInput) (Redirect, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Redirect{}, err
	}
	var r Redirect
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if r, err = s.saveRedirect(ctx, tx, &id, in, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "redirect.updated", ResourceType: "redirect", ResourceID: id.String(),
			Metadata: map[string]any{"path": r.Path, "target": r.Target}})
	})
	return r, err
}

// DeleteRedirects deletes one or more redirects.
func (s *Service) DeleteRedirects(ctx context.Context, ids []uuid.UUID) (int, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return 0, err
	}
	var n int
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM redirects WHERE id = ANY($1)`, ids)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		if err := s.emit(ctx, tx, "redirect.deleted", "redirect", uuid.Nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "redirect.deleted", ResourceType: "redirect", Metadata: map[string]any{"count": n}})
	})
	return n, err
}

type RedirectPage struct {
	Data  []Redirect `json:"data"`
	Total int64      `json:"total"`
}

// Redirects lists redirects, searchable by path or target.
func (s *Service) Redirects(ctx context.Context, q string, limit, offset int) (RedirectPage, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return RedirectPage{}, err
	}
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	out := RedirectPage{Data: []Redirect{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(strings.TrimSpace(q))) + "%"
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM redirects WHERE lower(path) LIKE $1 OR lower(target) LIKE $1`, like).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+redirectCols+` FROM redirects WHERE lower(path) LIKE $1 OR lower(target) LIKE $1
			ORDER BY created_at DESC, id LIMIT $2 OFFSET $3`, like, limit, max(offset, 0))
		if err != nil {
			return err
		}
		out.Data, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Redirect, error) { return scanRedirect(r) })
		return err
	})
	return out, err
}

// ExportRedirects writes Shopify's redirect CSV ("Redirect from,Redirect to").
func (s *Service) ExportRedirects(ctx context.Context, w io.Writer) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT path, target FROM redirects ORDER BY path`)
		if err != nil {
			return err
		}
		defer rows.Close()
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Redirect from", "Redirect to"})
		for rows.Next() {
			var p, t string
			if err := rows.Scan(&p, &t); err != nil {
				return err
			}
			_ = cw.Write([]string{csvSafe(p), csvSafe(t)})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "redirect.exported", ResourceType: "redirect"})
	})
}

// csvSafe defuses spreadsheet formulas.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

type ImportResult struct {
	Created int           `json:"created"`
	Errors  []ImportError `json:"errors"`
}

type ImportError struct {
	Row     int    `json:"row"`
	Message string `json:"message"`
}

// ImportRedirects reads "Redirect from,Redirect to" rows (up to 20,000).
// Good rows are saved; bad ones are reported by row.
func (s *Service) ImportRedirects(ctx context.Context, r io.Reader) (ImportResult, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return ImportResult{}, err
	}
	res := ImportResult{Errors: []ImportError{}}
	cr := csv.NewReader(io.LimitReader(r, 10<<20))
	cr.FieldsPerRecord = -1
	records, err := cr.ReadAll()
	if err != nil {
		return res, errs.Invalid("invalid_csv", "That isn't a valid CSV file.")
	}
	if len(records) > 20001 {
		return res, errs.Invalid("too_many_rows", "Import at most 20,000 redirects at a time.")
	}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		for i, rec := range records {
			if i == 0 && len(rec) > 0 && strings.Contains(strings.ToLower(rec[0]), "redirect") {
				continue // header
			}
			if len(rec) < 2 {
				res.Errors = append(res.Errors, ImportError{Row: i + 1, Message: "needs two columns: from and to"})
				continue
			}
			// Each row in its own savepoint: a bad row doesn't undo the rest.
			sp := "r" + strconv.Itoa(i)
			if _, err := tx.Exec(ctx, "SAVEPOINT "+sp); err != nil {
				return err
			}
			if _, err := s.saveRedirect(ctx, tx, nil, RedirectInput{Path: strings.TrimPrefix(rec[0], "'"), Target: strings.TrimPrefix(rec[1], "'"), Kind: 301}, false); err != nil {
				if _, rerr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+sp); rerr != nil {
					return rerr
				}
				res.Errors = append(res.Errors, ImportError{Row: i + 1, Message: errMessage(err)})
				continue
			}
			res.Created++
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "redirect.imported", ResourceType: "redirect",
			Metadata: map[string]any{"created": res.Created, "errors": len(res.Errors)}})
	})
	return res, err
}

// LookupRedirect finds the redirect for a storefront path (the renderer
// asks on 404, and for forced ones before routing). A redirect from a path
// with a query matches that query exactly; one without matches any query,
// which is carried over to the target (as on Shopify).
func LookupRedirect(ctx context.Context, tx db.TenantTx, path, rawQuery string, forcedOnly bool) (target string, kind int, ok bool) {
	p := strings.ToLower(strings.TrimSuffix(path, "/"))
	if p == "" {
		return "", 0, false
	}
	cands := []string{p}
	if rawQuery != "" {
		cands = []string{p + "?" + strings.ToLower(rawQuery), p}
	}
	q := `SELECT path, target, kind FROM redirects WHERE lower(path) = ANY($1)`
	if forcedOnly {
		q += ` AND force`
	}
	q += ` ORDER BY length(path) DESC LIMIT 1`
	var from string
	if err := tx.QueryRow(ctx, q, cands).Scan(&from, &target, &kind); err != nil {
		return "", 0, false
	}
	if rawQuery != "" && !strings.Contains(from, "?") {
		target = withQuery(target, rawQuery)
	}
	return target, kind, true
}

// withQuery appends the visitor's query to a redirect target, keeping any
// fragment last.
func withQuery(target, rawQuery string) string {
	frag := ""
	if i := strings.IndexByte(target, '#'); i >= 0 {
		target, frag = target[:i], target[i:]
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return target + sep + rawQuery + frag
}

// errMessage is what an import row reports.
func errMessage(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return "This row couldn't be saved."
}

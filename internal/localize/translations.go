package localize

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

var (
	ErrResource     = errs.NotFound("translation_resource_not_found", "There's nothing to translate here.")
	ErrResourceType = errs.Invalid("unknown_resource_type", "Unknown kind of content.")
	ErrSameLocale   = errs.Invalid("translation_primary_locale", "Content in the primary language is edited where it lives, not here.")
)

// Digest is the source text's fingerprint stored with a translation.
func Digest(source string) string {
	h := sha256.Sum256([]byte(source))
	return hex.EncodeToString(h[:12])
}

// FieldTranslation is one field in the side-by-side editor.
type FieldTranslation struct {
	Field
	Value    string `json:"value"`
	Outdated bool   `json:"outdated"` // the source changed since it was translated
}

type ResourceTranslation struct {
	Type   string             `json:"type"`
	ID     string             `json:"id"`
	Locale string             `json:"locale"`
	Fields []FieldTranslation `json:"fields"`
}

func (s *Service) checkLocale(ctx context.Context, tx db.TenantTx, locale string) error {
	if locale == current(ctx).PrimaryLocale {
		return ErrSameLocale
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM store_locales WHERE locale = $1)`, locale).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotAdded
	}
	return nil
}

type stored struct {
	value, digest string
}

func storedFor(ctx context.Context, tx db.TenantTx, typ, id, locale string) (map[string]stored, error) {
	rows, err := tx.Query(ctx, `SELECT key, value, digest FROM translations WHERE resource_type = $1 AND resource_id = $2 AND locale = $3`, typ, id, locale)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]stored{}
	for rows.Next() {
		var k string
		var v stored
		if err := rows.Scan(&k, &v.value, &v.digest); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func (s *Service) resourceTranslation(ctx context.Context, tx db.TenantTx, typ, id, locale string) (ResourceTranslation, error) {
	r, ok := resources[typ]
	if !ok {
		return ResourceTranslation{}, ErrResourceType
	}
	fields, err := r.source(ctx, tx, id)
	if err != nil {
		return ResourceTranslation{}, err
	}
	have, err := storedFor(ctx, tx, typ, id, locale)
	if err != nil {
		return ResourceTranslation{}, err
	}
	out := ResourceTranslation{Type: typ, ID: id, Locale: locale, Fields: make([]FieldTranslation, 0, len(fields))}
	for _, f := range fields {
		if strings.TrimSpace(f.Source) == "" && have[f.Key].value == "" {
			continue // nothing to translate
		}
		ft := FieldTranslation{Field: f}
		if st, ok := have[f.Key]; ok {
			ft.Value, ft.Outdated = st.value, st.digest != Digest(f.Source)
		}
		if f.Kind == "html" {
			// The admin renders it as HTML, and a theme's rich text settings
			// come from JSON edited in the code editor, unsanitized. (The
			// digest above stays on the stored source.)
			ft.Source = catalog.SanitizeHTML(f.Source)
		}
		out.Fields = append(out.Fields, ft)
	}
	return out, nil
}

// Get returns a resource's fields with their translations into locale.
func (s *Service) Get(ctx context.Context, typ, id, locale string) (ResourceTranslation, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return ResourceTranslation{}, err
	}
	var out ResourceTranslation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.checkLocale(ctx, tx, locale); err != nil {
			return err
		}
		var err error
		out, err = s.resourceTranslation(ctx, tx, typ, id, locale)
		return err
	})
	return out, err
}

// clean checks one translated value for its field kind.
func clean(f Field, v string) (string, error) {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || len(v) > 200_000 {
		return "", errs.Invalid("invalid_translation", "The translation of "+f.Key+" is too long or not valid text.")
	}
	switch f.Kind {
	case "html":
		return catalog.SanitizeHTML(v), nil
	case "handle":
		h := Handleize(v)
		if v != "" && h == "" {
			return "", errs.Invalid("invalid_handle", "A translated URL handle needs letters or numbers.", errs.FieldError{Field: f.Key, Code: "invalid"})
		}
		return h, nil
	}
	return strings.Map(func(r rune) rune {
		if r == '<' || r == '>' {
			return -1
		}
		return r
	}, v), nil
}

// Handleize makes a URL handle that keeps Arabic (and other) letters.
func Handleize(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r == '-' || r == ' ' || r == '_' || r == '/':
			if b.Len() > 0 && !dash {
				b.WriteByte('-')
				dash = true
			}
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r > 127 && (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r)):
			b.WriteRune(r)
			dash = false
		}
	}
	return strings.Trim(b.String(), "-")
}

// Put saves translations of one resource into locale. An empty value
// removes the translation (the source shows again).
func (s *Service) Put(ctx context.Context, typ, id, locale string, values map[string]string) (ResourceTranslation, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return ResourceTranslation{}, err
	}
	var out ResourceTranslation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.checkLocale(ctx, tx, locale); err != nil {
			return err
		}
		if err := s.put(ctx, tx, typ, id, locale, values); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "translation.updated", ResourceType: typ, ResourceID: id,
			Metadata: map[string]any{"locale": locale, "keys": len(values)}}); err != nil {
			return err
		}
		var err error
		out, err = s.resourceTranslation(ctx, tx, typ, id, locale)
		return err
	})
	return out, err
}

func (s *Service) put(ctx context.Context, tx db.TenantTx, typ, id, locale string, values map[string]string) error {
	r, ok := resources[typ]
	if !ok {
		return ErrResourceType
	}
	fields, err := r.source(ctx, tx, id)
	if err != nil {
		return err
	}
	byKey := map[string]Field{}
	for _, f := range fields {
		byKey[f.Key] = f
	}
	author := audit.ActorFrom(ctx).Name
	for k, v := range values {
		f, ok := byKey[k]
		if !ok {
			return errs.Invalid("unknown_translation_key", fmt.Sprintf("%q can't be translated here.", k), errs.FieldError{Field: k, Code: "unknown"})
		}
		v, err := clean(f, v)
		if err != nil {
			return err
		}
		if v == "" {
			if _, err := tx.Exec(ctx, `DELETE FROM translations WHERE resource_type = $1 AND resource_id = $2 AND locale = $3 AND key = $4`, typ, id, locale, k); err != nil {
				return err
			}
			continue
		}
		if f.Kind == "handle" {
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM translations WHERE resource_type = $1 AND locale = $2 AND key = 'handle' AND value = $3 AND resource_id <> $4)`,
				typ, locale, v, id).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return errs.Conflict("handle_taken", "Another "+typ+" already uses this handle in this language.")
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO translations (store_id, resource_type, resource_id, locale, key, value, digest, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (store_id, resource_type, resource_id, locale, key) DO UPDATE SET value = excluded.value, digest = excluded.digest,
			  updated_by = excluded.updated_by, updated_at = now()`, tx.StoreID(), typ, id, locale, k, v, Digest(f.Source), author); err != nil {
			return err
		}
	}
	return nil
}

// ---------- resource list with progress ----------

type ResourceSummary struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Title      string `json:"title"`
	Fields     int    `json:"fields"`
	Translated int    `json:"translated"`
	Outdated   int    `json:"outdated"`
}

// List shows resources of one type with how much of each is translated.
// status: "" | untranslated | outdated.
func (s *Service) List(ctx context.Context, typ, locale, q, status string, offset int) ([]ResourceSummary, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	r, ok := resources[typ]
	if !ok {
		return nil, ErrResourceType
	}
	out := []ResourceSummary{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.checkLocale(ctx, tx, locale); err != nil {
			return err
		}
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(strings.TrimSpace(q))) + "%"
		rows, err := tx.Query(ctx, r.list, like, 100, max(offset, 0))
		if err != nil {
			return err
		}
		type ref struct{ id, title string }
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ref, error) {
			var x ref
			return x, r.Scan(&x.id, &x.title)
		})
		if err != nil {
			return err
		}
		for _, x := range list {
			rt, err := s.resourceTranslation(ctx, tx, typ, x.id, locale)
			if errors.Is(err, ErrResource) {
				continue
			}
			if err != nil {
				return err
			}
			sum := ResourceSummary{Type: typ, ID: x.id, Title: x.title, Fields: len(rt.Fields)}
			for _, f := range rt.Fields {
				if f.Value != "" {
					sum.Translated++
				}
				if f.Outdated {
					sum.Outdated++
				}
			}
			if status == "untranslated" && sum.Translated == sum.Fields || status == "outdated" && sum.Outdated == 0 {
				continue
			}
			out = append(out, sum)
		}
		return nil
	})
	return out, err
}

// ---------- CSV export / import ----------

var csvHeader = []string{"Type", "Identification", "Field", "Locale", "Default content", "Translated content", "Status"}

// Export writes the translations of the given types (all when empty) as CSV.
func (s *Service) Export(ctx context.Context, locale string, types []string, w io.Writer) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	if len(types) == 0 {
		types = ResourceTypes
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(csvHeader); err != nil {
		return err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.checkLocale(ctx, tx, locale); err != nil {
			return err
		}
		for _, typ := range types {
			r, ok := resources[typ]
			if !ok {
				return ErrResourceType
			}
			for offset := 0; ; offset += 500 {
				rows, err := tx.Query(ctx, r.list, "%", 500, offset)
				if err != nil {
					return err
				}
				ids, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
					var id, t string
					return id, r.Scan(&id, &t)
				})
				if err != nil {
					return err
				}
				for _, id := range ids {
					rt, err := s.resourceTranslation(ctx, tx, typ, id, locale)
					if errors.Is(err, ErrResource) {
						continue
					}
					if err != nil {
						return err
					}
					for _, f := range rt.Fields {
						st := "untranslated"
						switch {
						case f.Outdated:
							st = "outdated"
						case f.Value != "":
							st = "translated"
						}
						if err := cw.Write([]string{typ, id, f.Key, locale, f.Source, f.Value, st}); err != nil {
							return err
						}
					}
				}
				if len(ids) < 500 {
					break
				}
			}
		}
		return nil
	})
	cw.Flush()
	if err != nil {
		return err
	}
	return cw.Error()
}

type ImportResult struct {
	Updated int      `json:"updated"`
	Skipped int      `json:"skipped"`
	Errors  []string `json:"errors"`
}

// Import reads an exported CSV back: rows with translated content are
// saved; rows whose resource or field no longer exists are skipped.
func (s *Service) Import(ctx context.Context, r io.Reader) (ImportResult, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return ImportResult{}, err
	}
	body, err := io.ReadAll(io.LimitReader(r, 20<<20))
	if err != nil {
		return ImportResult{}, err
	}
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	cr := csv.NewReader(bytes.NewReader(body))
	cr.FieldsPerRecord = -1
	head, err := cr.Read()
	if err != nil || len(head) < 6 || !strings.EqualFold(strings.TrimSpace(head[0]), "Type") {
		return ImportResult{}, errs.Invalid("invalid_csv", "This isn't a translations CSV exported from Sooquna.")
	}
	type group struct{ typ, id, locale string }
	values := map[group]map[string]string{}
	var order []group
	res := ImportResult{Errors: []string{}}
	line := 1
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		line++
		if err != nil {
			return ImportResult{}, errs.Invalid("invalid_csv", fmt.Sprintf("Line %d can't be read: %v", line, err))
		}
		if len(rec) < 6 {
			res.Skipped++
			continue
		}
		g := group{strings.TrimSpace(rec[0]), strings.TrimSpace(rec[1]), strings.TrimSpace(rec[3])}
		if values[g] == nil {
			values[g] = map[string]string{}
			order = append(order, g)
		}
		values[g][strings.TrimSpace(rec[2])] = rec[5]
	}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		for _, g := range order {
			if _, ok := resources[g.typ]; !ok {
				res.Skipped += len(values[g])
				continue
			}
			if err := s.checkLocale(ctx, tx, g.locale); err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s %s: %s", g.typ, g.id, errs.As(err).Message))
				res.Skipped += len(values[g])
				continue
			}
			// Keep only known keys and non-empty values (an empty cell
			// means "not translated", not "delete").
			r := resources[g.typ]
			fields, err := r.source(ctx, tx, g.id)
			if err != nil {
				res.Skipped += len(values[g])
				continue
			}
			known := map[string]bool{}
			for _, f := range fields {
				known[f.Key] = true
			}
			keep := map[string]string{}
			for k, v := range values[g] {
				if known[k] && strings.TrimSpace(v) != "" {
					keep[k] = v
				} else {
					res.Skipped++
				}
			}
			if len(keep) == 0 {
				continue
			}
			if _, err := tx.Exec(ctx, "SAVEPOINT imp"); err != nil {
				return err
			}
			if err := s.put(ctx, tx, g.typ, g.id, g.locale, keep); err != nil {
				if _, e := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT imp"); e != nil {
					return e
				}
				res.Errors = append(res.Errors, fmt.Sprintf("%s %s: %s", g.typ, g.id, errs.As(err).Message))
				res.Skipped += len(keep)
				continue
			}
			res.Updated += len(keep)
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "translation.imported", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"updated": res.Updated, "skipped": res.Skipped}})
	})
	return res, err
}

// ---------- machine translation ----------

// Translator is a machine-translation provider (DeepL, Google…).
type Translator interface {
	Translate(ctx context.Context, from, to string, texts []string, html bool) ([]string, error)
}

// MonthlyMTChars is the machine-translation allowance per store per month.
const MonthlyMTChars = 200_000

var ErrNoMT = errs.Unavailable("mt_not_configured", "Automatic translation isn't set up on this platform yet.", nil)

func mtKey(store string) string { return "mt:" + store + ":" + time.Now().UTC().Format("2006-01") }

// Auto fills the untranslated (and optionally outdated) fields of one
// resource by machine translation. Merchants should review Arabic output.
func (s *Service) Auto(ctx context.Context, typ, id, locale string, outdated bool) (ResourceTranslation, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return ResourceTranslation{}, err
	}
	if s.mt == nil {
		return ResourceTranslation{}, ErrNoMT
	}
	var rt ResourceTranslation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.checkLocale(ctx, tx, locale); err != nil {
			return err
		}
		var err error
		rt, err = s.resourceTranslation(ctx, tx, typ, id, locale)
		return err
	})
	if err != nil {
		return rt, err
	}
	var texts, htmls []FieldTranslation
	chars := 0
	for _, f := range rt.Fields {
		if f.Kind == "handle" || (f.Value != "" && (!outdated || !f.Outdated)) {
			continue
		}
		chars += utf8.RuneCountInString(f.Source)
		if f.Kind == "html" {
			htmls = append(htmls, f)
		} else {
			texts = append(texts, f)
		}
	}
	if chars == 0 {
		return rt, nil
	}
	key := mtKey(current(ctx).ID.String())
	used, _ := s.rc.IncrBy(ctx, key, int64(chars)).Result()
	s.rc.Expire(ctx, key, 40*24*time.Hour)
	if used > MonthlyMTChars {
		s.rc.DecrBy(ctx, key, int64(chars))
		return rt, errs.Conflict("mt_quota", "This month's automatic translation allowance is used up.")
	}
	values := map[string]string{}
	from := current(ctx).PrimaryLocale
	for _, batch := range [][]FieldTranslation{texts, htmls} {
		if len(batch) == 0 {
			continue
		}
		src := make([]string, len(batch))
		for i, f := range batch {
			src[i] = f.Source
		}
		out, err := s.mt.Translate(ctx, from, locale, src, batch[0].Kind == "html")
		if err != nil {
			s.rc.DecrBy(ctx, key, int64(chars))
			return rt, errs.Unavailable("mt_failed", "Automatic translation failed. Try again later.", err)
		}
		for i, f := range batch {
			if i < len(out) {
				values[f.Key] = out[i]
			}
		}
	}
	return s.Put(ctx, typ, id, locale, values)
}

// ---------- reading translations (storefront) ----------

// Lookup returns translations of many resources of one type into locale:
// id → key → value.
func Lookup(ctx context.Context, tx db.TenantTx, typ, locale string, ids []string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if len(ids) == 0 || locale == "" {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT resource_id, key, value FROM translations WHERE resource_type = $1 AND locale = $2 AND resource_id = ANY($3)`,
		typ, locale, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, k, v string
		if err := rows.Scan(&id, &k, &v); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]string{}
		}
		out[id][k] = v
	}
	return out, rows.Err()
}

// ByHandle resolves a translated handle back to its resource id.
func ByHandle(ctx context.Context, tx db.TenantTx, typ, locale, handle string) (string, bool) {
	var id string
	err := tx.QueryRow(ctx, `SELECT resource_id FROM translations WHERE resource_type = $1 AND locale = $2 AND key = 'handle' AND value = $3 LIMIT 1`,
		typ, locale, handle).Scan(&id)
	return id, err == nil
}

// Coverage reports translated / total fields per locale for a summary
// (the Languages page).
func (s *Service) Coverage(ctx context.Context) (map[string]int, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return nil, err
	}
	out := map[string]int{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT locale, count(*) FROM translations GROUP BY locale`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l string
			var n int
			if err := rows.Scan(&l, &n); err != nil {
				return err
			}
			out[l] = n
		}
		return rows.Err()
	})
	return out, err
}

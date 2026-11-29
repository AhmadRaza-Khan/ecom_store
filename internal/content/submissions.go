package content

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

type Submission struct {
	ID        uuid.UUID         `json:"id"`
	FormType  string            `json:"form_type"`
	Name      string            `json:"name"`
	Email     string            `json:"email"`
	Phone     string            `json:"phone"`
	Body      string            `json:"body"`
	Fields    map[string]string `json:"fields"`
	PageURL   string            `json:"page_url"`
	SpamScore int               `json:"spam_score"`
	CreatedAt time.Time         `json:"created_at"`
	ReadAt    *time.Time        `json:"read_at"`
}

type ContactInput struct {
	Name, Email, Phone, Body string
	Fields                   map[string]string // other contact[...] fields
	PageURL                  string
	IP                       netip.Addr
	Honey                    string
}

// SubmitContact stores a storefront contact form and emails it to the
// store (specs 21 §7). Likely spam is kept (for review) but not emailed.
func (s *Service) SubmitContact(ctx context.Context, tx db.TenantTx, in ContactInput) error {
	in.Name, in.Phone = clean(in.Name, 100), clean(in.Phone, 40)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	in.Body = strings.TrimSpace(in.Body)
	if !emailRe.MatchString(in.Email) || len(in.Email) > 254 {
		return fieldErr("email", "invalid", "Enter a valid email address.")
	}
	if len([]rune(in.Body)) > 5000 {
		return fieldErr("body", "too_long", "Keep the message under 5,000 characters.")
	}
	fields := map[string]string{}
	for k, v := range in.Fields {
		if len(fields) >= 20 {
			break
		}
		fields[clean(k, 60)] = clean(v, 1000)
	}
	raw, _ := json.Marshal(fields)
	score := spamScore(in.Body, in.Honey)
	var ip *netip.Addr
	if in.IP.IsValid() {
		ip = &in.IP
	}
	id := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO contact_submissions (store_id, id, form_type, name, email, phone, body, fields, page_url, spam_score, ip)
		VALUES ($1, $2, 'contact', $3, $4, $5, $6, $7, $8, $9, $10)`, tx.StoreID(), id, in.Name, in.Email, in.Phone, in.Body, raw,
		clean(in.PageURL, 500), score, ip); err != nil {
		return err
	}
	if score >= 60 || s.notify == nil {
		return nil
	}
	var to string
	_ = tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, '') FROM store_settings`).Scan(&to)
	if to != "" {
		var lines []string
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lines = append(lines, k+": "+fields[k])
		}
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "contact_form", To: to, Locale: current(ctx).PrimaryLocale,
			EventID: "contact:" + id.String(), RelatedType: "contact_submission", RelatedID: id.String(), Link: s.adminURL(ctx, "/content/forms"),
			Vars: map[string]string{"name": cmpOr(in.Name, in.Email), "email": in.Email, "phone": in.Phone, "message": in.Body,
				"fields": strings.Join(lines, " · ")}}); err != nil {
			return err
		}
	}
	return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "contact_form", Title: "New message from " + cmpOr(in.Name, in.Email),
		Body: clean(in.Body, 140), Link: s.adminURL(ctx, "/content/forms"), Permission: authz.OnlineContent,
		Vars: map[string]string{"name": cmpOr(in.Name, in.Email)}})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

const subCols = `id, form_type, name, email, phone, body, fields, page_url, spam_score, created_at, read_at`

func scanSub(r pgx.Row) (Submission, error) {
	var x Submission
	var raw []byte
	err := r.Scan(&x.ID, &x.FormType, &x.Name, &x.Email, &x.Phone, &x.Body, &raw, &x.PageURL, &x.SpamScore, &x.CreatedAt, &x.ReadAt)
	x.Fields = map[string]string{}
	_ = json.Unmarshal(raw, &x.Fields)
	return x, err
}

type SubmissionList struct {
	Data   []Submission `json:"data"`
	Total  int64        `json:"total"`
	Unread int64        `json:"unread"`
}

// Submissions lists form messages (spam=true shows the likely-spam ones).
func (s *Service) Submissions(ctx context.Context, spam bool, limit, offset int) (SubmissionList, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return SubmissionList{}, err
	}
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	out := SubmissionList{Data: []Submission{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		where := `spam_score < 60`
		if spam {
			where = `spam_score >= 60`
		}
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE read_at IS NULL) FROM contact_submissions WHERE `+where).
			Scan(&out.Total, &out.Unread); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+subCols+` FROM contact_submissions WHERE `+where+` ORDER BY created_at DESC, id LIMIT $1 OFFSET $2`,
			limit, max(offset, 0))
		if err != nil {
			return err
		}
		out.Data, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Submission, error) { return scanSub(r) })
		return err
	})
	return out, err
}

// MarkSubmissions marks messages read or unread, or deletes them.
func (s *Service) MarkSubmissions(ctx context.Context, ids []uuid.UUID, action string) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	q := map[string]string{
		"read":   `UPDATE contact_submissions SET read_at = coalesce(read_at, now()) WHERE id = ANY($1)`,
		"unread": `UPDATE contact_submissions SET read_at = NULL WHERE id = ANY($1)`,
		"delete": `DELETE FROM contact_submissions WHERE id = ANY($1)`,
	}[action]
	if q == "" {
		return fieldErr("action", "invalid", "Choose read, unread or delete.")
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, q, ids); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "form_submission." + action, ResourceType: "contact_submission", Metadata: map[string]any{"ids": ids}})
	})
}

// ExportSubmissions writes messages as CSV.
func (s *Service) ExportSubmissions(ctx context.Context, w io.Writer) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+subCols+` FROM contact_submissions WHERE spam_score < 60 ORDER BY created_at DESC LIMIT 50000`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Submission, error) { return scanSub(r) })
		if err != nil {
			return err
		}
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Date", "Name", "Email", "Phone", "Message", "Other fields", "Page"})
		for _, x := range list {
			other, _ := json.Marshal(x.Fields)
			_ = cw.Write([]string{x.CreatedAt.UTC().Format(time.RFC3339), csvSafe(x.Name), csvSafe(x.Email), csvSafe(x.Phone), csvSafe(x.Body),
				csvSafe(string(other)), csvSafe(x.PageURL)})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "form_submission.exported", ResourceType: "contact_submission", Metadata: map[string]any{"count": len(list)}})
	})
}

// ---------- scheduled publishing ----------

type PublishArgs struct{}

func (PublishArgs) Kind() string { return "content.publish_scheduled" }

// PublishWorker publishes pages and blog posts whose time has come (every
// minute, specs 21 §10), store by store so events and cache purges follow.
type PublishWorker struct {
	river.WorkerDefaults[PublishArgs]
	Content *Service
	Pool    *pgxpool.Pool // sooquna_platform: finds due rows across stores
	Log     *slog.Logger
}

func (w *PublishWorker) Work(ctx context.Context, _ *river.Job[PublishArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id FROM pages WHERE publish_at <= now() AND published_at IS NULL AND deleted_at IS NULL
		UNION SELECT store_id FROM articles WHERE publish_at <= now() AND published_at IS NULL
		UNION SELECT store_id FROM pages WHERE unpublish_at <= now() AND deleted_at IS NULL
		UNION SELECT store_id FROM articles WHERE unpublish_at <= now()`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, sid := range stores {
		err := w.Content.tdb.WithStore(ctx, sid, func(tx db.TenantTx) error {
			for _, t := range []struct{ table, typ string }{{"pages", "page"}, {"articles", "article"}} {
				extra := ""
				if t.table == "pages" {
					extra = " AND deleted_at IS NULL"
				}
				rows, err := tx.Query(ctx, `UPDATE `+t.table+` SET published_at = publish_at, publish_at = NULL, version = version + 1
					WHERE publish_at <= now() AND published_at IS NULL`+extra+` RETURNING id`)
				if err != nil {
					return err
				}
				done, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
				if err != nil {
					return err
				}
				for _, id := range done {
					if err := w.Content.emit(ctx, tx, t.typ+".published", t.typ, id); err != nil {
						return err
					}
				}
				// Scheduled hiding (specs-v2/57).
				// nosemgrep: sql-string-concat -- table and extra are fixed
				rows, err = tx.Query(ctx, `UPDATE `+t.table+` SET published_at = NULL, unpublish_at = NULL, version = version + 1
					WHERE unpublish_at <= now()`+extra+` RETURNING id`)
				if err != nil {
					return err
				}
				hidden, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
				if err != nil {
					return err
				}
				for _, id := range hidden {
					if err := w.Content.emit(ctx, tx, t.typ+".updated", t.typ, id); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			w.Log.WarnContext(ctx, "scheduled publishing failed", "store_id", sid, "error", err)
		}
	}
	return nil
}

func PublishJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return PublishArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

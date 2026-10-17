package marketing

// Email campaigns (27 §3): built from blocks, sent to a segment's
// subscribed customers (optionally leaving out recent buyers), now or at a
// time, in batches; results show delivery, opens, clicks, unsubscribes and
// the orders and sales they led to.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

type Campaign struct {
	ID                uuid.UUID     `json:"id"`
	Name              string        `json:"name"`
	Subject           string        `json:"subject"`
	Preheader         string        `json:"preheader"`
	Content           Content       `json:"content"`
	Locale            string        `json:"locale"`
	SegmentID         *uuid.UUID    `json:"segment_id"`
	SegmentName       string        `json:"segment_name,omitempty"`
	ExcludeRecentDays int           `json:"exclude_recent_days"`
	Status            string        `json:"status"`
	ScheduledAt       *time.Time    `json:"scheduled_at"`
	SentAt            *time.Time    `json:"sent_at"`
	Error             string        `json:"error,omitempty"`
	Stats             CampaignStats `json:"stats"`
	CreatedBy         string        `json:"created_by"`
	CreatedAt         time.Time     `json:"created_at"`
	UpdatedAt         time.Time     `json:"updated_at"`
	Version           int           `json:"version"`
}

type CampaignStats struct {
	Recipients   int   `json:"recipients"`
	Sent         int   `json:"sent"`
	Queued       int   `json:"queued"`
	Failed       int   `json:"failed"`
	Suppressed   int   `json:"suppressed"`
	Opened       int   `json:"opened"`
	Clicked      int   `json:"clicked"`
	Unsubscribed int   `json:"unsubscribed"`
	Orders       int   `json:"orders"`
	Sales        int64 `json:"sales"` // minor units, store currency
}

type CampaignInput struct {
	Name              string     `json:"name"`
	Subject           string     `json:"subject"`
	Preheader         string     `json:"preheader"`
	Content           Content    `json:"content"`
	Locale            string     `json:"locale"`
	SegmentID         *uuid.UUID `json:"segment_id"`
	ExcludeRecentDays int        `json:"exclude_recent_days"`
	Version           int        `json:"version"`
}

var (
	errNotEditable = errs.Conflict("campaign_not_editable", "Sent campaigns can't be changed. Duplicate it to send again.")
	errSending     = errs.Conflict("campaign_sending", "This campaign is sending.")
)

const campaignCols = `c.id, c.name, c.subject, c.preheader, c.content, c.locale, c.segment_id, coalesce(g.name, ''), c.exclude_recent_days,
	c.status, c.scheduled_at, c.sent_at, coalesce(c.stats->>'error', ''), c.created_by, c.created_at, c.updated_at, c.version`

const campaignFrom = ` FROM campaigns c LEFT JOIN segments g ON g.store_id = c.store_id AND g.id = c.segment_id`

func scanCampaign(r pgx.CollectableRow) (Campaign, error) {
	var c Campaign
	err := r.Scan(&c.ID, &c.Name, &c.Subject, &c.Preheader, &c.Content, &c.Locale, &c.SegmentID, &c.SegmentName, &c.ExcludeRecentDays,
		&c.Status, &c.ScheduledAt, &c.SentAt, &c.Error, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt, &c.Version)
	if c.Content.Blocks == nil {
		c.Content.Blocks = []Block{}
	}
	return c, err
}

func (in *CampaignInput) validate() error {
	in.Name, in.Subject, in.Preheader = strings.TrimSpace(in.Name), strings.TrimSpace(in.Subject), strings.TrimSpace(in.Preheader)
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 200:
		return fieldErr("name", "invalid", "Enter a name up to 200 characters.")
	case utf8.RuneCountInString(in.Subject) > 200:
		return fieldErr("subject", "too_long", "Keep the subject under 200 characters.")
	case utf8.RuneCountInString(in.Preheader) > 200:
		return fieldErr("preheader", "too_long", "Keep the preview text under 200 characters.")
	case in.ExcludeRecentDays < 0 || in.ExcludeRecentDays > 365:
		return fieldErr("exclude_recent_days", "invalid", "Choose 0 to 365 days.")
	}
	in.Locale = baseLang(in.Locale)
	if !localeRe.MatchString(in.Locale) {
		return fieldErr("locale", "invalid", "Choose a language.")
	}
	return in.Content.Validate("content")
}

func (s *Service) campaignStats(ctx context.Context, tx db.TenantTx, list []Campaign) error {
	if len(list) == 0 {
		return nil
	}
	idx := map[uuid.UUID]int{}
	cids := make([]uuid.UUID, len(list))
	for i, c := range list {
		idx[c.ID], cids[i] = i, c.ID
	}
	rows, err := tx.Query(ctx, `SELECT campaign_id, count(*), count(*) FILTER (WHERE status = 'sent'), count(*) FILTER (WHERE status = 'queued'),
		count(*) FILTER (WHERE status = 'failed'), count(*) FILTER (WHERE status = 'suppressed'), count(opened_at), count(clicked_at),
		count(unsubscribed_at), count(attributed_order_id), coalesce(sum(attributed_total), 0)
		FROM marketing_messages WHERE campaign_id = ANY($1) GROUP BY campaign_id`, cids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var st CampaignStats
		if err := rows.Scan(&id, &st.Recipients, &st.Sent, &st.Queued, &st.Failed, &st.Suppressed, &st.Opened, &st.Clicked, &st.Unsubscribed,
			&st.Orders, &st.Sales); err != nil {
			return err
		}
		list[idx[id]].Stats = st
	}
	return rows.Err()
}

func (s *Service) Campaigns(ctx context.Context, status string) ([]Campaign, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return nil, err
	}
	var out []Campaign
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+campaignCols+campaignFrom+` WHERE ($1 = '' OR c.status = $1) ORDER BY c.created_at DESC LIMIT 250`, status)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, scanCampaign); err != nil {
			return err
		}
		return s.campaignStats(ctx, tx, out)
	})
	if out == nil {
		out = []Campaign{}
	}
	return out, err
}

func (s *Service) campaignIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Campaign, error) {
	q := `SELECT ` + campaignCols + campaignFrom + ` WHERE c.id = $1`
	if lock {
		q += ` FOR UPDATE OF c`
	}
	rows, err := tx.Query(ctx, q, id)
	if err != nil {
		return Campaign{}, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanCampaign)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	list := []Campaign{c}
	err = s.campaignStats(ctx, tx, list)
	return list[0], err
}

func (s *Service) Campaign(ctx context.Context, id uuid.UUID) (Campaign, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return Campaign{}, err
	}
	var c Campaign
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		c, err = s.campaignIn(ctx, tx, id, false)
		return err
	})
	return c, err
}

func (s *Service) CreateCampaign(ctx context.Context, in CampaignInput) (Campaign, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Campaign{}, err
	}
	if in.Locale == "" {
		in.Locale = current(ctx).PrimaryLocale
	}
	if err := in.validate(); err != nil {
		return Campaign{}, err
	}
	var c Campaign
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.checkSegment(ctx, tx, in.SegmentID); err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO campaigns (store_id, id, name, subject, preheader, content, locale, segment_id, exclude_recent_days, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, tx.StoreID(), id, in.Name, in.Subject, in.Preheader, in.Content, in.Locale,
			in.SegmentID, in.ExcludeRecentDays, audit.ActorFrom(ctx).Name); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "campaign.created", ResourceType: "campaign", ResourceID: id.String()}); err != nil {
			return err
		}
		var err error
		c, err = s.campaignIn(ctx, tx, id, false)
		return err
	})
	return c, err
}

func (s *Service) checkSegment(ctx context.Context, tx db.TenantTx, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM segments WHERE id = $1)`, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return fieldErr("segment_id", "invalid", "Choose a segment.")
	}
	return nil
}

func (s *Service) UpdateCampaign(ctx context.Context, id uuid.UUID, in CampaignInput) (Campaign, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Campaign{}, err
	}
	if err := in.validate(); err != nil {
		return Campaign{}, err
	}
	var c Campaign
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.campaignIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrVersionConflict
		}
		if cur.Status != "draft" && cur.Status != "scheduled" {
			return errNotEditable
		}
		if err := s.checkSegment(ctx, tx, in.SegmentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE campaigns SET name = $2, subject = $3, preheader = $4, content = $5, locale = $6, segment_id = $7,
			exclude_recent_days = $8, version = version + 1 WHERE id = $1`, id, in.Name, in.Subject, in.Preheader, in.Content, in.Locale,
			in.SegmentID, in.ExcludeRecentDays); err != nil {
			return err
		}
		c, err = s.campaignIn(ctx, tx, id, false)
		return err
	})
	return c, err
}

func (s *Service) DeleteCampaign(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.campaignIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Status == "sending" {
			return errSending
		}
		if _, err := tx.Exec(ctx, `DELETE FROM campaigns WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "campaign.deleted", ResourceType: "campaign", ResourceID: id.String(),
			Metadata: map[string]any{"name": cur.Name}})
	})
}

func (s *Service) DuplicateCampaign(ctx context.Context, id uuid.UUID) (Campaign, error) {
	cur, err := s.Campaign(ctx, id)
	if err != nil {
		return Campaign{}, err
	}
	name := cur.Name + " (copy)"
	if utf8.RuneCountInString(name) > 200 {
		name = cur.Name
	}
	return s.CreateCampaign(ctx, CampaignInput{Name: name, Subject: cur.Subject, Preheader: cur.Preheader, Content: cur.Content, Locale: cur.Locale,
		SegmentID: cur.SegmentID, ExcludeRecentDays: cur.ExcludeRecentDays})
}

// ScheduleCampaign sends at a time, or now when at is nil.
func (s *Service) ScheduleCampaign(ctx context.Context, id uuid.UUID, at *time.Time, version int) (Campaign, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Campaign{}, err
	}
	now := s.now()
	switch {
	case at == nil:
		at = &now
	case at.Before(now.Add(-time.Minute)):
		return Campaign{}, fieldErr("scheduled_at", "past", "Choose a time in the future.")
	case at.After(now.AddDate(1, 0, 0)):
		return Campaign{}, fieldErr("scheduled_at", "too_far", "Schedule within a year.")
	}
	var c Campaign
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.campaignIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != version {
			return ErrVersionConflict
		}
		if cur.Status != "draft" && cur.Status != "scheduled" {
			return errNotEditable
		}
		if cur.Subject == "" {
			return fieldErr("subject", "required", "Add a subject line before sending.")
		}
		if len(cur.Content.Blocks) == 0 {
			return fieldErr("content", "required", "Add content before sending.")
		}
		n, err := s.audienceCount(ctx, tx, cur.SegmentID, cur.ExcludeRecentDays)
		if err != nil {
			return err
		}
		if n == 0 {
			return fieldErr("segment_id", "empty", "No subscribed customers match this audience.")
		}
		limit, used, err := s.quota(ctx, tx)
		if err != nil {
			return err
		}
		if limit > 0 && used+int64(n) > limit {
			return ErrQuota
		}
		if _, err := tx.Exec(ctx, `UPDATE campaigns SET status = 'scheduled', scheduled_at = $2, stats = stats - 'error', version = version + 1
			WHERE id = $1`, id, at); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "campaign.scheduled", ResourceType: "campaign", ResourceID: id.String(),
			Metadata: map[string]any{"at": at, "audience": n}}); err != nil {
			return err
		}
		c, err = s.campaignIn(ctx, tx, id, false)
		return err
	})
	if err == nil && !at.After(now) {
		// Now: start right away rather than at the next sweep.
		if serr := s.startCampaign(ctx, current(ctx).ID, id); serr != nil {
			s.log.WarnContext(ctx, "campaign start", slog.Any("error", serr))
		}
		c, err = s.Campaign(ctx, id)
	}
	return c, err
}

// CancelCampaign unschedules, or stops a send in progress.
func (s *Service) CancelCampaign(ctx context.Context, id uuid.UUID) (Campaign, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Campaign{}, err
	}
	var c Campaign
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.campaignIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		switch cur.Status {
		case "scheduled":
			_, err = tx.Exec(ctx, `UPDATE campaigns SET status = 'draft', scheduled_at = NULL, version = version + 1 WHERE id = $1`, id)
		case "sending":
			if _, err = tx.Exec(ctx, `UPDATE campaigns SET status = 'cancelled', version = version + 1 WHERE id = $1`, id); err == nil {
				_, err = tx.Exec(ctx, `UPDATE marketing_messages SET status = 'suppressed', error = 'campaign cancelled' WHERE campaign_id = $1 AND status = 'queued'`, id)
			}
		default:
			return errNotEditable
		}
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "campaign.cancelled", ResourceType: "campaign", ResourceID: id.String()}); err != nil {
			return err
		}
		c, err = s.campaignIn(ctx, tx, id, false)
		return err
	})
	return c, err
}

// ---------- audience ----------

// audienceWhere selects subscribed customers with an email, in the
// segment, leaving out recent buyers.
func (s *Service) audienceWhere(ctx context.Context, tx db.TenantTx, segmentID *uuid.UUID, excludeDays int) (string, []any, error) {
	where := `c.deleted_at IS NULL AND c.erased_at IS NULL AND c.merged_into_id IS NULL AND NOT c.is_sample AND c.email IS NOT NULL
		AND c.email_marketing_state = 'subscribed'`
	var args []any
	if segmentID != nil {
		members, err := s.customers.SegmentMemberIDs(ctx, tx, *segmentID)
		if err != nil {
			return "", nil, err
		}
		args = append(args, members)
		where += ` AND c.id = ANY($1)`
	}
	if excludeDays > 0 {
		args = append(args, excludeDays)
		where += ` AND (c.last_order_at IS NULL OR c.last_order_at < now() - make_interval(days => $` + itoa(len(args)) + `))`
	}
	return where, args, nil
}

func (s *Service) audienceCount(ctx context.Context, tx db.TenantTx, segmentID *uuid.UUID, excludeDays int) (int, error) {
	where, args, err := s.audienceWhere(ctx, tx, segmentID, excludeDays)
	if err != nil {
		return 0, err
	}
	var n int
	err = tx.QueryRow(ctx, `SELECT count(*) FROM customers c WHERE `+where, args...).Scan(&n)
	return n, err
}

// Audience is the size of an audience before sending, and the quota.
type Audience struct {
	Count      int   `json:"count"`
	Subscribed int   `json:"subscribed"` // every subscriber
	Limit      int64 `json:"limit"`
	Used       int64 `json:"used"`
}

func (s *Service) AudienceSize(ctx context.Context, segmentID *uuid.UUID, excludeDays int) (Audience, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return Audience{}, err
	}
	var a Audience
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if a.Count, err = s.audienceCount(ctx, tx, segmentID, excludeDays); err != nil {
			return err
		}
		if a.Subscribed, err = s.audienceCount(ctx, tx, nil, 0); err != nil {
			return err
		}
		a.Limit, a.Used, err = s.quota(ctx, tx)
		return err
	})
	return a, err
}

// startCampaign builds the recipient list and queues the first batch.
func (s *Service) startCampaign(ctx context.Context, storeID, id uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	var name string
	var count int
	notifyEmpty := false
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var segmentID *uuid.UUID
		var exclude int
		var locale string
		err := tx.QueryRow(ctx, `SELECT name, segment_id, exclude_recent_days, locale FROM campaigns
			WHERE id = $1 AND status = 'scheduled' AND scheduled_at <= now() FOR UPDATE SKIP LOCKED`, id).Scan(&name, &segmentID, &exclude, &locale)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // started already, or not due
		}
		if err != nil {
			return err
		}
		where, args, err := s.audienceWhere(ctx, tx, segmentID, exclude)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.id, c.email::text FROM customers c WHERE `+where, args...)
		if err != nil {
			return err
		}
		type rcpt struct {
			id    uuid.UUID
			email string
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rcpt, error) {
			var x rcpt
			return x, r.Scan(&x.id, &x.email)
		})
		if err != nil {
			return err
		}
		count = len(list)
		limit, used, err := s.quota(ctx, tx)
		if err != nil {
			return err
		}
		if count == 0 || (limit > 0 && used+int64(count) > limit) {
			reason := "no_recipients"
			if count > 0 {
				reason = "quota"
			}
			_, err := tx.Exec(ctx, `UPDATE campaigns SET status = 'draft', scheduled_at = NULL, stats = stats || jsonb_build_object('error', $2::text),
				version = version + 1 WHERE id = $1`, id, reason)
			notifyEmpty = reason == "quota"
			return err
		}
		for start := 0; start < len(list); start += 5000 {
			chunk := list[start:min(start+5000, len(list))]
			mids, cids, emails, tokens := make([]uuid.UUID, len(chunk)), make([]uuid.UUID, len(chunk)), make([]string, len(chunk)), make([]string, len(chunk))
			for i, r := range chunk {
				mids[i], cids[i], emails[i], tokens[i] = ids.New(), r.id, r.email, crypto.NewToken()
			}
			if _, err := tx.Exec(ctx, `INSERT INTO marketing_messages (store_id, id, campaign_id, customer_id, email, locale, token)
				SELECT $1, m, $2, c, e, $3, t FROM unnest($4::uuid[], $5::uuid[], $6::text[], $7::text[]) AS x(m, c, e, t)
				ON CONFLICT DO NOTHING`, storeID, id, locale, mids, cids, emails, tokens); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE campaigns SET status = 'sending', sent_at = now(), version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		_, err = jobs.InsertForStore(ctx, s.jobs, tx, SendArgs{Store: jobs.Store{ID: storeID}, CampaignID: &id}, nil)
		return err
	})
	if err == nil && notifyEmpty {
		_ = s.notify.NotifyOwner(ctx, storeID, "campaign_quota", map[string]string{"limit": itoa(count), "event": id.String()})
	}
	return err
}

// finishCampaign marks a campaign sent once nothing is queued.
func (s *Service) finishCampaign(ctx context.Context, id uuid.UUID) error {
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var name string
		var sent int
		err := tx.QueryRow(ctx, `UPDATE campaigns c SET status = 'sent', version = version + 1 WHERE id = $1 AND status = 'sending'
			AND NOT EXISTS (SELECT 1 FROM marketing_messages m WHERE m.campaign_id = c.id AND m.status = 'queued')
			RETURNING name, (SELECT count(*) FROM marketing_messages m WHERE m.campaign_id = c.id AND m.status = 'sent')`, id).Scan(&name, &sent)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		vars := map[string]string{"campaign": name, "count": itoa(sent)}
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "campaign_sent", Title: notify.Messages.T(current(ctx).PrimaryLocale,
			"campaign_sent.title", "campaign", name, "count", itoa(sent)), Link: "/marketing/campaigns/" + id.String(), Severity: "success",
			Permission: authz.MarketingView, Vars: vars})
	})
}

// sweepCampaigns starts the campaigns that are due.
func (s *Service) sweepCampaigns(ctx context.Context, pool *pgxpool.Pool) {
	rows, err := pool.Query(ctx, `SELECT store_id, id FROM campaigns WHERE status = 'scheduled' AND scheduled_at <= now() ORDER BY scheduled_at LIMIT 100`)
	if err != nil {
		s.log.WarnContext(ctx, "campaign sweep", slog.Any("error", err))
		return
	}
	type due struct{ store, id uuid.UUID }
	list, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.store, &d.id)
	})
	for _, d := range list {
		if err := s.startCampaign(ctx, d.store, d.id); err != nil {
			s.log.WarnContext(ctx, "campaign start", slog.String("store", d.store.String()), slog.Any("error", err))
		}
	}
	// Sends a worker lost (crash between batches) pick up again.
	rows, err = pool.Query(ctx, `SELECT c.store_id, c.id FROM campaigns c WHERE c.status = 'sending' AND c.sent_at < now() - interval '15 minutes'
		AND NOT EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'marketing.send' AND j.state IN ('available', 'running', 'retryable', 'scheduled')
		  AND j.args->>'campaign_id' = c.id::text)`)
	if err != nil {
		return
	}
	stuck, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.store, &d.id)
	})
	for _, d := range stuck {
		id := d.id
		if _, err := s.jobs.Insert(ctx, SendArgs{Store: jobs.Store{ID: d.store}, CampaignID: &id, Batch: -1}, nil); err != nil {
			s.log.WarnContext(ctx, "campaign resume", slog.Any("error", err))
		}
	}
}

// ---------- test sends and previews ----------

// TestArgs sends a preview of an email to staff (worker has the mailer).
type TestArgs struct {
	jobs.Store
	Subject   string   `json:"subject"`
	Preheader string   `json:"preheader"`
	Content   Content  `json:"content"`
	Locale    string   `json:"locale"`
	To        []string `json:"to"`
}

func (TestArgs) Kind() string { return "marketing.test" }

type TestWorker struct {
	river.WorkerDefaults[TestArgs]
	Marketing *Service
}

func (w *TestWorker) Work(ctx context.Context, j *river.Job[TestArgs]) error {
	s := w.Marketing
	if s.mail == nil {
		return errors.New("marketing: no mailer")
	}
	ctx, err := s.forStore(ctx, j.Args.ID)
	if err != nil {
		return err
	}
	var b brand
	var replyTo string
	if err := s.tdb.WithStore(ctx, j.Args.ID, func(tx db.TenantTx) error {
		var err error
		b, err = s.loadBrand(ctx, tx, j.Args.Content)
		_ = tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, '') FROM store_settings`).Scan(&replyTo)
		return err
	}); err != nil {
		return err
	}
	vars := sampleVars(j.Args.Locale)
	html, text, err := b.render(j.Args.Content, renderOpts{Locale: j.Args.Locale, Subject: j.Args.Subject, Preheader: j.Args.Preheader, Vars: vars,
		Unsubscribe: b.ShopURL + "/"})
	if err != nil {
		return err
	}
	for _, to := range j.Args.To {
		if _, err := s.mail.Send(ctx, mailer.Message{FromName: b.Name, ReplyTo: replyTo, To: to, Subject: "[Test] " + subjectFor(j.Args.Subject, vars, b.Name),
			Text: text, HTML: html}); err != nil && !errors.Is(err, mailer.ErrPermanent) {
			return err
		}
	}
	return nil
}

func sampleVars(locale string) map[string]string {
	if baseLang(locale) == "ar" {
		return map[string]string{"first_name": "نور", "last_name": "أحمد", "discount_code": "WELCOME10"}
	}
	return map[string]string{"first_name": "Noor", "last_name": "Ahmed", "discount_code": "WELCOME10"}
}

// EmailDraft is unsaved email content (previews, test sends).
type EmailDraft struct {
	Subject   string   `json:"subject"`
	Preheader string   `json:"preheader"`
	Content   Content  `json:"content"`
	Locale    string   `json:"locale"`
	To        []string `json:"to,omitempty"`
}

// Preview renders an email as a customer would see it.
func (s *Service) Preview(ctx context.Context, d EmailDraft) (string, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return "", err
	}
	if err := d.Content.Validate("content"); err != nil {
		return "", err
	}
	var html string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := s.loadBrand(ctx, tx, d.Content)
		if err != nil {
			return err
		}
		html, _, err = b.render(d.Content, renderOpts{Locale: d.Locale, Subject: d.Subject, Preheader: d.Preheader, Vars: sampleVars(d.Locale),
			Unsubscribe: "#"})
		return err
	})
	return html, err
}

// SendTest emails a preview to up to 5 addresses (20 tests an hour).
func (s *Service) SendTest(ctx context.Context, d EmailDraft) error {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return err
	}
	if len(d.To) == 0 || len(d.To) > 5 {
		return fieldErr("to", "invalid", "Enter 1 to 5 email addresses.")
	}
	for i, to := range d.To {
		d.To[i] = strings.TrimSpace(to)
		if !emailRe.MatchString(d.To[i]) {
			return fieldErr("to", "invalid", "Enter valid email addresses.")
		}
	}
	if err := d.Content.Validate("content"); err != nil {
		return err
	}
	if s.limiter != nil {
		res, err := s.limiter.Allow(ctx, "mkt_test:"+current(ctx).ID.String(), ratelimit.Limit{Rate: 20.0 / 3600, Burst: 20})
		if err == nil && !res.Allowed {
			return errs.RateLimited("rate_limited", "Too many test emails. Try again later.", time.Hour)
		}
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, TestArgs{Store: jobs.Store{ID: tx.StoreID()}, Subject: d.Subject, Preheader: d.Preheader,
			Content: d.Content, Locale: baseLang(d.Locale), To: d.To}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "marketing.test_email_sent", ResourceType: "store", Metadata: map[string]any{"to": d.To}})
	})
}

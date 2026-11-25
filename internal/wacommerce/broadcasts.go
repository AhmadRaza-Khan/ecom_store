package wacommerce

// WhatsApp broadcasts (specs-v2/58 g): a marketing message to customers who
// agreed to WhatsApp marketing. WhatsApp only lets a business start a
// conversation with an approved template, so each broadcast is its own
// MARKETING template: the merchant writes it, we submit it to Meta, and
// once approved it can be scheduled or sent. An edit after submitting makes
// a new template version. Every broadcast ends "Reply STOP to unsubscribe";
// a STOP reply unsubscribes the customer.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Customers is the audience and consent (customers, 10).
type Customers interface {
	SegmentMemberIDs(ctx context.Context, tx db.TenantTx, id uuid.UUID) ([]uuid.UUID, error)
	UnsubscribeWhatsApp(ctx context.Context, tx db.TenantTx, phone string) (bool, error)
}

// SetCustomers wires the audience (broadcasts).
func (s *Service) SetCustomers(c Customers) { s.customers = c }

// LinkBase gives the fixed base of template buttons (notify).
type LinkBase interface {
	WhatsAppLinkBase(handle string) string
}

var (
	ErrBroadcastsOff     = errs.Conflict("whatsapp_broadcasts_off", "Turn on WhatsApp broadcasts in Store features first.")
	ErrBroadcastNotFound = errs.NotFound("broadcast_not_found", "Broadcast not found.")
	ErrBroadcastLocked   = errs.Conflict("broadcast_locked", "This broadcast was sent (or is sending) and can't be changed. Duplicate it to send again.")
	ErrNotApproved       = errs.Conflict("broadcast_not_approved", "WhatsApp hasn't approved this message yet.")
	ErrNoAudience        = errs.Conflict("no_audience", "No customer in this audience agreed to WhatsApp marketing.")
)

// Broadcast is one WhatsApp marketing message.
type Broadcast struct {
	ID                uuid.UUID      `json:"id"`
	Name              string         `json:"name"`
	Locale            string         `json:"locale"`
	Body              string         `json:"body"`
	ButtonText        string         `json:"button_text"`
	ButtonPath        string         `json:"button_path"`
	SegmentID         *uuid.UUID     `json:"segment_id"`
	ExcludeRecentDays int            `json:"exclude_recent_days"`
	Status            string         `json:"status"` // draft | pending | rejected | approved | scheduled | sending | sent | cancelled
	RejectedReason    string         `json:"rejected_reason,omitempty"`
	ScheduledAt       *time.Time     `json:"scheduled_at"`
	SentAt            *time.Time     `json:"sent_at"`
	Error             string         `json:"error,omitempty"`
	Stats             BroadcastStats `json:"stats"`
	CreatedBy         string         `json:"created_by"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	Version           int            `json:"version"`
	templateVersion   int
	checkedAt         *time.Time
}

type BroadcastStats struct {
	Recipients int    `json:"recipients"`
	Queued     int    `json:"queued"`
	Sent       int    `json:"sent"` // accepted by WhatsApp (delivered and read included)
	Delivered  int    `json:"delivered"`
	Read       int    `json:"read"`
	Failed     int    `json:"failed"`
	Orders     int    `json:"orders"` // by recipients within 5 days of the send
	Sales      string `json:"sales"`
}

type BroadcastInput struct {
	Name              string     `json:"name"`
	Locale            string     `json:"locale"`
	Body              string     `json:"body"`
	ButtonText        string     `json:"button_text"`
	ButtonPath        string     `json:"button_path"`
	SegmentID         *uuid.UUID `json:"segment_id"`
	ExcludeRecentDays int        `json:"exclude_recent_days"`
	Version           int        `json:"version"`
}

const bcCols = `id, name, locale, body, button_text, button_path, segment_id, exclude_recent_days, status, rejected_reason, scheduled_at, sent_at,
	error, created_by, created_at, updated_at, version, template_version, checked_at`

func scanBroadcast(r pgx.Row) (Broadcast, error) {
	var b Broadcast
	err := r.Scan(&b.ID, &b.Name, &b.Locale, &b.Body, &b.ButtonText, &b.ButtonPath, &b.SegmentID, &b.ExcludeRecentDays, &b.Status, &b.RejectedReason,
		&b.ScheduledAt, &b.SentAt, &b.Error, &b.CreatedBy, &b.CreatedAt, &b.UpdatedAt, &b.Version, &b.templateVersion, &b.checkedAt)
	return b, err
}

func loadBroadcast(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Broadcast, error) {
	q := `SELECT ` + bcCols + ` FROM whatsapp_broadcasts WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	b, err := scanBroadcast(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrBroadcastNotFound
	}
	return b, err
}

// templateName is the broadcast's Meta template (lowercase, digits, _).
func (b Broadcast) templateName() string {
	return fmt.Sprintf("sooquna_bc_%s_v%d", strings.ReplaceAll(b.ID.String(), "-", "")[:12], b.templateVersion)
}

var (
	pathRe     = regexp.MustCompile(`^[A-Za-z0-9/_\-.~%]*$`)
	nameVarRe  = regexp.MustCompile(`\{name\}`)
	anyVarRe   = regexp.MustCompile(`\{\{|\}\}`)
	stopWords  = map[string]bool{"STOP": true, "UNSUBSCRIBE": true, "إيقاف": true, "ايقاف": true, "الغاء": true, "إلغاء": true}
	errBodyVar = errs.Invalid("invalid_body", "{name} can't start or end the message (WhatsApp's rule): add words before and after it.",
		errs.FieldError{Field: "body", Code: "variable_position"})
)

func (in *BroadcastInput) validate() error {
	in.Name, in.Body = strings.TrimSpace(in.Name), strings.TrimSpace(in.Body)
	in.ButtonText, in.ButtonPath = strings.TrimSpace(in.ButtonText), strings.TrimLeft(strings.TrimSpace(in.ButtonPath), "/")
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 200:
		return fieldErr("name", "invalid", "Enter a name up to 200 characters.")
	case utf8.RuneCountInString(in.Body) > 900:
		return fieldErr("body", "too_long", "Keep the message under 900 characters.")
	case anyVarRe.MatchString(in.Body):
		return fieldErr("body", "invalid", "Use {name} for the customer's first name; other {{…}} placeholders aren't allowed.")
	case in.Body != "" && (strings.HasPrefix(in.Body, "{name}") || strings.HasSuffix(in.Body, "{name}")):
		return errBodyVar
	case len(nameVarRe.FindAllString(in.Body, -1)) > 1:
		return fieldErr("body", "invalid", "Use {name} once.")
	case utf8.RuneCountInString(in.ButtonText) > 25:
		return fieldErr("button_text", "too_long", "Keep the button under 25 characters.")
	case in.ButtonText == "" && in.ButtonPath != "":
		return fieldErr("button_text", "required", "Name the button.")
	case !pathRe.MatchString(in.ButtonPath) || strings.Contains(in.ButtonPath, "//"):
		return fieldErr("button_path", "invalid", "Enter a page of your store, e.g. collections/eid.")
	case in.ExcludeRecentDays < 0 || in.ExcludeRecentDays > 365:
		return fieldErr("exclude_recent_days", "invalid", "Choose 0 to 365 days.")
	}
	if !i18n.Known(in.Locale) {
		return fieldErr("locale", "invalid", "Choose a language.")
	}
	return nil
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+field, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func (s *Service) broadcastsOn(ctx context.Context, tx db.TenantTx) error {
	if s.feat == nil {
		return nil
	}
	set, err := s.feat.Enabled(ctx, tx)
	if err != nil {
		return err
	}
	if !set.On(features.WhatsAppBroadcasts) {
		return ErrBroadcastsOff
	}
	return nil
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// ---------- reading ----------

// Broadcasts lists the store's broadcasts, newest first.
func (s *Service) Broadcasts(ctx context.Context) ([]Broadcast, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return nil, err
	}
	out := []Broadcast{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+bcCols+` FROM whatsapp_broadcasts ORDER BY created_at DESC LIMIT 200`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Broadcast, error) { return scanBroadcast(r) })
		if err != nil {
			return err
		}
		return s.stats(ctx, tx, out)
	})
	return out, err
}

// Broadcast returns one, checking its approval with Meta while pending.
func (s *Service) Broadcast(ctx context.Context, id uuid.UUID) (Broadcast, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return Broadcast{}, err
	}
	var b Broadcast
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		b, err = loadBroadcast(ctx, tx, id, false)
		return err
	}); err != nil {
		return b, err
	}
	if b.Status == "pending" && (b.checkedAt == nil || time.Since(*b.checkedAt) > 30*time.Second) {
		if err := s.checkApproval(ctx, current(ctx).ID, id); err != nil {
			s.log.WarnContext(ctx, "broadcast approval check", "error", err)
		}
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if b, err = loadBroadcast(ctx, tx, id, false); err != nil {
			return err
		}
		list := []Broadcast{b}
		err = s.stats(ctx, tx, list)
		b = list[0]
		return err
	})
	return b, err
}

func (s *Service) stats(ctx context.Context, tx db.TenantTx, list []Broadcast) error {
	idx := map[uuid.UUID]int{}
	bids := make([]uuid.UUID, 0, len(list))
	for i, b := range list {
		idx[b.ID] = i
		bids = append(bids, b.ID)
		list[i].Stats.Sales = decimal(0, current(ctx).Currency)
	}
	if len(bids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT broadcast_id, count(*), count(*) FILTER (WHERE status = 'queued'),
		count(*) FILTER (WHERE status IN ('sent', 'delivered', 'read')), count(*) FILTER (WHERE status IN ('delivered', 'read')),
		count(*) FILTER (WHERE status = 'read'), count(*) FILTER (WHERE status = 'failed')
		FROM whatsapp_broadcast_messages WHERE broadcast_id = ANY($1) GROUP BY broadcast_id`, bids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var st BroadcastStats
		if err := rows.Scan(&id, &st.Recipients, &st.Queued, &st.Sent, &st.Delivered, &st.Read, &st.Failed); err != nil {
			rows.Close()
			return err
		}
		st.Sales = list[idx[id]].Stats.Sales
		list[idx[id]].Stats = st
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Orders by recipients within 5 days of the send.
	rows, err = tx.Query(ctx, `SELECT b.id, count(o.id), coalesce(sum(o.total), 0) FROM whatsapp_broadcasts b
		JOIN whatsapp_broadcast_messages m ON m.store_id = b.store_id AND m.broadcast_id = b.id AND m.status IN ('sent', 'delivered', 'read')
		JOIN orders o ON o.store_id = m.store_id AND o.customer_id = m.customer_id AND o.cancelled_at IS NULL
		  AND o.created_at >= m.sent_at AND o.created_at < m.sent_at + interval '5 days'
		WHERE b.id = ANY($1) GROUP BY b.id`, bids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var n int
		var total int64
		if err := rows.Scan(&id, &n, &total); err != nil {
			return err
		}
		list[idx[id]].Stats.Orders, list[idx[id]].Stats.Sales = n, decimal(total, current(ctx).Currency)
	}
	return rows.Err()
}

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return fmt.Sprint(amount)
	}
	return m.Decimal()
}

// ---------- audience ----------

func (s *Service) audienceWhere(ctx context.Context, tx db.TenantTx, segmentID *uuid.UUID, excludeDays int) (string, []any, error) {
	where := `c.deleted_at IS NULL AND c.erased_at IS NULL AND c.merged_into_id IS NULL AND NOT c.is_sample AND c.phone IS NOT NULL
		AND c.whatsapp_marketing_state = 'subscribed'`
	var args []any
	if segmentID != nil {
		if s.customers == nil {
			return "", nil, errors.New("wacommerce: customers not wired")
		}
		members, err := s.customers.SegmentMemberIDs(ctx, tx, *segmentID)
		if err != nil {
			return "", nil, err
		}
		args = append(args, members)
		where += ` AND c.id = ANY($1)`
	}
	if excludeDays > 0 {
		args = append(args, excludeDays)
		where += fmt.Sprintf(` AND (c.last_order_at IS NULL OR c.last_order_at < now() - make_interval(days => $%d))`, len(args))
	}
	return where, args, nil
}

// Audience is how many customers a broadcast would reach.
type Audience struct {
	Count      int `json:"count"`
	Subscribed int `json:"subscribed"` // everyone who agreed to WhatsApp marketing
}

func (s *Service) AudienceSize(ctx context.Context, segmentID *uuid.UUID, excludeDays int) (Audience, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return Audience{}, err
	}
	var a Audience
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for _, x := range []struct {
			seg  *uuid.UUID
			days int
			into *int
		}{{segmentID, excludeDays, &a.Count}, {nil, 0, &a.Subscribed}} {
			where, args, err := s.audienceWhere(ctx, tx, x.seg, x.days)
			if err != nil {
				return err
			}
			// nosemgrep: sql-string-concat -- audienceWhere: fixed conditions, $n values
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM customers c WHERE `+where, args...).Scan(x.into); err != nil {
				return err
			}
		}
		return nil
	})
	return a, err
}

// ---------- editing ----------

func (s *Service) CreateBroadcast(ctx context.Context, in BroadcastInput) (Broadcast, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Broadcast{}, err
	}
	if err := in.validate(); err != nil {
		return Broadcast{}, err
	}
	var out Broadcast
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.broadcastsOn(ctx, tx); err != nil {
			return err
		}
		id := ids.New()
		var err error
		out, err = scanBroadcast(tx.QueryRow(ctx, `INSERT INTO whatsapp_broadcasts (store_id, id, name, locale, body, button_text, button_path, segment_id,
			exclude_recent_days, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+bcCols,
			tx.StoreID(), id, in.Name, in.Locale, in.Body, in.ButtonText, in.ButtonPath, in.SegmentID, in.ExcludeRecentDays, audit.ActorFrom(ctx).Name))
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_broadcast.created", ResourceType: "whatsapp_broadcast", ResourceID: id.String()})
	})
	return out, err
}

// UpdateBroadcast changes a broadcast not yet sending. A submitted message
// that changes goes back to draft (it needs approving again).
func (s *Service) UpdateBroadcast(ctx context.Context, id uuid.UUID, in BroadcastInput) (Broadcast, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Broadcast{}, err
	}
	if err := in.validate(); err != nil {
		return Broadcast{}, err
	}
	var out Broadcast
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := loadBroadcast(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if b.Version != in.Version {
			return errs.Conflict("stale_broadcast", "Someone else changed this broadcast. Reload and try again.")
		}
		switch b.Status {
		case "scheduled", "sending", "sent", "cancelled":
			return ErrBroadcastLocked
		}
		status := b.Status
		if in.Body != b.Body || in.Locale != b.Locale || in.ButtonText != b.ButtonText || in.ButtonPath != b.ButtonPath {
			status = "draft" // the approved template no longer matches
		}
		out, err = scanBroadcast(tx.QueryRow(ctx, `UPDATE whatsapp_broadcasts SET name = $2, locale = $3, body = $4, button_text = $5, button_path = $6,
			segment_id = $7, exclude_recent_days = $8, status = $9, rejected_reason = CASE WHEN $9 = 'draft' THEN '' ELSE rejected_reason END,
			version = version + 1 WHERE id = $1 RETURNING `+bcCols,
			id, in.Name, in.Locale, in.Body, in.ButtonText, in.ButtonPath, in.SegmentID, in.ExcludeRecentDays, status))
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_broadcast.updated", ResourceType: "whatsapp_broadcast", ResourceID: id.String()})
	})
	return out, err
}

func (s *Service) DeleteBroadcast(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := loadBroadcast(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if b.Status == "sending" || b.Status == "sent" {
			return ErrBroadcastLocked
		}
		if _, err := tx.Exec(ctx, `DELETE FROM whatsapp_broadcasts WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_broadcast.deleted", ResourceType: "whatsapp_broadcast", ResourceID: id.String()})
	})
}

// ---------- approval ----------

var footers = map[string]string{"en": "Reply STOP to unsubscribe.", "ar": "أرسل STOP لإلغاء الاشتراك."}

// SubmitBroadcast sends the message to Meta for approval (a new template
// version each time).
func (s *Service) SubmitBroadcast(ctx context.Context, id uuid.UUID) (Broadcast, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Broadcast{}, err
	}
	storeID := current(ctx).ID
	var b Broadcast
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.broadcastsOn(ctx, tx); err != nil {
			return err
		}
		if ok, _, err := s.wa.WhatsAppReady(ctx, tx); err != nil {
			return err
		} else if !ok {
			return ErrNotReady
		}
		var err error
		if b, err = loadBroadcast(ctx, tx, id, true); err != nil {
			return err
		}
		if b.Status != "draft" && b.Status != "rejected" {
			return errs.Conflict("broadcast_submitted", "This message was submitted already.")
		}
		if b.Body == "" {
			return fieldErr("body", "required", "Write the message first.")
		}
		_, err = tx.Exec(ctx, `UPDATE whatsapp_broadcasts SET template_version = template_version + 1 WHERE id = $1`, id)
		b.templateVersion++
		return err
	})
	if err != nil {
		return b, err
	}
	body, example := b.Body, []string{}
	if strings.Contains(body, "{name}") {
		body, example = strings.Replace(body, "{name}", "{{1}}", 1), []string{"Noor"}
	}
	bodyComp := map[string]any{"type": "BODY", "text": body}
	if len(example) > 0 {
		bodyComp["example"] = map[string]any{"body_text": [][]string{example}}
	}
	comps := []map[string]any{bodyComp, {"type": "FOOTER", "text": footers[b.Locale]}}
	if footers[b.Locale] == "" {
		comps[1]["text"] = footers["en"]
	}
	if b.ButtonText != "" {
		comps = append(comps, map[string]any{"type": "BUTTONS", "buttons": []map[string]any{{"type": "URL", "text": b.ButtonText, "url": s.buttonURL(ctx, b)}}})
	}
	var res struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	gerr := s.wa.WhatsAppGraph(ctx, storeID, http.MethodPost, "/{waba}/message_templates",
		map[string]any{"name": b.templateName(), "language": b.Locale, "category": "MARKETING", "components": comps}, &res)
	status, reason := "pending", ""
	switch {
	case gerr == nil && strings.EqualFold(res.Status, "APPROVED"):
		status = "approved"
	case gerr == nil && strings.EqualFold(res.Status, "REJECTED"):
		status, reason = "rejected", "WhatsApp rejected the message."
	case gerr != nil && errors.Is(gerr, notify.ErrWhatsAppPermanent):
		status, reason = "rejected", clip(lastLine(gerr), 500)
	case gerr != nil:
		return b, errs.Unavailable("meta_unavailable", "Meta didn't answer. Try again in a minute.", gerr)
	}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		b, err = scanBroadcast(tx.QueryRow(ctx, `UPDATE whatsapp_broadcasts SET status = $2, rejected_reason = $3, checked_at = now(), version = version + 1
			WHERE id = $1 RETURNING `+bcCols, id, status, reason))
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_broadcast.submitted", ResourceType: "whatsapp_broadcast", ResourceID: id.String(),
			Metadata: map[string]any{"template": b.templateName(), "status": status}})
	})
	return b, err
}

func (s *Service) buttonURL(ctx context.Context, b Broadcast) string {
	base := ""
	if lb, ok := s.wa.(LinkBase); ok {
		base = lb.WhatsAppLinkBase(current(ctx).Handle)
	}
	sep := "?"
	if strings.Contains(b.ButtonPath, "?") {
		sep = "&"
	}
	q := url.Values{"utm_source": {"whatsapp"}, "utm_medium": {"broadcast"}, "utm_campaign": {slug(b.Name)}}
	return base + b.ButtonPath + sep + q.Encode()
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	out := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if out == "" {
		out = "broadcast"
	}
	return clip(out, 60)
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// checkApproval asks Meta about a pending broadcast's template.
func (s *Service) checkApproval(ctx context.Context, storeID, id uuid.UUID) error {
	var b Broadcast
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		b, err = loadBroadcast(ctx, tx, id, false)
		return err
	}); err != nil || b.Status != "pending" {
		return err
	}
	var res struct {
		Data []struct {
			Name     string `json:"name"`
			Language string `json:"language"`
			Status   string `json:"status"`
			Reason   string `json:"rejected_reason"`
		} `json:"data"`
	}
	q := url.Values{"name": {b.templateName()}, "fields": {"name,language,status,rejected_reason"}}
	if err := s.wa.WhatsAppGraph(ctx, storeID, http.MethodGet, "/{waba}/message_templates?"+q.Encode(), nil, &res); err != nil {
		return err
	}
	status, reason := "pending", ""
	for _, t := range res.Data {
		if t.Name != b.templateName() || t.Language != b.Locale {
			continue
		}
		switch strings.ToUpper(t.Status) {
		case "APPROVED":
			status = "approved"
		case "REJECTED", "PAUSED", "DISABLED":
			status, reason = "rejected", strings.ToLower(strings.ReplaceAll(cmpOr(t.Reason, t.Status), "_", " "))
		}
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		t, err := tx.Exec(ctx, `UPDATE whatsapp_broadcasts SET status = $2, rejected_reason = $3, checked_at = now(),
			version = version + CASE WHEN $2 = 'pending' THEN 0 ELSE 1 END WHERE id = $1 AND status = 'pending'`, id, status, clip(reason, 500))
		if err != nil || t.RowsAffected() == 0 || status == "pending" {
			return err
		}
		title, sev := "WhatsApp approved the broadcast "+b.Name, "success"
		if status == "rejected" {
			title, sev = "WhatsApp rejected the broadcast "+b.Name, "warning"
		}
		return s.wa.Notify(ctx, tx, notify.AdminNotification{Type: "broadcast_" + status, Permission: authz.MarketingView, Severity: sev,
			Title: title, Link: "/marketing/whatsapp/" + id.String(), Vars: map[string]string{"name": b.Name}})
	})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---------- sending ----------

// ScheduleBroadcast sends an approved broadcast at a time (nil: now).
func (s *Service) ScheduleBroadcast(ctx context.Context, id uuid.UUID, at *time.Time, version int) (Broadcast, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Broadcast{}, err
	}
	when := time.Now()
	if at != nil {
		if at.Before(time.Now().Add(-time.Minute)) || at.After(time.Now().AddDate(0, 3, 0)) {
			return Broadcast{}, fieldErr("scheduled_at", "invalid", "Choose a time in the next 3 months.")
		}
		when = *at
	}
	var out Broadcast
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.broadcastsOn(ctx, tx); err != nil {
			return err
		}
		b, err := loadBroadcast(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if b.Version != version {
			return errs.Conflict("stale_broadcast", "Someone else changed this broadcast. Reload and try again.")
		}
		if b.Status != "approved" && b.Status != "scheduled" {
			return ErrNotApproved
		}
		where, args, err := s.audienceWhere(ctx, tx, b.SegmentID, b.ExcludeRecentDays)
		if err != nil {
			return err
		}
		var n int
		// nosemgrep: sql-string-concat -- audienceWhere: fixed conditions, $n values
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM customers c WHERE `+where, args...).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNoAudience
		}
		out, err = scanBroadcast(tx.QueryRow(ctx, `UPDATE whatsapp_broadcasts SET status = 'scheduled', scheduled_at = $2, error = '', version = version + 1
			WHERE id = $1 RETURNING `+bcCols, id, when))
		if err != nil {
			return err
		}
		if at == nil { // now: don't wait for the sweep
			if _, err := jobs.InsertForStore(ctx, s.jobs, tx, BroadcastStartArgs{Store: jobs.Store{ID: tx.StoreID()}, BroadcastID: id}, nil); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_broadcast.scheduled", ResourceType: "whatsapp_broadcast", ResourceID: id.String(),
			Metadata: map[string]any{"at": when, "audience": n}})
	})
	return out, err
}

// CancelBroadcast un-schedules a broadcast (it stays approved).
func (s *Service) CancelBroadcast(ctx context.Context, id uuid.UUID) (Broadcast, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Broadcast{}, err
	}
	var out Broadcast
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := loadBroadcast(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if b.Status != "scheduled" {
			return errs.Conflict("broadcast_not_scheduled", "This broadcast isn't scheduled.")
		}
		if out, err = scanBroadcast(tx.QueryRow(ctx, `UPDATE whatsapp_broadcasts SET status = 'approved', scheduled_at = NULL, version = version + 1
			WHERE id = $1 RETURNING `+bcCols, id)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_broadcast.cancelled", ResourceType: "whatsapp_broadcast", ResourceID: id.String()})
	})
	return out, err
}

// BroadcastStartArgs builds the recipient list of a due broadcast.
type BroadcastStartArgs struct {
	jobs.Store
	BroadcastID uuid.UUID `json:"broadcast_id"`
}

func (BroadcastStartArgs) Kind() string { return "wacommerce.broadcast_start" }

type BroadcastStartWorker struct {
	river.WorkerDefaults[BroadcastStartArgs]
	WACommerce *Service
}

func (w *BroadcastStartWorker) Work(ctx context.Context, j *river.Job[BroadcastStartArgs]) error {
	return w.WACommerce.startBroadcast(ctx, j.Args.ID, j.Args.BroadcastID)
}

func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

func (s *Service) startBroadcast(ctx context.Context, storeID, id uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var b Broadcast
		b, err := scanBroadcast(tx.QueryRow(ctx, `SELECT `+bcCols+` FROM whatsapp_broadcasts
			WHERE id = $1 AND status = 'scheduled' AND scheduled_at <= now() FOR UPDATE SKIP LOCKED`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // started already, cancelled, or not due
		}
		if err != nil {
			return err
		}
		where, args, err := s.audienceWhere(ctx, tx, b.SegmentID, b.ExcludeRecentDays)
		if err != nil {
			return err
		}
		args = append(args, tx.StoreID(), id)
		n := len(args)
		// nosemgrep: sql-string-concat -- audienceWhere: fixed conditions; $n placeholder numbers
		t, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO whatsapp_broadcast_messages (store_id, id, broadcast_id, customer_id, phone, first_name)
			SELECT $%d, gen_random_uuid(), $%d, c.id, c.phone, c.first_name FROM customers c WHERE %s ON CONFLICT DO NOTHING`, n-1, n, where), args...)
		if err != nil {
			return err
		}
		if t.RowsAffected() == 0 {
			_, err := tx.Exec(ctx, `UPDATE whatsapp_broadcasts SET status = 'approved', scheduled_at = NULL, error = 'no_recipients', version = version + 1
				WHERE id = $1`, id)
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE whatsapp_broadcasts SET status = 'sending', sent_at = now(), version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		_, err = jobs.InsertForStore(ctx, s.jobs, tx, BroadcastSendArgs{Store: jobs.Store{ID: storeID}, BroadcastID: id}, nil)
		return err
	})
}

// BroadcastSendArgs sends the next batch of a broadcast.
type BroadcastSendArgs struct {
	jobs.Store
	BroadcastID uuid.UUID `json:"broadcast_id"`
	Batch       int       `json:"batch"`
}

func (BroadcastSendArgs) Kind() string { return "wacommerce.broadcast_send" }
func (BroadcastSendArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type BroadcastSendWorker struct {
	river.WorkerDefaults[BroadcastSendArgs]
	WACommerce *Service
}

func (w *BroadcastSendWorker) Work(ctx context.Context, j *river.Job[BroadcastSendArgs]) error {
	return w.WACommerce.sendBatch(ctx, j.Args)
}

const sendBatchSize = 100

func (s *Service) sendBatch(ctx context.Context, a BroadcastSendArgs) error {
	ctx, err := s.forStore(ctx, a.ID)
	if err != nil {
		return err
	}
	type rcpt struct {
		id          uuid.UUID
		phone, name string
	}
	var b Broadcast
	var list []rcpt
	if err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		var err error
		if b, err = loadBroadcast(ctx, tx, a.BroadcastID, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, phone, first_name FROM whatsapp_broadcast_messages WHERE broadcast_id = $1 AND status = 'queued'
			ORDER BY created_at, id LIMIT $2`, a.BroadcastID, sendBatchSize)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (rcpt, error) {
			var x rcpt
			return x, r.Scan(&x.id, &x.phone, &x.name)
		})
		return err
	}); err != nil {
		return err
	}
	if b.Status != "sending" {
		return nil
	}
	hasVar := strings.Contains(b.Body, "{name}")
	for _, r := range list {
		comps := []map[string]any{}
		if hasVar {
			name := strings.TrimSpace(r.name)
			if name == "" {
				name = map[string]string{"en": "there", "ar": "عميلنا"}[b.Locale]
				name = cmpOr(name, "there")
			}
			comps = append(comps, map[string]any{"type": "body", "parameters": []map[string]string{{"type": "text", "text": name}}})
		}
		msg := map[string]any{"messaging_product": "whatsapp", "to": strings.TrimPrefix(r.phone, "+"), "type": "template",
			"template": map[string]any{"name": b.templateName(), "language": map[string]string{"code": b.Locale}, "components": comps}}
		var res struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
		}
		gerr := s.wa.WhatsAppGraph(ctx, a.ID, http.MethodPost, "/{phone}/messages", msg, &res)
		if gerr != nil && !errors.Is(gerr, notify.ErrWhatsAppPermanent) {
			return gerr // Meta busy or unreachable: the job retries; sent ones aren't queued anymore
		}
		if err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
			if gerr != nil {
				_, err := tx.Exec(ctx, `UPDATE whatsapp_broadcast_messages SET status = 'failed', error = $2 WHERE id = $1`, r.id, clip(lastLine(gerr), 500))
				return err
			}
			pid := ""
			if len(res.Messages) > 0 {
				pid = res.Messages[0].ID
			}
			_, err := tx.Exec(ctx, `UPDATE whatsapp_broadcast_messages SET status = 'sent', provider_id = nullif($2, ''), sent_at = now() WHERE id = $1`, r.id, pid)
			return err
		}); err != nil {
			return err
		}
	}
	return s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		if len(list) == sendBatchSize {
			_, err := jobs.InsertForStore(ctx, s.jobs, tx, BroadcastSendArgs{Store: a.Store, BroadcastID: a.BroadcastID, Batch: a.Batch + 1}, nil)
			return err
		}
		var sent int
		err := tx.QueryRow(ctx, `UPDATE whatsapp_broadcasts b SET status = 'sent', version = version + 1 WHERE id = $1 AND status = 'sending'
			AND NOT EXISTS (SELECT 1 FROM whatsapp_broadcast_messages m WHERE m.broadcast_id = b.id AND m.status = 'queued')
			RETURNING (SELECT count(*) FROM whatsapp_broadcast_messages m WHERE m.broadcast_id = b.id AND m.status <> 'failed')`, a.BroadcastID).Scan(&sent)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.wa.Notify(ctx, tx, notify.AdminNotification{Type: "broadcast_sent", Permission: authz.MarketingView, Severity: "success",
			Title: fmt.Sprintf("WhatsApp broadcast %s sent to %d customers", b.Name, sent), Link: "/marketing/whatsapp/" + b.ID.String(),
			Vars: map[string]string{"name": b.Name, "count": fmt.Sprint(sent)}})
	})
}

// ---------- the hourly/minutely sweep ----------

// BroadcastSweepArgs starts due broadcasts and checks pending approvals.
type BroadcastSweepArgs struct{}

func (BroadcastSweepArgs) Kind() string { return "wacommerce.broadcast_sweep" }

func BroadcastSweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return BroadcastSweepArgs{}, nil }, nil)
}

type BroadcastSweepWorker struct {
	river.WorkerDefaults[BroadcastSweepArgs]
	Pool       *pgxpool.Pool // platform role: across stores
	WACommerce *Service
}

func (w *BroadcastSweepWorker) Work(ctx context.Context, _ *river.Job[BroadcastSweepArgs]) error {
	s := w.WACommerce
	type ref struct{ store, id uuid.UUID }
	collect := func(sql string) ([]ref, error) {
		rows, err := w.Pool.Query(ctx, sql)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ref, error) {
			var x ref
			return x, r.Scan(&x.store, &x.id)
		})
	}
	due, err := collect(`SELECT store_id, id FROM whatsapp_broadcasts WHERE status = 'scheduled' AND scheduled_at <= now() ORDER BY scheduled_at LIMIT 100`)
	if err != nil {
		return err
	}
	for _, d := range due {
		if err := s.startBroadcast(ctx, d.store, d.id); err != nil {
			s.log.WarnContext(ctx, "broadcast start", "store_id", d.store, "error", err)
		}
	}
	pending, err := collect(`SELECT store_id, id FROM whatsapp_broadcasts WHERE status = 'pending'
		AND (checked_at IS NULL OR checked_at < now() - interval '10 minutes') ORDER BY checked_at NULLS FIRST LIMIT 100`)
	if err != nil {
		return err
	}
	for _, p := range pending {
		pctx, err := s.forStore(ctx, p.store)
		if err == nil {
			err = s.checkApproval(pctx, p.store, p.id)
		}
		if err != nil {
			s.log.WarnContext(ctx, "broadcast approval check", "store_id", p.store, "error", err)
		}
	}
	// Sends a worker lost (a crash between batches) go on.
	stuck, err := collect(`SELECT b.store_id, b.id FROM whatsapp_broadcasts b WHERE b.status = 'sending' AND b.sent_at < now() - interval '15 minutes'
		AND NOT EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'wacommerce.broadcast_send' AND j.state IN ('available', 'running', 'retryable', 'scheduled')
		  AND j.args->>'broadcast_id' = b.id::text)`)
	if err != nil {
		return err
	}
	for _, x := range stuck {
		if _, err := s.jobs.Insert(ctx, BroadcastSendArgs{Store: jobs.Store{ID: x.store}, BroadcastID: x.id, Batch: -1}, nil); err != nil {
			s.log.WarnContext(ctx, "broadcast resume", "error", err)
		}
	}
	return nil
}

// ---------- webhook: delivery updates and STOP ----------

// broadcastStatuses applies delivery updates to broadcast messages.
func broadcastStatuses(ctx context.Context, tx db.TenantTx, st []notify.WAStatus) error {
	for _, x := range st {
		rank := map[string]int{"sent": 1, "delivered": 2, "read": 3, "failed": 4}[x.Status]
		if rank == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE whatsapp_broadcast_messages SET status = $2, error = CASE WHEN $2 = 'failed' THEN $3 ELSE error END
			WHERE provider_id = $1 AND (CASE status WHEN 'queued' THEN 0 WHEN 'sent' THEN 1 WHEN 'delivered' THEN 2 WHEN 'read' THEN 3 ELSE 4 END) < $4`,
			x.ProviderID, x.Status, clip(x.Error, 500), rank); err != nil {
			return err
		}
	}
	return nil
}

var stopReplies = map[string]string{
	"en": "You're unsubscribed and won't get offers from us on WhatsApp. You'll still get messages about your orders.",
	"ar": "تم إلغاء اشتراكك ولن تصلك عروضنا عبر واتساب. ستظل تصلك رسائل طلباتك.",
}

// stopRequest reports whether an inbound message asks to unsubscribe.
func stopRequest(m notify.WAInbound) bool {
	return m.Type == "text" && stopWords[strings.ToUpper(strings.TrimSpace(strings.Trim(m.Text, ".!")))]
}

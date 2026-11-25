// Package inbox is the shared WhatsApp inbox (specs-v2/58 §2d): what
// customers send to the store's WhatsApp number becomes a conversation that
// staff answer from the admin, with the customer's orders beside it.
//
// The WhatsApp connection itself (credentials, Graph API, the webhook) lives
// in notify; it hands inbound messages and delivery updates to this package
// (HandleWhatsApp) and sends what staff write (SendWhatsApp).
//
// Rules WhatsApp sets: a business may write freely for 24 hours after the
// customer's last message; outside that window only an approved template
// goes out. The API refuses free text outside the window.
package inbox

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Session is how long after the customer's last message free text may go out.
const Session = 24 * time.Hour

var (
	ErrNotFound    = errs.NotFound("conversation_not_found", "This conversation doesn't exist.")
	ErrStale       = errs.Conflict("stale_conversation", "Someone else changed this conversation. Reload and try again.")
	ErrOff         = errs.Conflict("inbox_off", "Turn on the WhatsApp inbox in Store features first.")
	ErrNotReady    = errs.Conflict("whatsapp_not_connected", "Connect your WhatsApp Business number first.")
	ErrWindow      = errs.Conflict("session_closed", "The customer last wrote more than 24 hours ago. WhatsApp only allows an approved template now: send the follow-up message.")
	ErrNoFollowUp  = errs.Conflict("followup_not_approved", "The follow-up template isn't approved by WhatsApp yet. Submit the templates in Settings › Notifications › WhatsApp.")
	ErrEmpty       = errs.Invalid("empty_message", "Write a message first.")
	ErrBadClientID = errs.Invalid("invalid_client_id", "client_id must be 8 to 64 characters.")
)

// Features reads the store's switches (module 39).
type Features interface {
	Enabled(ctx context.Context, tx db.TenantTx) (features.Set, error)
}

// Sender is notify's WhatsApp connection.
type Sender interface {
	WhatsAppReady(ctx context.Context, tx db.TenantTx) (bool, string, error)
	SendWhatsApp(ctx context.Context, storeID uuid.UUID, to string, msg map[string]any) (string, error)
	FollowUpTemplate(ctx context.Context, tx db.TenantTx, locale, customerName string) (name, lang string, params []string, ok bool, err error)
	Push(ctx context.Context, tx db.TenantTx, m notify.PushMessage) error
}

// Staff names the store's members (authz).
type Staff interface {
	NamedMembersWith(ctx context.Context, p authz.Permission) ([]authz.Member, error)
}

// Stores looks a store up (the webhook has no store context).
type Stores interface {
	ByID(ctx context.Context, id uuid.UUID) (tenancy.StoreContext, error)
}

type Service struct {
	stores Stores
	tdb    *db.TenantDB
	rc     redis.Cmdable
	jobs   *jobs.Client
	feat   Features
	send   Sender
	staff  Staff
	log    *slog.Logger
	now    func() time.Time
	events *outbox.Emitter // whatsapp_messages/* app webhooks (30)
}

// SetEvents wires app webhooks for messages (whatsapp_messages/create, /update).
func (s *Service) SetEvents(e outbox.Emitter) { s.events = &e }

// emitMessage tells apps about a message (no phone number: apps with
// read_customers get the customer id; the raw WhatsApp body stays here).
func (s *Service) emitMessage(ctx context.Context, tx db.TenantTx, typ string, m Message) error {
	if s.events == nil || m.Direction == "note" {
		return nil
	}
	var customerID *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT customer_id FROM conversations WHERE id = $1`, m.ConversationID).Scan(&customerID); err != nil {
		return err
	}
	return s.events.Emit(ctx, tx, typ, outbox.Resource{Type: "whatsapp_message", ID: m.ID.String()}, map[string]any{
		"id": m.ID, "conversation_id": m.ConversationID, "customer_id": customerID, "direction": m.Direction, "type": m.Type,
		"text": m.Text, "status": m.Status, "error": m.Error, "created_at": m.CreatedAt})
}

func NewService(tdb *db.TenantDB, rc redis.Cmdable, jc *jobs.Client, feat Features, send Sender, staff Staff, log *slog.Logger) *Service {
	return &Service{tdb: tdb, rc: rc, jobs: jc, feat: feat, send: send, staff: staff, log: log, now: time.Now}
}

// SetStores wires the store directory (time zone for business hours).
func (s *Service) SetStores(st Stores) { s.stores = st }

// SetClock replaces the clock (tests: the 24-hour window).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// on reports whether the inbox is switched on for the store.
func (s *Service) on(ctx context.Context, tx db.TenantTx) (bool, error) {
	if s.feat == nil {
		return true, nil
	}
	set, err := s.feat.Enabled(ctx, tx)
	if err != nil {
		return false, err
	}
	return set.On(features.WhatsAppInbox), nil
}

// publish sends a realtime event to open admin sessions (best effort).
func (s *Service) publish(ctx context.Context, storeID uuid.UUID, typ string, data any) {
	if s.rc == nil {
		return
	}
	if err := events.Publish(ctx, s.rc, storeID, typ, data); err != nil {
		s.log.WarnContext(ctx, "inbox event", slog.String("type", typ), slog.Any("error", err))
	}
}

// ---------- views ----------

type Conversation struct {
	ID               uuid.UUID  `json:"id"`
	Channel          string     `json:"channel"`
	ContactPhone     string     `json:"contact_phone"`
	ContactName      string     `json:"contact_name"`
	CustomerID       *uuid.UUID `json:"customer_id"`
	CustomerName     string     `json:"customer_name,omitempty"`
	AssignedUserID   *uuid.UUID `json:"assigned_user_id"`
	Status           string     `json:"status"`
	Labels           []string   `json:"labels"`
	Unread           int        `json:"unread"`
	LastMessageAt    time.Time  `json:"last_message_at"`
	LastMessageText  string     `json:"last_message_text"`
	LastInboundAt    *time.Time `json:"last_inbound_at"`
	SessionExpiresAt *time.Time `json:"session_expires_at"`
	SessionOpen      bool       `json:"session_open"`
	CreatedAt        time.Time  `json:"created_at"`
	Version          int        `json:"version"`
}

const convCols = `c.id, c.channel, c.contact_phone, c.contact_name, c.customer_id,
	coalesce(nullif(trim(cu.first_name || ' ' || cu.last_name), ''), ''), c.assigned_user_id, c.status, c.labels, c.unread,
	c.last_message_at, c.last_message_text, c.last_inbound_at, c.session_expires_at, c.created_at, c.version`

const convFrom = ` FROM conversations c LEFT JOIN customers cu ON cu.store_id = c.store_id AND cu.id = c.customer_id`

func (s *Service) scanConv(row pgx.Row) (Conversation, error) {
	var c Conversation
	err := row.Scan(&c.ID, &c.Channel, &c.ContactPhone, &c.ContactName, &c.CustomerID, &c.CustomerName, &c.AssignedUserID, &c.Status,
		&c.Labels, &c.Unread, &c.LastMessageAt, &c.LastMessageText, &c.LastInboundAt, &c.SessionExpiresAt, &c.CreatedAt, &c.Version)
	if c.Labels == nil {
		c.Labels = []string{}
	}
	c.SessionOpen = c.SessionExpiresAt != nil && c.SessionExpiresAt.After(s.now())
	return c, err
}

type Message struct {
	ID             uuid.UUID      `json:"id"`
	ConversationID uuid.UUID      `json:"conversation_id"`
	Direction      string         `json:"direction"` // in | out | note
	Type           string         `json:"type"`
	Text           string         `json:"text"`
	Body           map[string]any `json:"body"`
	Status         string         `json:"status"`
	Error          string         `json:"error,omitempty"`
	SentByUserID   *uuid.UUID     `json:"sent_by_user_id"`
	ClientID       *string        `json:"client_id"`
	CreatedAt      time.Time      `json:"created_at"`
}

const msgCols = `id, conversation_id, direction, type, text, body, status, error, sent_by_user_id, client_id, created_at`

func scanMsg(row pgx.Row) (Message, error) {
	var m Message
	err := row.Scan(&m.ID, &m.ConversationID, &m.Direction, &m.Type, &m.Text, &m.Body, &m.Status, &m.Error, &m.SentByUserID, &m.ClientID, &m.CreatedAt)
	if m.Body == nil {
		m.Body = map[string]any{}
	}
	return m, err
}

// ---------- list ----------

type Filter struct {
	Status   string // open | pending | closed | "" (all but closed)
	Assigned string // me | unassigned | <user id> | ""
	Label    string
	Query    string
	After    string // cursor
	Limit    int
}

type Page struct {
	Data       []Conversation `json:"data"`
	NextCursor string         `json:"next_cursor,omitempty"`
	Counts     map[string]int `json:"counts"`
}

func encodeCursor(t time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id.String()))
}

func decodeCursor(c string) (time.Time, uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	at, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return time.Time{}, uuid.Nil, errors.New("cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	u, err := uuid.Parse(id)
	return t, u, err
}

// List returns conversations, newest activity first, and the counts the
// inbox tabs show.
func (s *Service) List(ctx context.Context, f Filter) (Page, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return Page{}, err
	}
	e, _ := authz.FromContext(ctx)
	where := []string{"true"}
	args := []any{}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	switch f.Status {
	case "open", "pending", "closed":
		where = append(where, "c.status = "+arg(f.Status))
	case "", "active":
		where = append(where, "c.status <> 'closed'")
	case "all":
	default:
		return Page{}, errs.Invalid("invalid_status", "status is open, pending, closed or all.")
	}
	switch f.Assigned {
	case "":
	case "me":
		where = append(where, "c.assigned_user_id = "+arg(e.UserID))
	case "unassigned":
		where = append(where, "c.assigned_user_id IS NULL")
	default:
		id, err := uuid.Parse(f.Assigned)
		if err != nil {
			return Page{}, errs.Invalid("invalid_assigned", "assigned is me, unassigned or a staff member's id.")
		}
		where = append(where, "c.assigned_user_id = "+arg(id))
	}
	if f.Label != "" {
		where = append(where, arg(f.Label)+" = ANY(c.labels)")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
		where = append(where, "(lower(c.contact_name) LIKE "+arg(like)+" OR c.contact_phone LIKE "+arg("%"+strings.TrimPrefix(q, "+")+"%")+
			" OR lower(cu.first_name || ' ' || cu.last_name) LIKE "+arg(like)+")")
	}
	base := strings.Join(where, " AND ")
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page := base
	if f.After != "" {
		t, id, err := decodeCursor(f.After)
		if err != nil {
			return Page{}, errs.Invalid("invalid_cursor", "The page cursor is invalid.")
		}
		page += " AND (c.last_message_at, c.id) < (" + arg(t) + ", " + arg(id) + ")"
	}
	out := Page{Data: []Conversation{}, Counts: map[string]int{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		// nosemgrep: sql-string-concat -- convCols/convFrom constants; the filter uses $n values; limit is an int
		rows, err := tx.Query(ctx, `SELECT `+convCols+convFrom+` WHERE `+page+
			fmt.Sprintf(` ORDER BY c.last_message_at DESC, c.id DESC LIMIT %d`, limit+1), args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			c, err := s.scanConv(rows)
			if err != nil {
				rows.Close()
				return err
			}
			out.Data = append(out.Data, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out.Data) > limit {
			last := out.Data[limit-1]
			out.NextCursor = encodeCursor(last.LastMessageAt, last.ID)
			out.Data = out.Data[:limit]
		}
		var open, pending, closed, mine, unassigned, unread int
		err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'open'), count(*) FILTER (WHERE status = 'pending'),
			count(*) FILTER (WHERE status = 'closed'), count(*) FILTER (WHERE status <> 'closed' AND assigned_user_id = $1),
			count(*) FILTER (WHERE status <> 'closed' AND assigned_user_id IS NULL), count(*) FILTER (WHERE status <> 'closed' AND unread > 0)
			FROM conversations`, e.UserID).Scan(&open, &pending, &closed, &mine, &unassigned, &unread)
		out.Counts = map[string]int{"open": open, "pending": pending, "closed": closed, "mine": mine, "unassigned": unassigned, "unread": unread}
		return err
	})
	return out, err
}

// Get returns one conversation.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Conversation, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return Conversation{}, err
	}
	var c Conversation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		c, err = s.getConv(ctx, tx, id, false)
		return err
	})
	return c, err
}

func (s *Service) getConv(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Conversation, error) {
	q := `SELECT ` + convCols + convFrom + ` WHERE c.id = $1`
	if lock {
		q += ` FOR UPDATE OF c`
	}
	c, err := s.scanConv(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// Messages returns a conversation's messages, newest first, before a
// message (its created_at) when paging back.
func (s *Service) Messages(ctx context.Context, id uuid.UUID, before *time.Time, limit int) ([]Message, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []Message{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := s.getConv(ctx, tx, id, false); err != nil {
			return err
		}
		q := `SELECT ` + msgCols + ` FROM conversation_messages WHERE conversation_id = $1`
		args := []any{id}
		if before != nil {
			q += ` AND created_at < $2`
			args = append(args, *before)
		}
		// nosemgrep: sql-string-concat -- fixed conditions with $n values; limit is an int
		rows, err := tx.Query(ctx, q+fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, limit), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, err := scanMsg(rows)
			if err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// MarkRead clears the unread count (a staff member opened it).
func (s *Service) MarkRead(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return err
	}
	var changed bool
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE conversations SET unread = 0 WHERE id = $1 AND unread > 0`, id)
		changed = tag.RowsAffected() > 0
		return err
	})
	if err == nil && changed {
		s.publish(ctx, current(ctx).ID, "inbox.read", map[string]any{"conversation_id": id})
	}
	return err
}

// ---------- changes ----------

type Update struct {
	Status         *string    `json:"status"`
	AssignedUserID *uuid.UUID `json:"assigned_user_id"`
	Unassign       bool       `json:"unassign"`
	Labels         *[]string  `json:"labels"`
	Version        int        `json:"version"`
}

func cleanLabels(in []string) ([]string, error) {
	out := []string{}
	for _, l := range in {
		l = strings.TrimSpace(strings.ToLower(l))
		if l == "" || slices.Contains(out, l) {
			continue
		}
		if len(l) > 40 {
			return nil, errs.Invalid("invalid_label", "Labels are at most 40 characters.")
		}
		out = append(out, l)
	}
	if len(out) > 20 {
		return nil, errs.Invalid("too_many_labels", "A conversation has at most 20 labels.")
	}
	return out, nil
}

// UpdateConversation assigns, labels, or opens/closes a conversation.
func (s *Service) UpdateConversation(ctx context.Context, id uuid.UUID, in Update) (Conversation, error) {
	if err := authz.Require(ctx, authz.InboxReply); err != nil {
		return Conversation{}, err
	}
	if in.Status != nil && !slices.Contains([]string{"open", "pending", "closed"}, *in.Status) {
		return Conversation{}, errs.Invalid("invalid_status", "status is open, pending or closed.")
	}
	var labels []string
	if in.Labels != nil {
		var err error
		if labels, err = cleanLabels(*in.Labels); err != nil {
			return Conversation{}, err
		}
	}
	if in.AssignedUserID != nil && s.staff != nil {
		members, err := s.staff.NamedMembersWith(ctx, authz.InboxReply)
		if err != nil {
			return Conversation{}, err
		}
		if !slices.ContainsFunc(members, func(m authz.Member) bool { return m.UserID == *in.AssignedUserID }) {
			return Conversation{}, errs.Invalid("invalid_assignee", "Assign to a staff member who can reply in the inbox.")
		}
	}
	var c Conversation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.getConv(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if in.Version != 0 && in.Version != cur.Version {
			return ErrStale
		}
		meta := map[string]any{}
		status, assigned, lbl := cur.Status, cur.AssignedUserID, cur.Labels
		if in.Status != nil && *in.Status != cur.Status {
			status, meta["status"] = *in.Status, *in.Status
		}
		if in.Unassign && cur.AssignedUserID != nil {
			assigned, meta["assigned_user_id"] = nil, nil
		} else if in.AssignedUserID != nil && (cur.AssignedUserID == nil || *cur.AssignedUserID != *in.AssignedUserID) {
			assigned, meta["assigned_user_id"] = in.AssignedUserID, in.AssignedUserID.String()
		}
		if in.Labels != nil && !slices.Equal(labels, cur.Labels) {
			lbl, meta["labels"] = labels, labels
		}
		if len(meta) == 0 {
			c = cur
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE conversations SET status = $2, assigned_user_id = $3, labels = $4, version = version + 1 WHERE id = $1`,
			id, status, assigned, lbl); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "conversation.updated", ResourceType: "conversation", ResourceID: id.String(), Metadata: meta}); err != nil {
			return err
		}
		c, err = s.getConv(ctx, tx, id, false)
		return err
	})
	if err == nil {
		s.publish(ctx, current(ctx).ID, "inbox.conversation", c)
	}
	return c, err
}

// ---------- quick replies ----------

type QuickReply struct {
	ID       uuid.UUID `json:"id"`
	Shortcut string    `json:"shortcut"`
	Body     string    `json:"body"`
}

func (s *Service) QuickReplies(ctx context.Context) ([]QuickReply, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return nil, err
	}
	out := []QuickReply{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, shortcut, body FROM inbox_quick_replies ORDER BY shortcut`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var q QuickReply
			if err := rows.Scan(&q.ID, &q.Shortcut, &q.Body); err != nil {
				return err
			}
			out = append(out, q)
		}
		return rows.Err()
	})
	return out, err
}

func (q *QuickReply) clean() error {
	q.Shortcut = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(q.Shortcut)), "/")
	q.Body = strings.TrimSpace(q.Body)
	if !shortcutRe(q.Shortcut) {
		return errs.Invalid("invalid_shortcut", "Shortcuts use lowercase letters, numbers, - and _ (up to 32).", errs.FieldError{Field: "shortcut", Code: "invalid"})
	}
	if q.Body == "" || len([]rune(q.Body)) > 1024 {
		return errs.Invalid("invalid_body", "The reply is 1 to 1,024 characters.", errs.FieldError{Field: "body", Code: "invalid"})
	}
	return nil
}

func shortcutRe(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// SaveQuickReply creates (id nil) or replaces a quick reply.
func (s *Service) SaveQuickReply(ctx context.Context, id *uuid.UUID, in QuickReply) (QuickReply, error) {
	if err := authz.Require(ctx, authz.InboxReply); err != nil {
		return QuickReply{}, err
	}
	if err := in.clean(); err != nil {
		return QuickReply{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if id == nil {
			in.ID = ids.New()
			_, err = tx.Exec(ctx, `INSERT INTO inbox_quick_replies (store_id, id, shortcut, body) VALUES ($1, $2, $3, $4)`, tx.StoreID(), in.ID, in.Shortcut, in.Body)
		} else {
			in.ID = *id
			var tag pgconn.CommandTag
			tag, err = tx.Exec(ctx, `UPDATE inbox_quick_replies SET shortcut = $2, body = $3 WHERE id = $1`, in.ID, in.Shortcut, in.Body)
			if err == nil && tag.RowsAffected() == 0 {
				return errs.NotFound("quick_reply_not_found", "This quick reply doesn't exist.")
			}
		}
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return errs.Invalid("shortcut_taken", "Another quick reply uses this shortcut.", errs.FieldError{Field: "shortcut", Code: "taken"})
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "inbox.quick_reply_saved", ResourceType: "inbox_quick_reply", ResourceID: in.ID.String(),
			Metadata: map[string]any{"shortcut": in.Shortcut}})
	})
	return in, err
}

func (s *Service) DeleteQuickReply(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.InboxReply); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM inbox_quick_replies WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.NotFound("quick_reply_not_found", "This quick reply doesn't exist.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "inbox.quick_reply_deleted", ResourceType: "inbox_quick_reply", ResourceID: id.String()})
	})
}

// ---------- settings: business hours and the away message ----------

type Settings struct {
	AwayEnabled   bool                 `json:"away_enabled"`
	AwayMessage   string               `json:"away_message"`
	BusinessHours map[string][2]string `json:"business_hours"` // mon..sun: ["09:00","18:00"]; missing: closed
	Version       int                  `json:"version"`
}

var days = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func (st *Settings) clean() error {
	st.AwayMessage = strings.TrimSpace(st.AwayMessage)
	if len([]rune(st.AwayMessage)) > 1024 {
		return errs.Invalid("invalid_away_message", "The away message is at most 1,024 characters.")
	}
	if st.AwayEnabled && st.AwayMessage == "" {
		return errs.Invalid("away_message_required", "Write the away message first.", errs.FieldError{Field: "away_message", Code: "required"})
	}
	if st.BusinessHours == nil {
		st.BusinessHours = map[string][2]string{}
	}
	for d, h := range st.BusinessHours {
		if !slices.Contains(days, d) {
			return errs.Invalid("invalid_day", "Days are sun, mon, tue, wed, thu, fri and sat.")
		}
		from, err1 := time.Parse("15:04", h[0])
		to, err2 := time.Parse("15:04", h[1])
		if err1 != nil || err2 != nil || !to.After(from) {
			return errs.Invalid("invalid_hours", "Opening hours are HH:MM, and close after they open.", errs.FieldError{Field: "business_hours." + d, Code: "invalid"})
		}
	}
	return nil
}

func loadSettings(ctx context.Context, tx db.TenantTx) (Settings, error) {
	st := Settings{BusinessHours: map[string][2]string{}}
	err := tx.QueryRow(ctx, `SELECT away_enabled, away_message, business_hours, version FROM inbox_settings`).
		Scan(&st.AwayEnabled, &st.AwayMessage, &st.BusinessHours, &st.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	return st, err
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return Settings{}, err
	}
	var st Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		st, err = loadSettings(ctx, tx)
		return err
	})
	return st, err
}

func (s *Service) SaveSettings(ctx context.Context, in Settings) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return Settings{}, err
	}
	if err := in.clean(); err != nil {
		return Settings{}, err
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadSettings(ctx, tx)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return errs.Conflict("stale_settings", "Someone else changed these settings. Reload and try again.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO inbox_settings (store_id, away_enabled, away_message, business_hours) VALUES ($1, $2, $3, $4)
			ON CONFLICT (store_id) DO UPDATE SET away_enabled = $2, away_message = $3, business_hours = $4, version = inbox_settings.version + 1`,
			tx.StoreID(), in.AwayEnabled, in.AwayMessage, in.BusinessHours); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "inbox.settings_updated", ResourceType: "inbox_settings", ResourceID: tx.StoreID().String()}); err != nil {
			return err
		}
		out, err = loadSettings(ctx, tx)
		return err
	})
	return out, err
}

// open reports whether t is inside the business hours, in the store's time
// zone. No hours set means always open.
func (st Settings) open(t time.Time, tz string) bool {
	if len(st.BusinessHours) == 0 {
		return true
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	local := t.In(loc)
	h, ok := st.BusinessHours[days[local.Weekday()]]
	if !ok {
		return false
	}
	now := local.Format("15:04")
	return now >= h[0] && now < h[1]
}

// ---------- agents ----------

// Agents are the staff an inbox conversation can be assigned to.
func (s *Service) Agents(ctx context.Context) ([]authz.Member, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return nil, err
	}
	if s.staff == nil {
		return []authz.Member{}, nil
	}
	return s.staff.NamedMembersWith(ctx, authz.InboxReply)
}

// ensure notify implements Sender.
var _ Sender = (*notify.Service)(nil)

// AttributionWindow: an order within this long of the customer's last
// message is credited to the conversation (specs-v2/58 f).
const AttributionWindow = 7 * 24 * time.Hour

// ConversationFor is the conversation an order placed now is attributed to:
// the one with this phone (or customer) whose last customer message is the
// latest within the window. Nil when there's none.
func (s *Service) ConversationFor(ctx context.Context, tx db.TenantTx, phone string, customerID *uuid.UUID) (*uuid.UUID, error) {
	if phone == "" && customerID == nil {
		return nil, nil
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE (contact_phone = $1 OR customer_id = $2) AND last_inbound_at > $3
		ORDER BY last_inbound_at DESC LIMIT 1`, phone, customerID, s.now().Add(-AttributionWindow)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

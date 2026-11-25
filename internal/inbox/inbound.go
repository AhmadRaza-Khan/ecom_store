package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

// statusRank orders delivery states: a late "delivered" never replaces "read".
var statusRank = map[string]int{"queued": 0, "sent": 1, "delivered": 2, "read": 3, "failed": 4}

// knownTypes are the message types stored as themselves; anything newer
// Meta sends is kept as "unsupported" (with its raw body).
var knownTypes = map[string]bool{"text": true, "image": true, "video": true, "audio": true, "document": true, "sticker": true,
	"order": true, "location": true, "reaction": true, "button": true, "interactive": true, "contacts": true}

func preview(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > 140 {
		s = string([]rune(s)[:140]) + "…"
	}
	return s
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n])
	}
	return s
}

// previewOf is the inbox list's line for a message without text.
func previewOf(typ, text string) string {
	if strings.TrimSpace(text) != "" {
		return preview(text)
	}
	return map[string]string{"image": "📷 Photo", "video": "🎥 Video", "audio": "🎤 Voice message", "document": "📄 Document",
		"sticker": "Sticker", "location": "📍 Location", "order": "🛒 Order", "contacts": "👤 Contact"}[typ]
}

// HandleWhatsApp stores what arrived on the store's number (notify's
// webhook, inside its transaction): customers' messages become
// conversations, delivery updates move the ticks on staff replies.
func (s *Service) HandleWhatsApp(ctx context.Context, tx db.TenantTx, in []notify.WAInbound, st []notify.WAStatus) (func(context.Context), error) {
	storeID := tx.StoreID()
	var published []any
	var awayJobs []uuid.UUID

	// Delivery updates for messages the inbox sent.
	for _, u := range st {
		if _, ok := statusRank[u.Status]; !ok {
			continue
		}
		var m Message
		// nosemgrep: sql-string-concat -- msgCols: a fixed column list
		err := tx.QueryRow(ctx, `UPDATE conversation_messages SET status = $2, error = CASE WHEN $2 = 'failed' THEN left($3, 500) ELSE error END
			WHERE provider_message_id = $1 AND direction = 'out' AND status <> 'note'
			  AND (CASE status WHEN 'queued' THEN 0 WHEN 'sent' THEN 1 WHEN 'delivered' THEN 2 WHEN 'read' THEN 3 ELSE 4 END) < $4
			RETURNING `+msgCols, u.ProviderID, u.Status, u.Error, statusRank[u.Status]).
			Scan(&m.ID, &m.ConversationID, &m.Direction, &m.Type, &m.Text, &m.Body, &m.Status, &m.Error, &m.SentByUserID, &m.ClientID, &m.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := s.emitMessage(ctx, tx, "whatsapp_message.updated", m); err != nil {
			return nil, err
		}
		published = append(published, eventOf("inbox.message", m))
	}

	if len(in) > 0 {
		on, err := s.on(ctx, tx)
		if err != nil {
			return nil, err
		}
		if on {
			settings, err := loadSettings(ctx, tx)
			if err != nil {
				return nil, err
			}
			tz := current(ctx).Timezone
			if tz == "" && s.stores != nil {
				if sc, err := s.stores.ByID(ctx, storeID); err == nil {
					tz = sc.Timezone
				}
			}
			for _, m := range in {
				out, away, err := s.storeInbound(ctx, tx, m, settings, tz)
				if err != nil {
					return nil, err
				}
				published = append(published, out...)
				if away != uuid.Nil {
					awayJobs = append(awayJobs, away)
				}
			}
		}
	}
	for _, id := range awayJobs {
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, SendArgs{Store: jobs.Store{ID: storeID}, MessageID: id}, nil); err != nil {
			return nil, err
		}
	}
	if len(published) == 0 {
		return nil, nil
	}
	return func(ctx context.Context) {
		for _, p := range published {
			e := p.(event)
			s.publish(ctx, storeID, e.typ, e.data)
		}
	}, nil
}

type event struct {
	typ  string
	data any
}

func eventOf(typ string, data any) any { return event{typ, data} }

// storeInbound saves one customer message. It returns the events to
// publish and, when the away message should go out, its message id.
func (s *Service) storeInbound(ctx context.Context, tx db.TenantTx, m notify.WAInbound, settings Settings, tz string) ([]any, uuid.UUID, error) {
	// Meta retries webhooks: each message is stored once.
	tag, err := tx.Exec(ctx, `INSERT INTO inbox_inbound_keys (store_id, provider_message_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tx.StoreID(), clip(m.ProviderID, 128))
	if err != nil {
		return nil, uuid.Nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, uuid.Nil, nil
	}
	at := m.At
	if at.IsZero() || at.After(s.now().Add(5*time.Minute)) {
		at = s.now()
	}
	typ := m.Type
	if !knownTypes[typ] {
		typ = "unsupported"
	}
	// A reaction to a staff message isn't a new message to answer.
	conv, err := s.conversationFor(ctx, tx, m.From, clip(m.Name, 200))
	if err != nil {
		return nil, uuid.Nil, err
	}
	body := map[string]any{}
	if len(m.Raw) > 0 {
		_ = json.Unmarshal(m.Raw, &body)
	}
	if m.Payload != "" {
		body["payload"] = m.Payload
	}
	msg := Message{ID: ids.New(), ConversationID: conv.ID, Direction: "in", Type: typ, Text: clip(m.Text, 4096), Body: body, Status: "received", CreatedAt: at}
	if _, err := tx.Exec(ctx, `INSERT INTO conversation_messages (store_id, id, conversation_id, direction, type, body, text, provider_message_id, status, created_at)
		VALUES ($1, $2, $3, 'in', $4, $5, $6, $7, 'received', $8)`, tx.StoreID(), msg.ID, conv.ID, typ, body, msg.Text, m.ProviderID, at); err != nil {
		return nil, uuid.Nil, err
	}
	if err := s.emitMessage(ctx, tx, "whatsapp_message.created", msg); err != nil {
		return nil, uuid.Nil, err
	}
	reopen := ""
	if conv.Status == "closed" {
		reopen = ", status = 'open'"
	}
	if _, err := tx.Exec(ctx, `UPDATE conversations SET unread = unread + 1, last_message_at = greatest(last_message_at, $2), last_message_text = $3,
		last_inbound_at = greatest(coalesce(last_inbound_at, $2), $2), session_expires_at = greatest(coalesce(session_expires_at, $4), $4),
		contact_name = CASE WHEN $5 <> '' THEN $5 ELSE contact_name END, version = version + 1`+reopen+` WHERE id = $1`,
		conv.ID, at, preview(previewOf(typ, msg.Text)), at.Add(Session), clip(m.Name, 200)); err != nil {
		return nil, uuid.Nil, err
	}
	conv, err = s.getConv(ctx, tx, conv.ID, false)
	if err != nil {
		return nil, uuid.Nil, err
	}
	// A push to the assigned agent (or everyone in the inbox) on their phones.
	if typ != "reaction" {
		who := cmpOr(conv.CustomerName, cmpOr(conv.ContactName, conv.ContactPhone))
		if err := s.send.Push(ctx, tx, notify.PushMessage{Type: "inbox_message", UserID: conv.AssignedUserID, Permission: authz.InboxView,
			Title: who, Body: clip(previewOf(typ, msg.Text), 180), Link: "/inbox?c=" + conv.ID.String()}); err != nil {
			return nil, uuid.Nil, err
		}
	}
	out := []any{eventOf("inbox.message", msg), eventOf("inbox.conversation", conv)}

	// Away message: outside business hours, at most once every 12 hours.
	var awayID uuid.UUID
	if settings.AwayEnabled && settings.AwayMessage != "" && typ != "reaction" && !settings.open(at, tz) {
		var last *time.Time
		if err := tx.QueryRow(ctx, `SELECT away_sent_at FROM conversations WHERE id = $1`, conv.ID).Scan(&last); err != nil {
			return nil, uuid.Nil, err
		}
		if last == nil || s.now().Sub(*last) > 12*time.Hour {
			away := Message{ID: ids.New(), ConversationID: conv.ID, Direction: "out", Type: "text", Text: settings.AwayMessage,
				Body: map[string]any{"auto": "away"}, Status: "queued", CreatedAt: s.now()}
			if err := insertOut(ctx, tx, away, nil); err != nil {
				return nil, uuid.Nil, err
			}
			if _, err := tx.Exec(ctx, `UPDATE conversations SET away_sent_at = $2 WHERE id = $1`, conv.ID, s.now()); err != nil {
				return nil, uuid.Nil, err
			}
			out = append(out, eventOf("inbox.message", away))
			awayID = away.ID
		}
	}
	return out, awayID, nil
}

// conversationFor finds (or starts) the conversation with a phone number,
// linked to the customer with that number when there is one.
func (s *Service) conversationFor(ctx context.Context, tx db.TenantTx, phone, name string) (Conversation, error) {
	var customerID *uuid.UUID
	var cid uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM customers WHERE phone = $1 AND deleted_at IS NULL AND erased_at IS NULL LIMIT 1`, phone).Scan(&cid)
	if err == nil {
		customerID = &cid
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, err
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO conversations (store_id, id, channel, contact_phone, contact_name, customer_id)
		VALUES ($1, $2, 'whatsapp', $3, $4, $5)
		ON CONFLICT (store_id, channel, contact_phone) DO UPDATE SET customer_id = coalesce(conversations.customer_id, EXCLUDED.customer_id)
		RETURNING id`, tx.StoreID(), ids.New(), phone, name, customerID).Scan(&id)
	if err != nil {
		return Conversation{}, err
	}
	return s.getConv(ctx, tx, id, true)
}

func insertOut(ctx context.Context, tx db.TenantTx, m Message, userID *uuid.UUID) error {
	_, err := tx.Exec(ctx, `INSERT INTO conversation_messages (store_id, id, conversation_id, direction, type, body, text, status, sent_by_user_id, client_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		tx.StoreID(), m.ID, m.ConversationID, m.Direction, m.Type, m.Body, m.Text, m.Status, userID, m.ClientID, m.CreatedAt)
	return err
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

package inbox

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

// SendInput is what a staff member sends. Kind: text (a reply, inside the
// 24-hour window), note (staff only, never sent) or followup (the approved
// template that re-opens a conversation outside the window). ClientID makes
// a retried send (double click, a second tab, a flaky network) one message.
type SendInput struct {
	ClientID string `json:"client_id"`
	Kind     string `json:"kind"`
	Text     string `json:"text"`
}

// Send records a staff message and queues it for WhatsApp.
func (s *Service) Send(ctx context.Context, id uuid.UUID, in SendInput) (Message, error) {
	if err := authz.Require(ctx, authz.InboxReply); err != nil {
		return Message{}, err
	}
	if n := len(in.ClientID); n < 8 || n > 64 {
		return Message{}, ErrBadClientID
	}
	in.Text = strings.TrimSpace(in.Text)
	switch in.Kind {
	case "", "text":
		in.Kind = "text"
		if in.Text == "" {
			return Message{}, ErrEmpty
		}
	case "note":
		if in.Text == "" {
			return Message{}, ErrEmpty
		}
	case "followup":
	default:
		return Message{}, errs.Invalid("invalid_kind", "kind is text, note or followup.")
	}
	if utf8.RuneCountInString(in.Text) > 4096 {
		return Message{}, errs.Invalid("message_too_long", "WhatsApp messages are at most 4,096 characters.")
	}
	e, _ := authz.FromContext(ctx)
	var msg Message
	var conv Conversation
	var fresh bool
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		on, err := s.on(ctx, tx)
		if err != nil {
			return err
		}
		if !on {
			return ErrOff
		}
		// The conversation row lock serialises sends: two staff (or two tabs)
		// never interleave, and a repeated client id finds the first send.
		if conv, err = s.getConv(ctx, tx, id, true); err != nil {
			return err
		}
		var existing uuid.UUID
		err = tx.QueryRow(ctx, `SELECT message_id FROM inbox_send_keys WHERE client_id = $1`, in.ClientID).Scan(&existing)
		if err == nil {
			// Already sent: the same message, recorded as a repeat.
			// nosemgrep: sql-string-concat -- msgCols: a fixed column list
			if msg, err = scanMsg(tx.QueryRow(ctx, `SELECT `+msgCols+` FROM conversation_messages WHERE id = $1`, existing)); err != nil {
				return err
			}
			return audit.Write(ctx, tx, audit.Entry{Action: "conversation.message_repeated", ResourceType: "conversation", ResourceID: id.String(),
				Metadata: map[string]any{"message_id": msg.ID.String()}})
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		uid := e.UserID
		msg = Message{ID: ids.New(), ConversationID: id, Direction: "out", Type: "text", Text: in.Text, Body: map[string]any{},
			Status: "queued", SentByUserID: &uid, ClientID: &in.ClientID, CreatedAt: s.now()}
		switch in.Kind {
		case "note":
			msg.Direction, msg.Status = "note", "note"
		case "text":
			if ok, _, err := s.send.WhatsAppReady(ctx, tx); err != nil {
				return err
			} else if !ok {
				return ErrNotReady
			}
			if !conv.SessionOpen {
				return ErrWindow
			}
		case "followup":
			if ok, _, err := s.send.WhatsAppReady(ctx, tx); err != nil {
				return err
			} else if !ok {
				return ErrNotReady
			}
			locale := ""
			if conv.CustomerID != nil {
				_ = tx.QueryRow(ctx, `SELECT coalesce(locale, '') FROM customers WHERE id = $1`, *conv.CustomerID).Scan(&locale)
			}
			name := conv.CustomerName
			if name == "" {
				name = conv.ContactName
			}
			if f := strings.Fields(name); len(f) > 0 {
				name = f[0]
			}
			tpl, lang, params, ok, err := s.send.FollowUpTemplate(ctx, tx, locale, name)
			if err != nil {
				return err
			}
			if !ok {
				return ErrNoFollowUp
			}
			msg.Type = "template"
			msg.Text = notify.FollowUpText(lang, params)
			msg.Body = map[string]any{"template": tpl, "language": lang, "params": params}
		}
		if err := insertOut(ctx, tx, msg, msg.SentByUserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO inbox_send_keys (store_id, client_id, message_id) VALUES ($1, $2, $3)`, tx.StoreID(), in.ClientID, msg.ID); err != nil {
			return err
		}
		// A note doesn't change the conversation's preview; a reply does, and
		// answering clears the unread count.
		if msg.Direction == "out" {
			if _, err := tx.Exec(ctx, `UPDATE conversations SET last_message_at = $2, last_message_text = $3, unread = 0,
				status = CASE WHEN status = 'closed' THEN 'open' ELSE status END, version = version + 1 WHERE id = $1`,
				id, msg.CreatedAt, preview(msg.Text)); err != nil {
				return err
			}
			if _, err := jobs.InsertForStore(ctx, s.jobs, tx, SendArgs{Store: jobs.Store{ID: tx.StoreID()}, MessageID: msg.ID}, nil); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "conversation.message_" + map[string]string{"out": "sent", "note": "noted"}[msg.Direction],
			ResourceType: "conversation", ResourceID: id.String(), Metadata: map[string]any{"message_id": msg.ID.String(), "kind": in.Kind}}); err != nil {
			return err
		}
		conv, err = s.getConv(ctx, tx, id, false)
		fresh = true
		return err
	})
	if err == nil && fresh {
		storeID := current(ctx).ID
		s.publish(ctx, storeID, "inbox.message", msg)
		s.publish(ctx, storeID, "inbox.conversation", conv)
	}
	return msg, err
}

// SendArgs delivers one queued inbox message.
type SendArgs struct {
	jobs.Store
	MessageID uuid.UUID `json:"message_id"`
}

func (SendArgs) Kind() string { return "inbox.send" }
func (SendArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 6, Queue: river.QueueDefault}
}

// SendWorker sends queued inbox messages on WhatsApp.
type SendWorker struct {
	river.WorkerDefaults[SendArgs]
	Inbox *Service
}

func (w *SendWorker) Work(ctx context.Context, job *river.Job[SendArgs]) error {
	s, a := w.Inbox, job.Args
	var m Message
	var to string
	var sessionOpen bool
	err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		var err error
		// nosemgrep: sql-string-concat -- msgCols: a fixed column list
		m, err = scanMsg(tx.QueryRow(ctx, `SELECT `+msgCols+` FROM conversation_messages WHERE id = $1`, a.MessageID))
		if err != nil {
			return err
		}
		c, err := s.getConv(ctx, tx, m.ConversationID, false)
		to, sessionOpen = c.ContactPhone, c.SessionOpen
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if m.Status != "queued" || m.Direction != "out" {
		return nil
	}
	var payload map[string]any
	switch m.Type {
	case "template":
		tpl, _ := m.Body["template"].(string)
		lang, _ := m.Body["language"].(string)
		var params []map[string]string
		if ps, ok := m.Body["params"].([]any); ok {
			for _, p := range ps {
				v, _ := p.(string)
				params = append(params, map[string]string{"type": "text", "text": strings.Join(strings.Fields(v), " ")})
			}
		}
		payload = map[string]any{"type": "template", "template": map[string]any{"name": tpl, "language": map[string]string{"code": lang},
			"components": []map[string]any{{"type": "body", "parameters": params}}}}
	default:
		// Free text: only inside the 24-hour window (checked again here, the
		// queue may have waited).
		if !sessionOpen {
			return s.finish(ctx, a.ID, m, "failed", "", "The 24-hour WhatsApp window closed before this message went out.")
		}
		payload = map[string]any{"type": "text", "text": map[string]any{"body": m.Text, "preview_url": true}}
	}
	providerID, err := s.send.SendWhatsApp(ctx, a.ID, to, payload)
	if errors.Is(err, notify.ErrWhatsAppPermanent) {
		_ = s.finish(ctx, a.ID, m, "failed", "", strings.TrimPrefix(err.Error(), notify.ErrWhatsAppPermanent.Error()+"\n"))
		return river.JobCancel(err)
	}
	if err != nil {
		return err // network or Meta outage: retried
	}
	return s.finish(ctx, a.ID, m, "sent", providerID, "")
}

func (s *Service) finish(ctx context.Context, storeID uuid.UUID, m Message, status, providerID, reason string) error {
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		// nosemgrep: sql-string-concat -- msgCols: a fixed column list
		if err := tx.QueryRow(ctx, `UPDATE conversation_messages SET status = $2, provider_message_id = nullif($3, ''), error = left($4, 500)
			WHERE id = $1 AND status = 'queued' RETURNING `+msgCols, m.ID, status, providerID, reason).
			Scan(&m.ID, &m.ConversationID, &m.Direction, &m.Type, &m.Text, &m.Body, &m.Status, &m.Error, &m.SentByUserID, &m.ClientID, &m.CreatedAt); err != nil {
			return err
		}
		return s.emitMessage(ctx, tx, "whatsapp_message.created", m) // sent (or failed) by the store
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		s.publish(ctx, storeID, "inbox.message", m)
	}
	return err
}

// Retry re-queues a failed message (e.g. after WhatsApp was reconnected).
func (s *Service) Retry(ctx context.Context, conversationID, messageID uuid.UUID) (Message, error) {
	if err := authz.Require(ctx, authz.InboxReply); err != nil {
		return Message{}, err
	}
	var m Message
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		// nosemgrep: sql-string-concat -- msgCols: a fixed column list
		m, err = scanMsg(tx.QueryRow(ctx, `UPDATE conversation_messages SET status = 'queued', error = ''
			WHERE id = $1 AND conversation_id = $2 AND direction = 'out' AND status = 'failed' RETURNING `+msgCols, messageID, conversationID))
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("not_failed", "Only a message that failed can be sent again.")
		}
		if err != nil {
			return err
		}
		_, err = jobs.InsertForStore(ctx, s.jobs, tx, SendArgs{Store: jobs.Store{ID: tx.StoreID()}, MessageID: m.ID}, nil)
		return err
	})
	if err == nil {
		s.publish(ctx, current(ctx).ID, "inbox.message", m)
	}
	return m, err
}

// AutoReply sends an automatic message (e.g. "your order is confirmed")
// into the conversation with phone, inside the caller's transaction, so the
// team sees it in the inbox. handled is false when the inbox is off or
// there's no conversation: the caller sends it another way. after publishes
// the realtime events once committed.
func (s *Service) AutoReply(ctx context.Context, tx db.TenantTx, phone, text, tag string) (after func(context.Context), handled bool, err error) {
	on, err := s.on(ctx, tx)
	if err != nil || !on {
		return nil, false, err
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM conversations WHERE channel = 'whatsapp' AND contact_phone = $1 FOR UPDATE`, phone).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	msg := Message{ID: ids.New(), ConversationID: id, Direction: "out", Type: "text", Text: text, Body: map[string]any{"auto": tag},
		Status: "queued", CreatedAt: s.now()}
	if err := insertOut(ctx, tx, msg, nil); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE conversations SET last_message_at = $2, last_message_text = $3, version = version + 1 WHERE id = $1`,
		id, msg.CreatedAt, preview(text)); err != nil {
		return nil, false, err
	}
	if _, err := jobs.InsertForStore(ctx, s.jobs, tx, SendArgs{Store: jobs.Store{ID: tx.StoreID()}, MessageID: msg.ID}, nil); err != nil {
		return nil, false, err
	}
	storeID := tx.StoreID()
	return func(ctx context.Context) { s.publish(ctx, storeID, "inbox.message", msg) }, true, nil
}

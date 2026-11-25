package notify

// Two-way WhatsApp (specs-v2/58 §2d): what customers send to the store's
// number reaches the inbox (internal/inbox), and staff replies go out as
// free-form messages inside WhatsApp's 24-hour window. Notify owns the
// connection (credentials, Graph API, webhook); the inbox owns
// conversations. The inbox registers itself with SetWhatsAppInbox.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// WAInbound is one message a customer sent to the store's number.
type WAInbound struct {
	ProviderID string          // Meta's message id (wamid…)
	From       string          // E.164, "+974…"
	Name       string          // the customer's WhatsApp profile name
	Type       string          // text, image, button, interactive, order, location…
	Text       string          // the text, caption or button title
	Payload    string          // a quick-reply button's payload, or an interactive reply id
	ContextID  string          // the message this one answers (wamid), if any
	At         time.Time       // when the customer sent it
	Raw        json.RawMessage // the message as Meta sent it
}

// WAStatus is a delivery update for a message the store sent.
type WAStatus struct {
	ProviderID string
	Status     string // sent | delivered | read | failed
	Error      string
	At         time.Time
}

// WhatsAppInbox receives what arrives on a store's number, inside the
// webhook's transaction. after (if not nil) runs once that has committed:
// realtime events and jobs that need the rows to exist.
type WhatsAppInbox interface {
	HandleWhatsApp(ctx context.Context, tx db.TenantTx, in []WAInbound, st []WAStatus) (after func(context.Context), err error)
}

// SetWhatsAppInbox wires the inbox (it runs first: later handlers find
// the conversation it stores).
func (s *Service) SetWhatsAppInbox(h WhatsAppInbox) {
	s.waHandlers = append([]WhatsAppInbox{h}, s.waHandlers...)
}

// AddWhatsAppHandler adds another receiver of inbound messages, e.g. the
// COD confirmation buttons (engage).
func (s *Service) AddWhatsAppHandler(h WhatsAppInbox) { s.waHandlers = append(s.waHandlers, h) }

// WhatsAppReady reports whether the store's number is connected and
// enabled (inside the store's transaction).
func (s *Service) WhatsAppReady(ctx context.Context, tx db.TenantTx) (bool, string, error) {
	r, err := loadWA(ctx, tx)
	if err != nil {
		return false, "", err
	}
	return r.enabled && r.status == "connected", r.display, nil
}

// ErrWhatsAppPermanent marks a send Meta refused for good (bad number, the
// 24-hour window closed, template missing): retrying won't help.
var ErrWhatsAppPermanent = errors.New("whatsapp: refused")

// SendWhatsApp sends one message on the store's number. msg is the
// message object without messaging_product and to (e.g. {"type": "text",
// "text": {...}}). It returns Meta's message id.
func (s *Service) SendWhatsApp(ctx context.Context, storeID uuid.UUID, to string, msg map[string]any) (string, error) {
	var r waRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		r, err = loadWA(ctx, tx)
		return err
	}); err != nil {
		return "", err
	}
	if r.status != "connected" || !r.enabled {
		return "", errors.Join(ErrWhatsAppPermanent, errors.New("WhatsApp is not connected"))
	}
	creds, err := s.waCreds(storeID, r)
	if err != nil {
		return "", errors.Join(ErrWhatsAppPermanent, errors.New("WhatsApp credentials unavailable"))
	}
	to = waNumber(to)
	if len(to) < 8 {
		return "", errors.Join(ErrWhatsAppPermanent, errors.New("invalid phone number"))
	}
	body := map[string]any{"messaging_product": "whatsapp", "recipient_type": "individual", "to": to}
	for k, v := range msg {
		body[k] = v
	}
	var res struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	err = s.graph1(ctx, creds.AccessToken, http.MethodPost, "/"+r.phoneID+"/messages", body, &res)
	var ge *graphError
	if errors.As(err, &ge) && ge.status < 500 && ge.status != http.StatusTooManyRequests {
		return "", errors.Join(ErrWhatsAppPermanent, err)
	}
	if errors.Is(err, errWhatsAppAuth) {
		return "", errors.Join(ErrWhatsAppPermanent, err)
	}
	if err != nil {
		return "", err
	}
	if len(res.Messages) == 0 {
		return "", nil
	}
	return res.Messages[0].ID, nil
}

// FollowUpTemplate is the approved template the inbox may send outside the
// 24-hour window ("{{2}} replied to your message…"), in the customer's
// language when approved: name, language and body parameters. ok is false
// when none is approved yet.
func (s *Service) FollowUpTemplate(ctx context.Context, tx db.TenantTx, locale, customerName string) (name, lang string, params []string, ok bool, err error) {
	r, err := loadWA(ctx, tx)
	if err != nil {
		return "", "", nil, false, err
	}
	t, lang, approved := r.pickTemplate(TypeConversationFollowUp, locale)
	if !approved {
		return "", "", nil, false, nil
	}
	info, err := s.info(ctx, tx.StoreID())
	if err != nil {
		return "", "", nil, false, err
	}
	if customerName == "" {
		customerName = map[string]string{"en": "there", "ar": "عميلنا"}[lang]
	}
	return t.name(), lang, []string{customerName, info.Name}, true, nil
}

// FollowUpText is the follow-up template's text, filled in (shown in the
// inbox as what was sent).
func FollowUpText(lang string, params []string) string {
	t, _ := waTemplateFor(TypeConversationFollowUp)
	body := t.body[lang]
	if body == "" {
		body = t.body["en"]
	}
	for i, p := range params {
		body = strings.ReplaceAll(body, "{{"+strconv.Itoa(i+1)+"}}", p)
	}
	return body
}

// TypeConversationFollowUp is the template that re-opens a conversation.
const TypeConversationFollowUp = "conversation_followup"

// ---------- the webhook's messages and contacts ----------

type waHookValue struct {
	Contacts []struct {
		WaID    string `json:"wa_id"`
		Profile struct {
			Name string `json:"name"`
		} `json:"profile"`
	} `json:"contacts"`
	Messages []json.RawMessage `json:"messages"`
}

type waMessage struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Context   struct {
		ID string `json:"id"`
	} `json:"context"`
	Text struct {
		Body string `json:"body"`
	} `json:"text"`
	Button struct {
		Text    string `json:"text"`
		Payload string `json:"payload"`
	} `json:"button"`
	Interactive struct {
		Type        string `json:"type"`
		ButtonReply struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"button_reply"`
		ListReply struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"list_reply"`
	} `json:"interactive"`
	Image    waMedia `json:"image"`
	Video    waMedia `json:"video"`
	Document waMedia `json:"document"`
	Location struct {
		Name    string  `json:"name"`
		Address string  `json:"address"`
		Lat     float64 `json:"latitude"`
		Lng     float64 `json:"longitude"`
	} `json:"location"`
	Reaction struct {
		Emoji string `json:"emoji"`
	} `json:"reaction"`
	Order struct {
		Text string `json:"text"`
	} `json:"order"`
}

type waMedia struct {
	Caption  string `json:"caption"`
	Filename string `json:"filename"`
}

// parseInbound turns a webhook value's messages into WAInbound.
func parseInbound(v waHookValue) []WAInbound {
	names := map[string]string{}
	for _, c := range v.Contacts {
		names[c.WaID] = c.Profile.Name
	}
	var out []WAInbound
	for _, raw := range v.Messages {
		var m waMessage
		if json.Unmarshal(raw, &m) != nil || m.ID == "" || m.From == "" {
			continue
		}
		in := WAInbound{ProviderID: m.ID, From: "+" + waNumber(m.From), Name: names[m.From], Type: m.Type, ContextID: m.Context.ID, Raw: raw}
		if sec, err := strconv.ParseInt(m.Timestamp, 10, 64); err == nil {
			in.At = time.Unix(sec, 0).UTC()
		} else {
			in.At = time.Now().UTC()
		}
		switch m.Type {
		case "text":
			in.Text = m.Text.Body
		case "button":
			in.Text, in.Payload = m.Button.Text, m.Button.Payload
		case "interactive":
			if m.Interactive.ButtonReply.ID != "" {
				in.Text, in.Payload = m.Interactive.ButtonReply.Title, m.Interactive.ButtonReply.ID
			} else {
				in.Text, in.Payload = m.Interactive.ListReply.Title, m.Interactive.ListReply.ID
			}
		case "image":
			in.Text = m.Image.Caption
		case "video":
			in.Text = m.Video.Caption
		case "document":
			in.Text = cmpStr(m.Document.Caption, m.Document.Filename)
		case "location":
			in.Text = cmpStr(m.Location.Name, m.Location.Address)
		case "reaction":
			in.Text = m.Reaction.Emoji
		case "order":
			in.Text = m.Order.Text
		}
		out = append(out, in)
	}
	return out
}

// WhatsAppGraph calls Meta's Graph API with the store's WhatsApp token (the
// catalog, specs-v2/58 e). In path, "{waba}" and "{phone}" stand for the
// store's account and number ids. A refusal Meta won't change on retry
// wraps ErrWhatsAppPermanent.
func (s *Service) WhatsAppGraph(ctx context.Context, storeID uuid.UUID, method, path string, body, into any) error {
	var r waRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		r, err = loadWA(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	if r.status != "connected" || !r.enabled {
		return errors.Join(ErrWhatsAppPermanent, errors.New("WhatsApp is not connected"))
	}
	creds, err := s.waCreds(storeID, r)
	if err != nil {
		return errors.Join(ErrWhatsAppPermanent, errors.New("WhatsApp credentials unavailable"))
	}
	path = strings.NewReplacer("{waba}", r.wabaID, "{phone}", r.phoneID).Replace(path)
	err = s.graph1(ctx, creds.AccessToken, method, path, body, into)
	var ge *graphError
	if (errors.As(err, &ge) && ge.status < 500 && ge.status != http.StatusTooManyRequests) || errors.Is(err, errWhatsAppAuth) {
		return errors.Join(ErrWhatsAppPermanent, err)
	}
	return err
}

// WhatsAppLinkBase is the fixed base of template buttons for a store (its
// platform address, which redirects to the primary domain), ending in "/".
func (s *Service) WhatsAppLinkBase(handle string) string {
	if s.storefrontURL == nil {
		return ""
	}
	return storelinks.Platform(s.storefrontURL(handle)).Hosted() + "/"
}

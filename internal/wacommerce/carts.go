package wacommerce

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// waOrder is the "order" a customer sends from the catalog in WhatsApp.
type waOrder struct {
	Order struct {
		CatalogID string `json:"catalog_id"`
		Text      string `json:"text"`
		Items     []struct {
			RetailerID string  `json:"product_retailer_id"`
			Quantity   float64 `json:"quantity"`
		} `json:"product_items"`
	} `json:"order"`
}

// HandleWhatsApp turns carts sent in chats into draft orders and answers
// them (notify's webhook transaction).
func (s *Service) HandleWhatsApp(ctx context.Context, tx db.TenantTx, in []notify.WAInbound, st []notify.WAStatus) (func(context.Context), error) {
	if err := broadcastStatuses(ctx, tx, st); err != nil {
		return nil, err
	}
	afters, err := s.stops(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	more, err := s.carts(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	afters = append(afters, more...)
	if len(afters) == 0 {
		return nil, nil
	}
	return func(ctx context.Context) {
		for _, a := range afters {
			if a != nil {
				a(ctx)
			}
		}
	}, nil
}

// stops unsubscribes customers who reply STOP, and tells them so.
func (s *Service) stops(ctx context.Context, tx db.TenantTx, in []notify.WAInbound) ([]func(context.Context), error) {
	var afters []func(context.Context)
	for _, m := range in {
		if !stopRequest(m) || s.customers == nil {
			continue
		}
		done, err := s.customers.UnsubscribeWhatsApp(ctx, tx, m.From)
		if err != nil || !done {
			if err != nil {
				return nil, err
			}
			continue
		}
		sc, err := s.stores.ByID(ctx, tx.StoreID())
		if err != nil {
			return nil, err
		}
		lang := i18n.Negotiate(sc.PrimaryLocale, "")
		if strings.ToUpper(strings.TrimSpace(m.Text)) != "STOP" && strings.ToUpper(strings.TrimSpace(m.Text)) != "UNSUBSCRIBE" {
			lang = "ar"
		}
		after, err := s.reply(tenancy.NewContext(ctx, sc), tx, m.From, cmpOr(stopReplies[lang], stopReplies["en"]))
		if err != nil {
			return nil, err
		}
		afters = append(afters, after)
	}
	return afters, nil
}

// carts turns carts sent in chats into draft orders.
func (s *Service) carts(ctx context.Context, tx db.TenantTx, in []notify.WAInbound) ([]func(context.Context), error) {
	var afters []func(context.Context)
	var sc tenancy.StoreContext
	var st *Settings
	for _, m := range in {
		if m.Type != "order" {
			continue
		}
		if st == nil {
			set, err := loadSettings(ctx, tx)
			if err != nil {
				return afters, nil //nolint:nilerr // no catalog connected: the inbox shows the message
			}
			if on, err := s.on(ctx, tx); err != nil || !on || !set.CartsToDrafts {
				return afters, err
			}
			if sc, err = s.stores.ByID(ctx, tx.StoreID()); err != nil {
				return nil, err
			}
			st = &set
		}
		var o waOrder
		if err := json.Unmarshal(m.Raw, &o); err != nil || len(o.Order.Items) == 0 {
			continue
		}
		cart := orders.ChatCart{Phone: m.From, Name: m.Name, Note: o.Order.Text, Channel: "whatsapp", MessageID: m.ProviderID, Link: st.SendLink}
		for _, it := range o.Order.Items {
			id, err := uuid.Parse(it.RetailerID)
			if err != nil || it.Quantity < 1 {
				cart.Items = append(cart.Items, orders.ChatCartItem{}) // counted as not for sale
				continue
			}
			cart.Items = append(cart.Items, orders.ChatCartItem{VariantID: id, Quantity: int64(it.Quantity)})
		}
		sctx := tenancy.NewContext(ctx, sc)
		d, err := s.drafts.DraftFromChatIn(sctx, tx, cart)
		if err != nil {
			return nil, err
		}
		if d.Duplicate {
			continue // a webhook delivered twice: answered the first time
		}
		lang := i18n.Negotiate(sc.PrimaryLocale, "")
		text := msgs.T(lang, "cart.unavailable")
		if d.ID != uuid.Nil {
			text = msgs.T(lang, "cart.received", "draft", d.Name, "total", d.Total)
			if d.Link != "" {
				text = msgs.T(lang, "cart.link", "draft", d.Name, "total", d.Total, "link", d.Link)
			}
			if err := s.wa.Notify(sctx, tx, notify.AdminNotification{Type: "whatsapp_order", Permission: authz.OrdersView, Severity: "info",
				Title: "New WhatsApp order " + d.Name + " (" + d.Total + ")", Link: "/orders/manual/" + d.ID.String(),
				Vars: map[string]string{"draft": d.Name, "total": d.Total}}); err != nil {
				return nil, err
			}
		}
		after, err := s.reply(sctx, tx, m.From, text)
		if err != nil {
			return nil, err
		}
		afters = append(afters, after)
	}
	return afters, nil
}

// reply answers in the chat: through the inbox when it's on (staff see
// it), else straight away (the customer just wrote: the window is open).
func (s *Service) reply(ctx context.Context, tx db.TenantTx, phone, text string) (func(context.Context), error) {
	if s.replier != nil {
		after, handled, err := s.replier.AutoReply(ctx, tx, phone, text, "whatsapp_order")
		if err != nil || handled {
			return after, err
		}
	}
	storeID := tx.StoreID()
	return func(ctx context.Context) {
		if _, err := s.wa.SendWhatsApp(ctx, storeID, phone, map[string]any{"type": "text",
			"text": map[string]any{"body": text, "preview_url": strings.Contains(text, "http")}}); err != nil {
			s.log.WarnContext(ctx, "whatsapp order reply", "error", err)
		}
	}, nil
}

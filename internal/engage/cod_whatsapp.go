package engage

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// COD confirmation buttons in WhatsApp (specs-v2/58 §2b): the template
// asks with [Confirm order] [Cancel order] [Change address]; a tap comes
// back through the webhook as "cod_confirmation:<action>:<order id>".

const codPayload = "cod_confirmation:"

// Replier sends an automatic message into the inbox conversation (the
// inbox, when it's on): handled is false otherwise.
type Replier interface {
	AutoReply(ctx context.Context, tx db.TenantTx, phone, text, tag string) (after func(context.Context), handled bool, err error)
}

// SetReplier wires the WhatsApp inbox.
func (s *Service) SetReplier(r Replier) { s.replier = r }

func digits(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return strings.TrimPrefix(b.String(), "00")
}

// HandleWhatsApp acts on COD button taps (notify's webhook transaction).
func (s *Service) HandleWhatsApp(ctx context.Context, tx db.TenantTx, in []notify.WAInbound, _ []notify.WAStatus) (func(context.Context), error) {
	var afters []func(context.Context)
	storeID := tx.StoreID()
	for _, m := range in {
		if !strings.HasPrefix(m.Payload, codPayload) {
			continue
		}
		action, rawID, ok := strings.Cut(strings.TrimPrefix(m.Payload, codPayload), ":")
		id, err := uuid.Parse(rawID)
		if !ok || err != nil {
			continue
		}
		if !s.set(ctx, tx).On(features.CODConfirmation) {
			continue
		}
		o, err := loadCOD(ctx, tx, "id = $1", id, true)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// Only the number the order was placed with can answer for it.
		if digits(o.phone) == "" || digits(o.phone) != digits(m.From) {
			s.log.WarnContext(ctx, "cod button from another number", "order", o.id)
			continue
		}
		var text, tag string
		switch {
		case o.cancelled || o.status == "declined":
			text, tag = t(o.locale, "cod.wa_closed"), "cod_closed"
		case action == "confirm" && o.status == "confirmed":
			text, tag = t(o.locale, "cod.wa_already"), "cod_already"
		case action == "confirm" && o.status == "pending":
			if err := s.confirmCOD(system(ctx, "Customer"), tx, o, "customer"); err != nil {
				return nil, err
			}
			text, tag = t(o.locale, "cod.wa_confirmed"), "cod_confirmed"
		case action == "cancel" && o.status == "pending":
			// Cancelling runs in its own transaction once this one has
			// committed; the customer gets the usual cancellation message.
			afters = append(afters, func(ctx context.Context) {
				sctx, err := s.forStore(ctx, storeID)
				if err == nil {
					err = s.declineCOD(system(sctx, "Customer"), o, "The customer cancelled this order from WhatsApp instead of confirming it.")
				}
				if err != nil {
					s.log.WarnContext(ctx, "cod cancel from whatsapp", "order", o.id, "error", err)
				}
			})
			continue
		case action == "address" && o.status == "pending":
			tag2, err := tx.Exec(ctx, `UPDATE orders SET cod_address_requested_at = now() WHERE id = $1 AND cod_address_requested_at IS NULL`, o.id)
			if err != nil {
				return nil, err
			}
			if tag2.RowsAffected() > 0 {
				if err := s.orders.TimelineIn(ctx, tx, o.id, "cod_address_change", "The customer asked on WhatsApp to change the delivery address. Contact them before shipping.", nil); err != nil {
					return nil, err
				}
				if err := s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "cod_address_change", Permission: authz.OrdersView, Severity: "warning",
					Title: "Order " + o.name + ": the customer wants to change the delivery address", Vars: map[string]string{"order": o.name}}); err != nil {
					return nil, err
				}
			}
			text, tag = t(o.locale, "cod.wa_address"), "cod_address"
		default:
			continue
		}
		text = strings.ReplaceAll(text, "{order}", o.name)
		phone := m.From
		if s.replier != nil {
			after, handled, err := s.replier.AutoReply(ctx, tx, phone, text, tag)
			if err != nil {
				return nil, err
			}
			if handled {
				if after != nil {
					afters = append(afters, after)
				}
				continue
			}
		}
		// No inbox: answer straight away (the customer just wrote, so the
		// 24-hour window is open).
		afters = append(afters, func(ctx context.Context) {
			if _, err := s.notify.SendWhatsApp(ctx, storeID, phone, map[string]any{"type": "text", "text": map[string]any{"body": text}}); err != nil {
				s.log.WarnContext(ctx, "cod whatsapp reply", "error", err)
			}
		})
	}
	if len(afters) == 0 {
		return nil, nil
	}
	return func(ctx context.Context) {
		for _, a := range afters {
			a(ctx)
		}
	}, nil
}

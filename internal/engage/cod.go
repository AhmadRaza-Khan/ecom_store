package engage

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Cash on delivery confirmation (store feature "cod_confirmation", on by
// default): a COD order waits until the customer confirms it from the link
// in their email or WhatsApp (or staff confirm after a call). Until then
// fulfilment is on hold, so fewer parcels are refused at the door.

type codOrder struct {
	id                         uuid.UUID
	name, token, email, phone  string
	locale, first, cur, status string
	payment                    string
	total                      int64
	cancelled                  bool
	created                    time.Time
}

func loadCOD(ctx context.Context, tx db.TenantTx, where string, arg any, lock bool) (codOrder, error) {
	var o codOrder
	q := `SELECT id, name, token, coalesce(email, ''), coalesce(phone, coalesce(shipping_address->>'phone', '')), locale,
		coalesce(shipping_address->>'first_name', billing_address->>'first_name', ''), currency, coalesce(cod_status, ''), payment_method, total,
		cancelled_at IS NOT NULL, created_at FROM orders WHERE ` + where
	if lock {
		q += " FOR UPDATE"
	}
	err := tx.QueryRow(ctx, q, arg).Scan(&o.id, &o.name, &o.token, &o.email, &o.phone, &o.locale, &o.first, &o.cur, &o.status, &o.payment, &o.total,
		&o.cancelled, &o.created)
	return o, err
}

func (o codOrder) totalText() string {
	m, err := money.New(o.total, o.cur)
	if err != nil {
		return ""
	}
	return o.cur + " " + m.Decimal()
}

// startCOD marks a new COD order as awaiting confirmation, holds it and
// asks the customer (order.created).
func (s *Service) startCOD(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	set := s.set(ctx, tx)
	if !set.On(features.CODConfirmation) {
		return nil
	}
	o, err := loadCOD(ctx, tx, "id = $1", orderID, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || o.payment != "cod" || o.status != "" || o.cancelled {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET cod_status = 'pending' WHERE id = $1`, orderID); err != nil {
		return err
	}
	if set.Bool(features.CODConfirmation, "hold_fulfillment") {
		if _, err := s.orders.HoldOpenIn(ctx, tx, orderID, orders.HoldReasonAwaitingConfirmation,
			"Fulfillment is on hold until the customer confirms this cash on delivery order."); err != nil {
			return err
		}
	} else if err := s.orders.TimelineIn(ctx, tx, orderID, "cod_requested", "The customer was asked to confirm this cash on delivery order.", nil); err != nil {
		return err
	}
	return s.askCOD(ctx, tx, o, "cod_confirmation:"+orderID.String())
}

func (s *Service) askCOD(ctx context.Context, tx db.TenantTx, o codOrder, eventID string) error {
	return s.notify.Send(ctx, tx, notify.Email{Type: "cod_confirmation", To: o.email, Phone: o.phone, Name: o.first, Locale: o.locale,
		EventID: eventID, RelatedType: "order", RelatedID: o.id.String(), Link: s.storefront(ctx) + "/orders/" + o.token,
		ButtonPath: "orders/" + o.token, Vars: map[string]string{"order": o.name, "total": o.totalText()}})
}

// ConfirmCOD records the confirmation and releases the hold. by is
// "customer" or the staff member's name.
func (s *Service) confirmCOD(ctx context.Context, tx db.TenantTx, o codOrder, by string) error {
	if o.status != "pending" {
		if o.status == "confirmed" {
			return nil
		}
		return errs.Conflict("cod_not_pending", "This order doesn't need confirming.")
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET cod_status = 'confirmed', cod_confirmed_at = now(), cod_confirmed_by = $2 WHERE id = $1`, o.id, by); err != nil {
		return err
	}
	who := "The customer"
	if by != "customer" {
		who = by
	}
	if err := s.orders.ReleaseHoldsIn(ctx, tx, o.id, orders.HoldReasonAwaitingConfirmation, who+" confirmed this cash on delivery order."); err != nil {
		return err
	}
	if by == "customer" {
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "cod_confirmed", Permission: authz.OrdersView, Severity: "success",
			Title: "Order " + o.name + " confirmed by the customer", Vars: map[string]string{"order": o.name}})
	}
	return audit.Write(ctx, tx, audit.Entry{Action: "order.cod_confirmed", ResourceType: "order", ResourceID: o.id.String()})
}

func (s *Service) codByToken(r *http.Request) (features.Set, string, error) {
	set, on := s.on(r.Context(), features.CODConfirmation)
	if !on {
		return set, "", ErrOff
	}
	return set, chi.URLParam(r, "token"), nil
}

func (s *Service) httpCODConfirm(w http.ResponseWriter, r *http.Request) {
	_, token, err := s.codByToken(r)
	if err == nil {
		err = s.inStore(r.Context(), func(tx db.TenantTx) error {
			o, err := loadCOD(r.Context(), tx, "token = $1", token, true)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if o.cancelled {
				return errs.Conflict("cancelled", "This order was cancelled.")
			}
			return s.confirmCOD(system(r.Context(), "Customer"), tx, o, "customer")
		})
	}
	reply(w, r, http.StatusOK, map[string]string{"cod_status": "confirmed"}, err)
}

// httpCODDecline: the customer doesn't want the order after all (or never
// placed it): cancelled, stock back, staff told.
func (s *Service) httpCODDecline(w http.ResponseWriter, r *http.Request) {
	_, token, err := s.codByToken(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	ctx := r.Context()
	var o codOrder
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		o, err = loadCOD(ctx, tx, "token = $1", token, false)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err == nil && o.status != "pending" {
		err = errs.Conflict("cod_not_pending", "This order can't be cancelled here. Contact the store.")
	}
	if err == nil {
		err = s.declineCOD(system(ctx, "Customer"), o, "The customer cancelled this order instead of confirming it.")
	}
	reply(w, r, http.StatusOK, map[string]string{"cod_status": "declined"}, err)
}

func (s *Service) declineCOD(ctx context.Context, o codOrder, note string) error {
	if _, err := s.orders.Cancel(ctx, o.id, orders.CancelInput{Reason: "customer", Restock: true, NotifyCustomer: true, StaffNote: note}); err != nil &&
		!errors.Is(err, orders.ErrCancelled) {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE orders SET cod_status = 'declined' WHERE id = $1 AND cod_status = 'pending'`, o.id); err != nil {
			return err
		}
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "cod_declined", Permission: authz.OrdersView, Severity: "warning",
			Title: "Order " + o.name + " cancelled by the customer (cash on delivery)", Vars: map[string]string{"order": o.name}})
	})
}

// StaffConfirmCOD: staff confirmed by phone (admin).
func (s *Service) StaffConfirmCOD(ctx context.Context, orderID uuid.UUID) error {
	if err := authz.Require(ctx, authz.OrdersEdit); err != nil {
		return err
	}
	by := audit.ActorFrom(ctx).Name
	if by == "" {
		by = "Staff"
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := loadCOD(ctx, tx, "id = $1", orderID, true)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return s.confirmCOD(ctx, tx, o, by)
	})
}

// sweepCOD reminds once and, when the store wants, cancels orders nobody
// confirmed (job, per store).
func (s *Service) sweepCOD(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	var cancel []codOrder
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		set := s.set(ctx, tx)
		if !set.On(features.CODConfirmation) {
			return nil
		}
		remind, expire := set.Int(features.CODConfirmation, "reminder_hours"), set.Int(features.CODConfirmation, "auto_cancel_hours")
		rows, err := tx.Query(ctx, `SELECT id FROM orders WHERE cod_status = 'pending' AND cancelled_at IS NULL
			AND ((cod_reminded_at IS NULL AND $1 > 0 AND created_at < now() - make_interval(hours => $1))
			  OR ($2 > 0 AND created_at < now() - make_interval(hours => $2))) LIMIT 200`, int(remind), int(expire))
		if err != nil {
			return err
		}
		idList, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range idList {
			o, err := loadCOD(ctx, tx, "id = $1", id, true)
			if err != nil {
				return err
			}
			if expire > 0 && time.Since(o.created) > time.Duration(expire)*time.Hour {
				cancel = append(cancel, o)
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE orders SET cod_reminded_at = now() WHERE id = $1`, id); err != nil {
				return err
			}
			if err := s.askCOD(ctx, tx, o, "cod_reminder:"+id.String()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, o := range cancel {
		if err := s.declineCOD(system(ctx, "Sooquna"), o, "Cancelled automatically: the customer didn't confirm this cash on delivery order in time."); err != nil {
			s.log.WarnContext(ctx, "cod auto-cancel", "order", o.id, "error", err)
		}
	}
	return nil
}

// codPanel is the order page card while confirmation is pending (or done).
func (s *Service) codPanel(ctx context.Context, tx db.TenantTx, set features.Set, o orders.Order, v *account.Viewer) *account.Panel {
	if !set.On(features.CODConfirmation) || o.PaymentMethod != "cod" || o.CancelledAt != nil {
		return nil
	}
	status := o.CODStatus
	if status == "" || status == "declined" {
		return nil
	}
	data := map[string]any{"Status": status, "Token": o.Token, "Total": o.Total + " " + o.Currency}
	p := &account.Panel{Key: "cod", Title: t(v.Lang, "cod.title_"+status), Body: renderHTML("cod_panel.html", view{Lang: v.Lang, Data: data}), Order: 1}
	if status == "pending" {
		p.Tone = "warning"
	} else {
		p.Tone = "success"
		p.Order = 50
	}
	return p
}

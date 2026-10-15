package couriers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// fulfillmentStatus is what the order shows for a courier status.
func fulfillmentStatus(st Status) string {
	switch st {
	case StatusReturned:
		return "failure"
	case StatusCancelled, StatusNone:
		return ""
	case StatusInTransit, StatusOut, StatusAttempted, StatusDelivered, StatusFailure:
		return string(st)
	}
	return ""
}

// apply records tracking on a shipment and moves its fulfillment on (the
// customer is told about out-for-delivery and delivered).
func (s *Service) apply(ctx context.Context, storeID, id uuid.UUID, t Tracking) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	var r shipmentRow
	var changed bool
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		if r, err = s.loadRow(ctx, tx, id); err != nil {
			return err
		}
		events := mergeEvents(r.Events, t.Events)
		raw, _ := json.Marshal(events)
		status, fstatus := r.Status, r.ShipmentStatus
		switch t.Status {
		case StatusDelivered:
			status = "delivered"
		case StatusReturned:
			status = "returned"
		case StatusCancelled:
			status = "cancelled"
		case StatusFailure:
			status = "failed"
		case StatusNone, StatusInTransit, StatusOut, StatusAttempted: // still on its way
		}
		if f := fulfillmentStatus(t.Status); f != "" {
			fstatus = f
		}
		changed = fstatus != r.ShipmentStatus
		_, err = tx.Exec(ctx, `UPDATE shipments SET events = $2, status = $3, shipment_status = $4, polled_at = now(),
			finished_at = CASE WHEN $3 IN ('delivered', 'returned', 'cancelled', 'failed') THEN coalesce(finished_at, now()) END WHERE id = $1`,
			id, raw, status, fstatus)
		r.ShipmentStatus = fstatus
		return err
	})
	if err != nil || !changed || r.Status == "cancelled" {
		return err
	}
	return s.orders.CourierUpdate(ctx, r.OrderID, r.FulfillmentID, r.ShipmentStatus)
}

// mergeEvents adds new events, skipping ones already recorded.
func mergeEvents(have, add []Event) []Event {
	seen := map[string]bool{}
	key := func(e Event) string { return e.At.UTC().Format(time.RFC3339) + "|" + e.Code + "|" + e.Description }
	for _, e := range have {
		seen[key(e)] = true
	}
	out := append([]Event{}, have...)
	for _, e := range add {
		if !seen[key(e)] {
			seen[key(e)] = true
			out = append(out, e)
		}
	}
	if len(out) > 200 {
		out = out[len(out)-200:]
	}
	return out
}

// Refresh asks the courier for the latest tracking now (the order page).
func (s *Service) Refresh(ctx context.Context, id uuid.UUID) (ShipmentView, error) {
	if err := authz.Require(ctx, authz.OrdersFulfill); err != nil {
		return ShipmentView{}, err
	}
	var r shipmentRow
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		r, err = s.loadRow(ctx, tx, id)
		return err
	}); err != nil {
		return ShipmentView{}, err
	}
	if err := s.track(ctx, current(ctx).ID, r); err != nil {
		if errors.Is(err, ErrUnsupported) {
			return ShipmentView{}, errs.Invalid("tracking_pushed", s.carriers[r.Carrier].Info().Name+" sends tracking updates by itself; there's nothing to refresh.")
		}
		return ShipmentView{}, s.carrierErr(r.Carrier, err)
	}
	var out ShipmentView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = loadShipment(ctx, tx, id)
		return err
	})
	return out, err
}

func (s *Service) track(ctx context.Context, storeID uuid.UUID, r shipmentRow) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	g, ok := s.carriers[r.Carrier]
	if !ok {
		return ErrUnsupported
	}
	var c Creds
	var test bool
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		as, err := loadAccounts(ctx, tx)
		if err != nil {
			return err
		}
		a, ok := as[r.Carrier]
		if !ok || len(a.credsEnc) == 0 {
			return ErrUnsupported
		}
		test = testMode(ctx, a) || r.Test
		c, err = s.creds(storeID, a)
		return err
	})
	if err != nil {
		return err
	}
	t, err := g.Track(ctx, c, test, r.shipment())
	if err != nil {
		return err
	}
	return s.apply(ctx, storeID, r.ID, t)
}

// ---------- webhooks (API host) ----------

// WebhookRoutes mounts POST /hooks/carriers/{carrier}/{store_id}?key=…: the
// key we gave the courier when registering authenticates the call.
func (s *Service) WebhookRoutes(r chi.Router) {
	r.Post("/hooks/carriers/{carrier}/{store_id}", s.httpWebhook)
}

func (s *Service) httpWebhook(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "carrier")
	g, ok := s.carriers[name]
	wh, hooks := g.(webhooker)
	storeID, err := uuid.Parse(chi.URLParam(r, "store_id"))
	if !ok || !hooks || err != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		httpx.WriteError(w, r, errs.Invalid("bad_body", "Unreadable body."))
		return
	}
	ctx := r.Context()
	var a account
	var found bool
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		as, err := loadAccounts(ctx, tx)
		a, found = as[name]
		return err
	})
	if !found || !webhookKeyOK(a, r.URL.Query().Get("key")) {
		httpx.WriteError(w, r, errs.Forbidden("bad_key", "Unknown webhook."))
		return
	}
	c, _ := s.creds(storeID, a)
	ref, t, err := wh.Webhook(c, r.Header, raw)
	if err != nil {
		httpx.WriteError(w, r, errs.Invalid("bad_body", "Not a tracking update."))
		return
	}
	var id uuid.UUID
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT id FROM shipments WHERE carrier = $1 AND (external_ref = $2 OR tracking_number = $2)
			ORDER BY created_at DESC LIMIT 1`, name, ref).Scan(&id)
	})
	if noRows(err) {
		w.WriteHeader(http.StatusOK) // not a label bought here
		return
	}
	if err == nil {
		err = s.apply(ctx, storeID, id, t)
	}
	if err != nil {
		s.log.WarnContext(ctx, "courier webhook", "carrier", name, "store_id", storeID, "error", err)
		httpx.WriteError(w, r, err) // the courier retries
		return
	}
	w.WriteHeader(http.StatusOK)
}

// ---------- polling ----------

type TrackArgs struct{}

func (TrackArgs) Kind() string { return "couriers.track" }

// TrackWorker polls couriers without tracking webhooks: active shipments
// every 2 hours, backing off for older ones, until 30 days after booking.
type TrackWorker struct {
	river.WorkerDefaults[TrackArgs]
	Couriers *Service
	Pool     *pgxpool.Pool // sooquna_platform
	Log      *slog.Logger
}

func (w *TrackWorker) Work(ctx context.Context, _ *river.Job[TrackArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id, id FROM shipments
		WHERE status IN ('active', 'label_pending') AND carrier <> 'nbox' AND created_at > now() - interval '30 days'
		  AND (polled_at IS NULL OR polled_at < now() - CASE WHEN created_at > now() - interval '7 days' THEN interval '2 hours' ELSE interval '8 hours' END)
		ORDER BY polled_at NULLS FIRST LIMIT 200`)
	if err != nil {
		return err
	}
	type due struct{ store, id uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.store, &d.id)
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		var r shipmentRow
		if err := w.Couriers.tdb.WithStore(ctx, d.store, func(tx db.TenantTx) error {
			var err error
			r, err = w.Couriers.loadRow(ctx, tx, d.id)
			return err
		}); err != nil {
			continue
		}
		if err := w.Couriers.track(ctx, d.store, r); err != nil {
			w.Log.WarnContext(ctx, "courier tracking failed", "store_id", d.store, "shipment_id", d.id, "error", err)
			_ = w.Couriers.tdb.WithStore(ctx, d.store, func(tx db.TenantTx) error {
				_, err := tx.Exec(ctx, `UPDATE shipments SET polled_at = now() WHERE id = $1`, d.id)
				return err
			})
		}
	}
	return nil
}

func TrackJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(30*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return TrackArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

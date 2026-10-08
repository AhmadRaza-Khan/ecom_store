package payments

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

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

// StoreRoutes mounts Settings > Payments. Changes need settings.payments and
// a recent sign-in (step-up, specs 03 §4); reading is checked in the service.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/payments/providers", authz.Decl{AnyMember: true}, s.httpProviders)
	rt.Put("/payments/providers/skipcash", authz.Decl{Permission: authz.SettingsPayments}, s.httpUpdateSkipCash)
	rt.Post("/payments/providers/skipcash/test", authz.Decl{Permission: authz.SettingsPayments, NoAudit: true, Why: "read-only connection check"},
		s.httpTestSkipCash)
	rt.Put("/payments/providers/cod", authz.Decl{Permission: authz.SettingsPayments}, s.httpUpdateCOD)
}

func (s *Service) httpProviders(w http.ResponseWriter, r *http.Request) {
	out, err := s.Providers(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Service) httpUpdateSkipCash(w http.ResponseWriter, r *http.Request) {
	var in SkipCashInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.UpdateSkipCash(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpTestSkipCash(w http.ResponseWriter, r *http.Request) {
	if err := s.TestSkipCash(r.Context()); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Service) httpUpdateCOD(w http.ResponseWriter, r *http.Request) {
	var in CODInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.UpdateCOD(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// ---------- the buyer's return (store domain) ----------

// StorefrontRoutes mounts the SkipCash return URL. The merchant sets it in
// the SkipCash portal; SkipCash appends ?id={payment id}. Only the id is
// used: the status in the URL can be altered by the shopper.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Get("/payments/skipcash/return", s.httpSkipCashReturn)
}

func (s *Service) httpSkipCashReturn(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("id")
	if _, err := uuid.Parse(ref); err != nil {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	token, state, err := s.Confirm(r.Context(), current(r.Context()).ID, ref)
	if token == "" {
		if err != nil {
			s.log.WarnContext(r.Context(), "skipcash return", "error", err)
		}
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case err == nil && state == "paid":
		http.Redirect(w, r, "/checkouts/"+token+"/thank-you", http.StatusSeeOther) //nolint:gosec // token comes from our payment attempt
	case err == nil && state == "failed":
		http.Redirect(w, r, "/checkouts/"+token+"?payment=failed", http.StatusSeeOther) //nolint:gosec // as above
	default: // still pending (or SkipCash unreachable): the job finishes it
		http.Redirect(w, r, "/checkouts/"+token+"?payment=pending", http.StatusSeeOther) //nolint:gosec // as above
	}
}

// ---------- webhooks (API host) ----------

// WebhookRoutes mounts POST /hooks/payments/{provider}/{store_id}: stored
// raw first, then the payment is re-checked with the gateway. Always fast,
// always 200 for well-formed requests (the gateway retries otherwise).
func (s *Service) WebhookRoutes(r chi.Router) {
	r.Post("/hooks/payments/skipcash/{store_id}", s.httpSkipCashWebhook)
}

func (s *Service) httpSkipCashWebhook(w http.ResponseWriter, r *http.Request) {
	storeID, err := uuid.Parse(chi.URLParam(r, "store_id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		httpx.WriteError(w, r, errs.Invalid("bad_body", "Unreadable body."))
		return
	}
	var ev SkipCashWebhook
	if err := json.Unmarshal(raw, &ev); err != nil || ev.PaymentID == "" {
		httpx.WriteError(w, r, errs.Invalid("bad_body", "Not a SkipCash webhook."))
		return
	}
	ctx := r.Context()
	sigOK := false
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		if creds, err := s.skipCashCreds(storeID, ps[ProviderSkipCash]); err == nil {
			sigOK = ev.Verify(creds.WebhookKey, r.Header.Get("Authorization"))
		}
		return nil
	})
	eventID := ev.PaymentID + ":" + ev.StatusID.String()
	var logID uuid.UUID
	err = s.pool.QueryRow(ctx, `INSERT INTO gateway_webhook_events (id, store_id, provider, event_id, signature_ok, payload)
		VALUES ($1, $2, 'skipcash', $3, $4, $5) ON CONFLICT (provider, event_id) DO NOTHING RETURNING id`,
		ids.New(), storeID, eventID, sigOK, raw).Scan(&logID)
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(http.StatusOK) // a duplicate delivery: already handled
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	_, _, cerr := s.Confirm(ctx, storeID, ev.PaymentID)
	var msg *string
	if cerr != nil {
		m := cerr.Error()
		msg = &m
	}
	_, _ = s.pool.Exec(ctx, `UPDATE gateway_webhook_events SET processed_at = now(), error = $2 WHERE id = $1`, logID, msg)
	w.WriteHeader(http.StatusOK)
}

// ---------- reconciliation ----------

type ReconcileArgs struct{}

func (ReconcileArgs) Kind() string { return "payments.reconcile" }

// ReconcileWorker polls card payments that are still pending (no return, no
// webhook yet) until they settle or expire.
type ReconcileWorker struct {
	river.WorkerDefaults[ReconcileArgs]
	Payments *Service
	Pool     *pgxpool.Pool // ecom_platform
	Log      *slog.Logger
}

func (w *ReconcileWorker) Work(ctx context.Context, _ *river.Job[ReconcileArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id, gateway_ref, created_at FROM payment_attempts
		WHERE status = 'pending' AND method <> 'cod' AND gateway_ref IS NOT NULL AND created_at < now() - interval '2 minutes'
		ORDER BY created_at LIMIT 200`)
	if err != nil {
		return err
	}
	type pending struct {
		store uuid.UUID
		ref   string
		at    time.Time
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pending, error) {
		var p pending
		return p, r.Scan(&p.store, &p.ref, &p.at)
	})
	if err != nil {
		return err
	}
	for _, p := range list {
		if err := w.Payments.Reconcile(ctx, p.store, p.ref, p.at); err != nil {
			w.Log.WarnContext(ctx, "payment reconciliation failed", "store_id", p.store, "ref", p.ref, "error", err)
		}
	}
	_, err = w.Pool.Exec(ctx, `DELETE FROM gateway_webhook_events WHERE created_at < now() - interval '90 days'`)
	return err
}

func ReconcileJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(2*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return ReconcileArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

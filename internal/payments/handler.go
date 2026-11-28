package payments

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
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
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// StoreRoutes mounts Settings > Payments. Changes need settings.payments and
// a recent sign-in (step-up, specs 03 §4); reading is checked in the service.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/payments/providers", authz.Decl{AnyMember: true}, s.httpProviders)
	rt.Put("/payments/providers/{provider}", authz.Decl{Permission: authz.SettingsPayments}, s.httpUpdateProvider)
	rt.Post("/payments/providers/{provider}/test", authz.Decl{Permission: authz.SettingsPayments, NoAudit: true, Why: "read-only connection check"},
		s.httpTestProvider)
}

func (s *Service) httpProviders(w http.ResponseWriter, r *http.Request) {
	out, err := s.Providers(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Service) httpUpdateProvider(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "provider")
	var out ProviderView
	var err error
	switch name {
	case ProviderCOD:
		var in CODInput
		if err = httpx.DecodeJSON(w, r, &in, 16<<10); err == nil {
			out, err = s.UpdateCOD(r.Context(), in)
		}
	case ProviderBank, ProviderManual:
		var in ManualInput
		if err = httpx.DecodeJSON(w, r, &in, 16<<10); err == nil {
			out, err = s.UpdateManual(r.Context(), name, in)
		}
	default:
		// {enabled, test_mode, version, credentials: {…}}; a credential may
		// also come at the top level ({"client_id": …}).
		var raw map[string]json.RawMessage
		if err = httpx.DecodeJSON(w, r, &raw, 16<<10); err == nil {
			in := GatewayInput{Credentials: map[string]string{}}
			for k, v := range raw {
				switch k {
				case "enabled":
					_ = json.Unmarshal(v, &in.Enabled)
				case "test_mode":
					_ = json.Unmarshal(v, &in.TestMode)
				case "version":
					_ = json.Unmarshal(v, &in.Version)
				case "credentials":
					_ = json.Unmarshal(v, &in.Credentials)
				case "account_type":
					_ = json.Unmarshal(v, &in.AccountType)
				default:
					var str string
					if json.Unmarshal(v, &str) == nil && in.Credentials[k] == "" {
						in.Credentials[k] = str
					}
				}
			}
			out, err = s.UpdateGateway(r.Context(), name, in)
		}
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpTestProvider(w http.ResponseWriter, r *http.Request) {
	if err := s.TestGateway(r.Context(), chi.URLParam(r, "provider")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------- the buyer's return (store domain) ----------

// StorefrontRoutes mounts the providers' return URLs and the page that
// posts Sadad's signed form.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Get("/payments/{provider}/return", s.httpReturn)
	r.Post("/payments/{provider}/return", s.httpReturn) // Sadad posts its signed result
	r.Get("/payments/{provider}/pay/{attempt}", s.httpPayForm)
}

// httpReturn: the buyer is back from the provider. What the URL says about
// the payment is never trusted: the provider is asked (or its signed post
// is checked).
func (s *Service) httpReturn(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "provider")
	g, ok := s.gateways[name]
	if !ok {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	ctx := r.Context()
	storeID := current(ctx).ID
	w.Header().Set("Cache-Control", "no-store")
	var ref string
	var verified *StatusResult
	if rt, ok := g.(returner); ok {
		ref, verified = rt.ReturnRef(r, func() (Creds, bool) {
			var c Creds
			err := s.inStore(ctx, func(tx db.TenantTx) error {
				ps, err := loadProviders(ctx, tx)
				if err != nil {
					return err
				}
				c, err = s.creds(ctx, storeID, ps[name])
				return err
			})
			return c, err == nil
		})
	}
	attempt, _ := uuid.Parse(r.URL.Query().Get("attempt"))
	if r.URL.Query().Get("cancel") == "1" && attempt != uuid.Nil && ref == "" {
		token, err := s.Cancelled(ctx, storeID, name, attempt)
		if err != nil || token == "" {
			http.Redirect(w, r, "/cart", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, backTo(token, "failed"), http.StatusSeeOther) //nolint:gosec // a path on this host, from our payment attempt
		return
	}
	if ref == "" && attempt != uuid.Nil { // no reference on the way back: the attempt has it
		_ = s.inStore(ctx, func(tx db.TenantTx) error {
			a, err := findAttempt(ctx, tx, `provider = $1 AND id = $2`, name, attempt)
			ref = a.Ref
			return err
		})
	}
	if ref == "" {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	token, state, err := s.Confirm(ctx, storeID, name, ref, verified)
	if token == "" {
		if err != nil {
			s.log.WarnContext(ctx, "payment return", "provider", name, "error", err)
		}
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	switch {
	case err == nil && state == "paid":
		http.Redirect(w, r, backTo(token, "paid"), http.StatusSeeOther) //nolint:gosec // a path on this host, from our payment attempt
	case err == nil && state == "failed":
		http.Redirect(w, r, backTo(token, "failed"), http.StatusSeeOther) //nolint:gosec // a path on this host, from our payment attempt
	default: // still pending (or the provider unreachable): the job finishes it
		http.Redirect(w, r, backTo(token, "pending"), http.StatusSeeOther) //nolint:gosec // a path on this host, from our payment attempt
	}
}

// backTo is the page a buyer returns to: the checkout, the draft's
// payment link (tokens "inv_…"), or the order they changed ("chg_…").
func backTo(token, state string) string {
	if t, ok := strings.CutPrefix(token, "chg_"); ok {
		return "/orders/" + url.PathEscape(t) + "?payment=" + state
	}
	if t, ok := strings.CutPrefix(token, "bal_"); ok {
		return "/orders/" + url.PathEscape(t) + "?payment=" + state
	}
	if t, ok := strings.CutPrefix(token, "ppo_"); ok { // a post-purchase offer
		switch state {
		case "paid":
			return "/checkouts/" + url.PathEscape(t) + "/thank-you"
		case "failed":
			return "/checkouts/" + url.PathEscape(t) + "/thank-you?offer=payment_failed"
		}
		return "/checkouts/" + url.PathEscape(t) + "/offer" // confirming
	}
	if strings.HasPrefix(token, "inv_") {
		return "/invoices/" + url.PathEscape(token) + "?payment=" + state
	}
	if state == "paid" {
		return "/checkouts/" + url.PathEscape(token) + "/thank-you"
	}
	return "/checkouts/" + url.PathEscape(token) + "?payment=" + state
}

var payFormPage = template.Must(template.New("pay").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex">
<title>Redirecting to payment…</title>
<style>body{font:16px/1.5 system-ui,sans-serif;display:grid;place-items:center;min-height:90vh;color:#333;margin:0}button{font:inherit;padding:.6em 1.2em}</style>
</head><body>
<form id="pay" method="post" action="{{.Action}}">
{{range $k, $v := .Fields}}<input type="hidden" name="{{$k}}" value="{{$v}}">
{{end}}<p>Redirecting to the payment page…</p><noscript><button type="submit">Continue to payment</button></noscript>
</form>
<script nonce="{{.Nonce}}">document.getElementById("pay").submit()</script>
</body></html>`))

// httpPayForm posts a provider's signed form (Sadad) from the buyer's
// browser. Only a pending attempt's form is shown, never twice settled.
func (s *Service) httpPayForm(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "provider")
	id, err := uuid.Parse(chi.URLParam(r, "attempt"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	var form PostForm
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var raw []byte
		var status string
		if err := tx.QueryRow(ctx, `SELECT status, gateway_session FROM payment_attempts WHERE provider = $1 AND id = $2 AND order_id IS NULL`,
			name, id).Scan(&status, &raw); err != nil {
			return err
		}
		if status != "pending" {
			return errs.NotFound("not_found", "Not found.")
		}
		var sess struct {
			Form PostForm `json:"form"`
		}
		if err := json.Unmarshal(raw, &sess); err != nil || sess.Form.Action == "" {
			return errs.NotFound("not_found", "Not found.")
		}
		form = sess.Form
		return nil
	})
	if err != nil {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	u, err := url.Parse(form.Action)
	if err != nil || u.Scheme != "https" {
		http.NotFound(w, r)
		return
	}
	nonce := ids.New().String()
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'nonce-"+nonce+"'; form-action https://"+u.Host+
		"; frame-ancestors 'none'; base-uri 'none'")
	h.Set("Content-Type", "text/html; charset=utf-8")
	_ = payFormPage.Execute(w, map[string]any{"Action": form.Action, "Fields": form.Fields, "Nonce": nonce})
}

// ---------- webhooks (API host) ----------

// WebhookRoutes mounts POST /hooks/payments/{provider}/{store_id}: stored
// raw first, then the payment is re-checked with the provider. Always fast,
// always 200 for well-formed requests (providers retry otherwise).
func (s *Service) WebhookRoutes(r chi.Router) {
	r.Post("/hooks/payments/{provider}/{store_id}", s.httpWebhook)
}

func (s *Service) httpWebhook(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "provider")
	g, ok := s.gateways[name]
	wh, hooks := g.(webhooker)
	storeID, err := uuid.Parse(chi.URLParam(r, "store_id"))
	if !ok || !hooks || err != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		httpx.WriteError(w, r, errs.Invalid("bad_body", "Unreadable body."))
		return
	}
	ctx := r.Context()
	var creds Creds
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		sctx, err := s.forStore(ctx, storeID)
		if err != nil {
			return err
		}
		creds, err = s.creds(sctx, storeID, ps[name])
		return err
	})
	ev, err := wh.Webhook(creds, r.Header, raw)
	if err != nil {
		httpx.WriteError(w, r, errs.Invalid("bad_body", "Not a payment notification."))
		return
	}
	payload := raw
	if !json.Valid(payload) { // a form post: kept as text
		payload, _ = json.Marshal(map[string]string{"body": string(raw)})
	}
	var logID uuid.UUID
	err = s.pool.QueryRow(ctx, `INSERT INTO gateway_webhook_events (id, store_id, provider, event_id, signature_ok, payload)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (provider, event_id) DO NOTHING RETURNING id`,
		ids.New(), storeID, name, ev.EventID, ev.SigOK, payload).Scan(&logID)
	if errors.Is(err, pgx.ErrNoRows) {
		s.ack(w, name) // a duplicate delivery: already handled
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var verified *StatusResult
	if ev.SigOK {
		verified = ev.Verified
	}
	_, _, cerr := s.Confirm(ctx, storeID, name, ev.Ref, verified)
	var msg *string
	if cerr != nil {
		m := cerr.Error()
		msg = &m
	}
	_, _ = s.pool.Exec(ctx, `UPDATE gateway_webhook_events SET processed_at = now(), error = $2 WHERE id = $1`, logID, msg)
	s.ack(w, name)
}

// ack answers a webhook the way the provider expects.
func (s *Service) ack(w http.ResponseWriter, name string) {
	if name == ProviderSadad {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "success"})
		return
	}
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
	Pool     *pgxpool.Pool // sooquna_platform
	Log      *slog.Logger
}

func (w *ReconcileWorker) Work(ctx context.Context, _ *river.Job[ReconcileArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id, provider, gateway_ref, created_at FROM payment_attempts
		WHERE status = 'pending' AND method IN ('card', 'pay_later') AND gateway_ref IS NOT NULL AND created_at < now() - interval '2 minutes'
		ORDER BY created_at LIMIT 200`)
	if err != nil {
		return err
	}
	type pending struct {
		store    uuid.UUID
		provider string
		ref      string
		at       time.Time
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pending, error) {
		var p pending
		return p, r.Scan(&p.store, &p.provider, &p.ref, &p.at)
	})
	if err != nil {
		return err
	}
	for _, p := range list {
		if err := w.Payments.Reconcile(ctx, p.store, p.provider, p.ref, p.at); err != nil {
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

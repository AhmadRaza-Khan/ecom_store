package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/notify/notifydb"
	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/mailer"
)

// SendWorker renders and delivers queued messages. A provider outage leaves
// messages queued and retried; the message row guarantees no duplicates.
type SendWorker struct {
	river.WorkerDefaults[SendArgs]
	Notify   *Service
	Mailer   mailer.Mailer
	Provider string
}

func (w *SendWorker) Work(ctx context.Context, job *river.Job[SendArgs]) error {
	s, a := w.Notify, job.Args
	var msg notifydb.Message
	err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		var err error
		msg, err = notifydb.New(tx).GetMessage(ctx, a.MessageID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if msg.Status != notifydb.MessageStatusQueued {
		return nil // already handled (retry after success)
	}
	setStatus := func(st notifydb.MessageStatus, reason string) error {
		return s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
			return notifydb.New(tx).SetMessageStatus(ctx, notifydb.SetMessageStatusParams{ID: msg.ID, Status: st, Error: &reason})
		})
	}

	suppressed, err := notifydb.New(s.platform).IsSuppressed(ctx, notifydb.IsSuppressedParams{StoreID: &a.ID, Address: msg.Recipient})
	if err != nil {
		return err
	}
	if suppressed {
		return setStatus(notifydb.MessageStatusSuppressed, "address is on the suppression list")
	}
	info, err := s.info(ctx, a.ID)
	if err != nil {
		return err
	}
	m, err := Render(a, info)
	if err != nil {
		s.log.ErrorContext(ctx, "notification template failed", slog.String("type", a.Type), slog.Any("error", err))
		return setStatus(notifydb.MessageStatusFailed, err.Error())
	}
	m.To = msg.Recipient
	providerID, err := w.Mailer.Send(ctx, m)
	if err != nil {
		if errors.Is(err, mailer.ErrPermanent) {
			_ = setStatus(notifydb.MessageStatusFailed, err.Error())
			return river.JobCancel(err)
		}
		return err
	}
	return s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		return notifydb.New(tx).MarkMessageSent(ctx, notifydb.MarkMessageSentParams{ID: msg.ID, Provider: w.Provider, ProviderID: &providerID})
	})
}

// ---------- SMTP2GO webhooks ----------

// WebhookHandler receives SMTP2GO delivery events at /hooks/smtp2go/{token}.
// The secret token in the path authenticates SMTP2GO (configured in its
// webhook settings); hard bounces and spam complaints suppress the address.
type WebhookHandler struct {
	Notify *Service
	Token  string
	Log    *slog.Logger
}

type smtp2goEvent struct {
	Event      string `json:"event"`
	EmailID    string `json:"email_id"`
	Rcpt       string `json:"rcpt"`
	BounceType string `json:"bounce"` // "hard" | "soft"
	Context    string `json:"context"`
}

func (h *WebhookHandler) Routes(r chi.Router) {
	r.Post("/hooks/smtp2go/{token}", h.serve)
}

func (h *WebhookHandler) serve(w http.ResponseWriter, r *http.Request) {
	if h.Token == "" || !crypto.Equal([]byte(chi.URLParam(r, "token")), []byte(h.Token)) {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var evs []smtp2goEvent
	if json.Unmarshal(raw, &evs) != nil { // SMTP2GO posts one event or a batch
		var one smtp2goEvent
		if err := json.Unmarshal(raw, &one); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		evs = []smtp2goEvent{one}
	}
	for _, e := range evs {
		if err := h.Notify.applyProviderEvent(r.Context(), e); err != nil {
			h.Log.WarnContext(r.Context(), "smtp2go webhook event failed", slog.String("event", e.Event), slog.Any("error", err))
			http.Error(w, "retry", http.StatusInternalServerError) // SMTP2GO retries
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Service) applyProviderEvent(ctx context.Context, e smtp2goEvent) error {
	if e.EmailID == "" {
		return nil
	}
	ref, err := notifydb.New(s.tdb.Pool()).MessageByProviderID(ctx, e.EmailID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // not ours (account emails are not logged per store)
	}
	if err != nil {
		return err
	}
	var status notifydb.MessageStatus
	var reason string
	switch strings.ToLower(e.Event) {
	case "delivered":
		status = notifydb.MessageStatusDelivered
	case "bounce":
		status, reason = notifydb.MessageStatusBounced, "bounce: "+e.BounceType+" "+e.Context
	case "spam":
		status, reason = notifydb.MessageStatusComplained, "marked as spam by the recipient"
	default:
		return nil // processed, opened, clicked: not tracked
	}
	if err := s.tdb.WithStore(ctx, ref.StoreID, func(tx db.TenantTx) error {
		return notifydb.New(tx).SetMessageStatus(ctx, notifydb.SetMessageStatusParams{ID: ref.ID, Status: status, Error: &reason})
	}); err != nil {
		return err
	}
	// Hard bounces suppress for this store; complaints for every store (specs 23 §5).
	var storeScope *uuid.UUID
	suppress := ""
	switch {
	case status == notifydb.MessageStatusBounced && strings.EqualFold(e.BounceType, "hard"):
		storeScope, suppress = &ref.StoreID, "hard_bounce"
	case status == notifydb.MessageStatusComplained:
		suppress = "complaint"
	}
	if suppress == "" {
		return nil
	}
	return notifydb.New(s.platform).InsertSuppression(ctx, notifydb.InsertSuppressionParams{
		ID: ids.New(), StoreID: storeScope, Address: ref.Recipient, Reason: suppress})
}

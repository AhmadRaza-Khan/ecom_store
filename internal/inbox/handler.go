package inbox

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts the inbox under /stores/{id}.
func (s *Service) StoreRoutes(rt *authz.Router) {
	view := authz.Decl{Permission: authz.InboxView}
	reply := authz.Decl{Permission: authz.InboxReply}
	quiet := authz.Decl{Permission: authz.InboxView, NoAudit: true, Why: "read state and typing presence, not store data"}
	rt.Get("/inbox/conversations", view, s.httpList)
	rt.Get("/inbox/conversations/{id}", view, s.httpGet)
	rt.Patch("/inbox/conversations/{id}", reply, s.httpUpdate)
	rt.Get("/inbox/conversations/{id}/messages", view, s.httpMessages)
	rt.Post("/inbox/conversations/{id}/messages", reply, s.httpSend)
	rt.Post("/inbox/conversations/{id}/messages/{message_id}/retry", reply, s.httpRetry)
	rt.Get("/inbox/conversations/{id}/context", view, s.httpContext)
	rt.Post("/inbox/conversations/{id}/read", quiet, s.httpRead)
	rt.Post("/inbox/conversations/{id}/typing", quiet, s.httpTyping)
	rt.Get("/inbox/agents", view, s.httpAgents)
	rt.Get("/inbox/quick-replies", view, s.httpQuickReplies)
	rt.Post("/inbox/quick-replies", reply, s.httpCreateQuickReply)
	rt.Put("/inbox/quick-replies/{id}", reply, s.httpUpdateQuickReply)
	rt.Delete("/inbox/quick-replies/{id}", reply, s.httpDeleteQuickReply)
	rt.Get("/inbox/settings", view, s.httpSettings)
	rt.Put("/inbox/settings", authz.Decl{Permission: authz.SettingsNotifications}, s.httpSaveSettings)
	rt.Get("/inbox/status", view, s.httpStatus)
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var in T
	err := httpx.DecodeJSON(w, r, &in, 64<<10)
	return in, err
}

func pathID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	p, err := s.List(r.Context(), Filter{Status: q.Get("status"), Assigned: q.Get("assigned"), Label: q.Get("label"), Query: q.Get("q"),
		After: q.Get("after"), Limit: limit})
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	c, err := s.Get(r.Context(), id)
	respond(w, r, http.StatusOK, c, err)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[Update](w, r)
	var c Conversation
	if err == nil {
		c, err = s.UpdateConversation(r.Context(), id, in)
	}
	respond(w, r, http.StatusOK, c, err)
}

func (s *Service) httpMessages(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	var before *time.Time
	if b := r.URL.Query().Get("before"); b != "" {
		t, err := time.Parse(time.RFC3339Nano, b)
		if err != nil {
			respond(w, r, 0, nil, errs.Invalid("invalid_before", "before is an RFC 3339 time."))
			return
		}
		before = &t
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ms, err := s.Messages(r.Context(), id, before, limit)
	respond(w, r, http.StatusOK, map[string]any{"data": ms}, err)
}

func (s *Service) httpSend(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[SendInput](w, r)
	var m Message
	if err == nil {
		m, err = s.Send(r.Context(), id, in)
	}
	respond(w, r, http.StatusCreated, m, err)
}

func (s *Service) httpRetry(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	mid, err := pathID(r, "message_id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	m, err := s.Retry(r.Context(), id, mid)
	respond(w, r, http.StatusOK, m, err)
}

func (s *Service) httpContext(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	v, err := s.Context(r.Context(), id)
	respond(w, r, http.StatusOK, v, err)
}

func (s *Service) httpRead(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err == nil {
		err = s.MarkRead(r.Context(), id)
	}
	respond(w, r, 0, nil, err)
}

// httpTyping tells the other staff with the conversation open that this
// one is writing (best effort, no storage).
func (s *Service) httpTyping(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err == nil {
		err = s.Typing(r.Context(), id)
	}
	respond(w, r, 0, nil, err)
}

// Typing announces that the caller is writing in a conversation.
func (s *Service) Typing(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.InboxReply); err != nil {
		return err
	}
	e, _ := authz.FromContext(ctx)
	s.publish(ctx, current(ctx).ID, "inbox.typing", map[string]any{"conversation_id": id, "user_id": e.UserID, "name": e.ActorName,
		"until": s.now().Add(6 * time.Second)})
	return nil
}

func (s *Service) httpAgents(w http.ResponseWriter, r *http.Request) {
	a, err := s.Agents(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": a}, err)
}

func (s *Service) httpQuickReplies(w http.ResponseWriter, r *http.Request) {
	q, err := s.QuickReplies(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": q}, err)
}

func (s *Service) httpCreateQuickReply(w http.ResponseWriter, r *http.Request) {
	in, err := decode[QuickReply](w, r)
	var q QuickReply
	if err == nil {
		q, err = s.SaveQuickReply(r.Context(), nil, in)
	}
	respond(w, r, http.StatusCreated, q, err)
}

func (s *Service) httpUpdateQuickReply(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[QuickReply](w, r)
	var q QuickReply
	if err == nil {
		q, err = s.SaveQuickReply(r.Context(), &id, in)
	}
	respond(w, r, http.StatusOK, q, err)
}

func (s *Service) httpDeleteQuickReply(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err == nil {
		err = s.DeleteQuickReply(r.Context(), id)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.Settings(r.Context())
	respond(w, r, http.StatusOK, st, err)
}

func (s *Service) httpSaveSettings(w http.ResponseWriter, r *http.Request) {
	in, err := decode[Settings](w, r)
	var st Settings
	if err == nil {
		st, err = s.SaveSettings(r.Context(), in)
	}
	respond(w, r, http.StatusOK, st, err)
}

// Status tells the inbox page what's set up: the feature switch and the
// WhatsApp number.
type Status struct {
	Enabled      bool   `json:"enabled"`
	Connected    bool   `json:"connected"`
	DisplayPhone string `json:"display_phone"`
}

func (s *Service) httpStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.Status(r.Context())
	respond(w, r, http.StatusOK, st, err)
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return Status{}, err
	}
	var st Status
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if st.Enabled, err = s.on(ctx, tx); err != nil {
			return err
		}
		st.Connected, st.DisplayPhone, err = s.send.WhatsAppReady(ctx, tx)
		return err
	})
	return st, err
}

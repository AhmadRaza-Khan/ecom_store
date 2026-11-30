package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/theme"
)

// StoreRoutes mounts the AI Builder under /admin/v1/stores/{store_id}/ai.
// Staff with ai.use may use the AI (specs-v2/54); what it may change follows
// their own permissions (every tool calls the owning service as them).
func (s *Service) StoreRoutes(rt *authz.Router) {
	member := authz.Decl{Permission: authz.AIUse}
	read := authz.Decl{Permission: authz.AIUse, NoAudit: true, Why: "read-only AI views"}
	respond := func(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, status, v)
	}
	idParam := func(r *http.Request, name string) (uuid.UUID, error) {
		id, err := uuid.Parse(chi.URLParam(r, name))
		if err != nil {
			return id, errs.NotFound("not_found", "Not found.")
		}
		return id, nil
	}

	s.assistRoutes(rt, respond, idParam)
	// Status is open to every member: the admin hides AI entry points by it.
	rt.Get("/ai/status", authz.Decl{AnyMember: true, NoAudit: true, Why: "whether AI is available"}, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Status(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Get("/ai/credits", read, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Credits(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Get("/ai/suggestions", read, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Suggestions(r.Context())
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Get("/ai/sessions", read, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var out []Session
		err := s.inStore(ctx, func(tx db.TenantTx) error {
			var err error
			out, err = listSessions(ctx, tx, audit.ActorFrom(ctx).ID, 30)
			return err
		})
		if out == nil {
			out = []Session{}
		}
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Post("/ai/sessions", member, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ThemeID *uuid.UUID `json:"theme_id"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 1<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.NewSession(r.Context(), in.ThemeID)
		respond(w, r, http.StatusCreated, out, err)
	})
	rt.Get("/ai/sessions/{id}", read, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Conversation(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/ai/sessions/{id}/messages", member, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in SendInput
		if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ip := ""
		if a := audit.ActorFrom(r.Context()).IP; a.IsValid() {
			ip = a.String()
		}
		out, err := s.Send(r.Context(), id, in, ip)
		status := http.StatusCreated
		if out.Job == nil {
			status = http.StatusOK // an estimate to confirm
		}
		respond(w, r, status, out, err)
	})
	rt.Post("/ai/jobs/{id}/stop", member, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if err := s.Stop(r.Context(), id); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	rt.Post("/ai/jobs/{id}/feedback", member, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in struct {
			Rating  int    `json:"rating"`
			Comment string `json:"comment"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if err := s.Feedback(r.Context(), id, in.Rating, in.Comment); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	rt.Post("/ai/jobs/{id}/ticket", authz.Decl{Permission: authz.AIUse, NoAudit: true, Why: "short-lived read credential"}, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ctx := r.Context()
		actor := audit.ActorFrom(ctx)
		err = s.inStore(ctx, func(tx db.TenantTx) error {
			j, err := getJob(ctx, tx, id, false)
			if err != nil {
				return err
			}
			_, err = getSession(ctx, tx, j.SessionID, actor.ID, false)
			return err
		})
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		t, err := s.newTicket(ctx, id, actor.ID)
		respond(w, r, http.StatusOK, map[string]any{"ticket": t, "expires_in": int(ticketTTL.Seconds())}, err)
	})

	rt.Get("/ai/changesets/{id}", read, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Changeset(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/ai/changesets/{id}/validate", authz.Decl{AnyMember: true, NoAudit: true, Why: "read-only check of the changes"}, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		issues, err := s.Validate(r.Context(), id)
		if issues == nil {
			issues = []validate.Issue{}
		}
		respond(w, r, http.StatusOK, map[string]any{"issues": issues, "errors": len(validate.Errors(issues))}, err)
	})
	rt.Post("/ai/changesets/{id}/review", member, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in struct {
			ItemIDs  []uuid.UUID `json:"item_ids"`
			Accepted bool        `json:"accepted"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.SetAccepted(r.Context(), id, in.ItemIDs, in.Accepted)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/ai/changesets/{id}/apply", member, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in ApplyInput
		if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Apply(r.Context(), id, in)
		if err == nil && len(out.Conflicts) > 0 {
			httpx.WriteJSON(w, http.StatusConflict, out)
			return
		}
		if err != nil && len(out.Issues) > 0 {
			httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"code": "ai_changeset_invalid", "detail": errs.As(err).Message, "issues": out.Issues})
			return
		}
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/ai/changesets/{id}/discard", member, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Discard(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/ai/changesets/{id}/undo", member, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Undo(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})
}

// PublicRoutes mounts the ticket-authenticated job stream (EventSource).
func (s *Service) PublicRoutes(rt *authz.Router) {
	rt.Get("/stores/{store_id}/ai/jobs/{job_id}/stream", authz.Decl{Public: true}, s.httpStream)
}

var eventIDRe = regexp.MustCompile(`^\d{1,20}-\d{1,20}$`)

func (s *Service) httpStream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store, err1 := uuid.Parse(chi.URLParam(r, "store_id"))
	job, err2 := uuid.Parse(chi.URLParam(r, "job_id"))
	if err1 != nil || err2 != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	if !s.redeem(ctx, r.URL.Query().Get("ticket"), store, job) {
		httpx.WriteError(w, r, errs.Unauthenticated("invalid_ticket", "The stream ticket is invalid or expired."))
		return
	}
	last := r.Header.Get("Last-Event-ID")
	if last == "" {
		last = r.URL.Query().Get("last_event_id")
	}
	if !eventIDRe.MatchString(last) {
		last = "0"
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 2000\n\n")
	_ = rc.Flush()
	deadline := time.Now().Add(30 * time.Minute)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		_ = rc.SetWriteDeadline(time.Now().Add(45 * time.Second))
		evs, err := s.readEvents(ctx, store, job, last, 20*time.Second)
		if err != nil {
			if ctx.Err() == nil {
				s.Log.WarnContext(ctx, "ai: stream read failed", slog.Any("error", err))
			}
			return
		}
		if len(evs) == 0 {
			fmt.Fprint(w, ": ping\n\n")
		}
		for _, e := range evs {
			last = e.ID
			fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", e.ID, strings.ReplaceAll(e.Type, "\n", ""), strings.ReplaceAll(string(e.Data), "\n", ""))
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
	fmt.Fprint(w, "event: reconnect\ndata: {}\n\n")
	_ = rc.Flush()
}

// ---------- service calls behind the routes ----------

// Status is what the panel needs to open: whether AI is on, credits, and
// the store's themes to pick from.
type Status struct {
	Enabled bool          `json:"enabled"`
	Reason  string        `json:"reason,omitempty"` // no_key | turned_off | no_permission
	Credits Credits       `json:"credits"`
	Themes  []theme.Theme `json:"themes"`
	CanCode bool          `json:"can_create_sections"`
	// specs-v2/54
	Tones       []string        `json:"tones"`
	Features    []string        `json:"features"`
	ImageTools  map[string]bool `json:"image_tools"`
	SmartSearch bool            `json:"smart_search_available"`
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	out := Status{Enabled: s.Enabled(ctx), Themes: []theme.Theme{}, CanCode: authz.Require(ctx, authz.ThemesEditCode) == nil,
		Tones: Tones, Features: FeatureKeys(), ImageTools: s.ImageToolsStatus(), SmartSearch: s.smartSearch != nil && s.smartSearch()}
	switch {
	case s.Model == nil:
		out.Reason = "no_key"
	case !out.Enabled:
		out.Reason = "turned_off"
	case !canUseAI(ctx):
		out.Enabled, out.Reason = false, "no_permission"
		return out, nil
	}
	var err error
	if out.Credits, err = s.Credits(ctx); err != nil {
		return out, err
	}
	if authz.Require(ctx, authz.ThemesCustomize) == nil {
		if out.Themes, err = s.Themes.List(ctx); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (s *Service) NewSession(ctx context.Context, themeID *uuid.UUID) (Session, error) {
	if !s.Enabled(ctx) {
		return Session{}, ErrAIOff
	}
	if themeID != nil {
		if _, err := s.Themes.Get(ctx, *themeID); err != nil {
			return Session{}, err
		}
	}
	var out Session
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if out, err = insertSession(ctx, tx, themeID, audit.ActorFrom(ctx).ID, ""); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "ai.session.created", ResourceType: "ai_session", ResourceID: out.ID.String()})
	})
	return out, err
}

// Message is a chat bubble for the panel.
type Message struct {
	Role  string     `json:"role"` // user | assistant
	Text  string     `json:"text"`
	JobID *uuid.UUID `json:"job_id"`
}

type ConversationView struct {
	Session  Session   `json:"session"`
	Messages []Message `json:"messages"`
	Jobs     []Job     `json:"jobs"`
}

var rePicked = regexp.MustCompile(`\n\nThe merchant picked these products \(ids\): .*$`)

// Conversation is a session for the panel: its bubbles and jobs.
func (s *Service) Conversation(ctx context.Context, id uuid.UUID) (ConversationView, error) {
	out := ConversationView{Messages: []Message{}, Jobs: []Job{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if out.Session, err = getSession(ctx, tx, id, audit.ActorFrom(ctx).ID, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT role, content, job_id FROM ai_messages WHERE session_id = $1 ORDER BY seq`, id)
		if err != nil {
			return err
		}
		type row struct {
			role string
			raw  []byte
			job  *uuid.UUID
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var x row
			return x, r.Scan(&x.role, &x.raw, &x.job)
		})
		if err != nil {
			return err
		}
		for _, x := range list {
			var m anthropic.BetaMessageParam
			if json.Unmarshal(x.raw, &m) != nil || x.role == "user" && isToolResults(m) {
				continue
			}
			var text strings.Builder
			for _, b := range m.Content {
				if b.OfText != nil {
					text.WriteString(b.OfText.Text)
				}
			}
			t := strings.TrimSpace(rePicked.ReplaceAllString(text.String(), ""))
			if t == "" || strings.HasPrefix(t, "Review of your changes") || strings.HasPrefix(t, "Your answer was cut off") {
				continue
			}
			out.Messages = append(out.Messages, Message{Role: x.role, Text: t, JobID: x.job})
		}
		jobs, err := sessionJobs(ctx, tx, id)
		if jobs != nil {
			out.Jobs = jobs
		}
		return err
	})
	return out, err
}

func (s *Service) Feedback(ctx context.Context, jobID uuid.UUID, rating int, comment string) error {
	if rating != 1 && rating != -1 {
		return errs.Invalid("ai_bad_rating", "Rate with a thumbs up or down.")
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		j, err := getJob(ctx, tx, jobID, true)
		if err != nil {
			return err
		}
		if _, err := getSession(ctx, tx, j.SessionID, audit.ActorFrom(ctx).ID, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE ai_jobs SET feedback = $2, feedback_comment = $3 WHERE id = $1`, jobID, rating, truncate(comment, 2000)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "ai.job.feedback", ResourceType: "ai_job", ResourceID: jobID.String(),
			Metadata: map[string]any{"rating": rating}})
	})
}

// Suggestion is a prompt the panel offers from the store's state; the
// panel words it in the merchant's language from kind and count.
type Suggestion struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Suggestions: what's missing in the store that the AI can fix.
func (s *Service) Suggestions(ctx context.Context) ([]Suggestion, error) {
	if !s.Enabled(ctx) {
		return []Suggestion{}, nil
	}
	p, err := s.profile(ctx)
	if err != nil {
		return nil, err
	}
	findings, err := s.seoAudit(ctx, p)
	if err != nil {
		return nil, err
	}
	out := []Suggestion{}
	for _, f := range findings {
		switch f.Code {
		case "home_meta_missing", "product_meta_missing", "product_description_thin", "arabic_missing", "image_alt_missing", "collection_meta_missing":
			out = append(out, Suggestion{Kind: f.Code, Count: f.Count})
		}
		if len(out) == 4 {
			break
		}
	}
	return out, nil
}

func canUseAI(ctx context.Context) bool {
	e, ok := authz.FromContext(ctx)
	return ok && e.Has(authz.AIUse)
}

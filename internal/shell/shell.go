// Package shell is the admin shell's backend (specs 07): the realtime event
// stream, saved views and the bulk-job framework every index page reuses.
package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/oauth"
	"github.com/ecom-platform/ecom/internal/platform/cache"
	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/events"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/shell/shelldb"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

const (
	ticketTTL = time.Minute
	// streamMaxAge bounds one SSE connection; the client reconnects with a
	// fresh ticket (membership is re-checked then) and resumes by event id.
	streamMaxAge = 30 * time.Minute
	heartbeat    = 25 * time.Second
)

type Service struct {
	tdb   *db.TenantDB
	rc    redis.Cmdable
	authz *authz.Service
	log   *slog.Logger
}

func NewService(tdb *db.TenantDB, rc redis.Cmdable, az *authz.Service, log *slog.Logger) *Service {
	return &Service{tdb: tdb, rc: rc, authz: az, log: log}
}

func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Post("/events/ticket", authz.Decl{AnyMember: true, NoAudit: true, Why: "short-lived read credential"}, s.httpTicket)

	rt.Get("/views", authz.Decl{AnyMember: true}, s.httpListViews)
	rt.Post("/views", authz.Decl{AnyMember: true, NoAudit: true, Why: "personal UI preference"}, s.httpCreateView)
	rt.Patch("/views/{id}", authz.Decl{AnyMember: true, NoAudit: true, Why: "personal UI preference"}, s.httpUpdateView)
	rt.Delete("/views/{id}", authz.Decl{AnyMember: true, NoAudit: true, Why: "personal UI preference"}, s.httpDeleteView)

	rt.Get("/jobs", authz.Decl{AnyMember: true}, s.httpListJobs)
	rt.Get("/jobs/{id}", authz.Decl{AnyMember: true}, s.httpGetJob)
	rt.Post("/jobs/{id}/cancel", authz.Decl{AnyMember: true}, s.httpCancelJob)
}

// PublicRoutes are authenticated by a stream ticket, not a bearer token:
// EventSource cannot send an Authorization header (specs 07 §8).
func (s *Service) PublicRoutes(rt *authz.Router) {
	rt.Get("/stores/{store_id}/events/stream", authz.Decl{Public: true}, s.httpStream)
}

func storeID(ctx context.Context) uuid.UUID {
	sc, _ := tenancy.FromContext(ctx)
	return sc.ID
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func wrap(err error) error {
	var e *errs.Error
	if err == nil || errors.As(err, &e) {
		return err
	}
	return errs.Internal(err)
}

// ---------- realtime stream ----------

type ticket struct {
	StoreID uuid.UUID `json:"store_id"`
	UserID  uuid.UUID `json:"user_id"`
}

func ticketKey(t string) string {
	return cache.GlobalKey("sse_ticket", fmt.Sprintf("%x", crypto.HashToken(t)))
}

func (s *Service) httpTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := oauth.PrincipalFrom(ctx)
	t := crypto.NewToken()
	raw, _ := json.Marshal(ticket{StoreID: storeID(ctx), UserID: p.UserID})
	if err := s.rc.Set(ctx, ticketKey(t), raw, ticketTTL).Err(); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ticket": t, "expires_in": int(ticketTTL.Seconds())})
}

func (s *Service) redeem(ctx context.Context, t string, store uuid.UUID) (ticket, bool) {
	raw, err := s.rc.GetDel(ctx, ticketKey(t)).Bytes() // single use
	if err != nil {
		return ticket{}, false
	}
	var tk ticket
	if json.Unmarshal(raw, &tk) != nil || tk.StoreID != store {
		return ticket{}, false
	}
	return tk, true
}

var eventIDRe = regexp.MustCompile(`^\d{1,20}-\d{1,20}$`)

func (s *Service) httpStream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store, err := uuid.Parse(chi.URLParam(r, "store_id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	tk, ok := s.redeem(ctx, r.URL.Query().Get("ticket"), store)
	if !ok {
		httpx.WriteError(w, r, errs.Unauthenticated("invalid_ticket", "The stream ticket is invalid or expired."))
		return
	}
	if _, err := s.authz.Effective(ctx, store, tk.UserID); err != nil {
		httpx.WriteError(w, r, authz.ErrForbidden)
		return
	}
	last := r.Header.Get("Last-Event-ID")
	if last == "" {
		last = r.URL.Query().Get("last_event_id")
	}
	if !eventIDRe.MatchString(last) {
		if last, err = events.LatestID(ctx, s.rc, store); err != nil {
			httpx.WriteError(w, r, errs.Internal(err))
			return
		}
	}

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	_ = rc.Flush()

	deadline := time.Now().Add(streamMaxAge)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		_ = rc.SetWriteDeadline(time.Now().Add(heartbeat + 15*time.Second))
		evs, err := events.Read(ctx, s.rc, store, last, heartbeat)
		if err != nil {
			if ctx.Err() == nil {
				s.log.WarnContext(ctx, "event stream read failed", slog.Any("error", err))
			}
			return
		}
		if len(evs) == 0 {
			fmt.Fprint(w, ": ping\n\n")
		}
		for _, e := range evs {
			last = e.ID
			fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", e.ID, sanitizeLine(e.Type), strings.ReplaceAll(string(e.Data), "\n", ""))
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
	fmt.Fprint(w, "event: reconnect\ndata: {}\n\n")
	_ = rc.Flush()
}

func sanitizeLine(s string) string { return strings.NewReplacer("\n", "", "\r", "").Replace(s) }

// ---------- saved views ----------

type View struct {
	ID       uuid.UUID       `json:"id"`
	Resource string          `json:"resource"`
	Name     string          `json:"name"`
	Filters  json.RawMessage `json:"filters"`
	Sort     string          `json:"sort"`
	Columns  []string        `json:"columns"`
	Shared   bool            `json:"is_shared"`
	Mine     bool            `json:"mine"`
	Position int32           `json:"position"`
	Version  int32           `json:"version"`
}

func viewOf(v shelldb.SavedView, me uuid.UUID) View {
	return View{ID: v.ID, Resource: v.Resource, Name: v.Name, Filters: v.Filters, Sort: v.Sort, Columns: v.Columns,
		Shared: v.IsShared, Mine: v.OwnerUserID == me, Position: v.Position, Version: v.Version}
}

type ViewInput struct {
	Resource string          `json:"resource"`
	Name     string          `json:"name"`
	Filters  json.RawMessage `json:"filters"`
	Sort     string          `json:"sort"`
	Columns  []string        `json:"columns"`
	Shared   bool            `json:"is_shared"`
	Position *int32          `json:"position"`
	Version  int32           `json:"version"`
}

var resourceRe = regexp.MustCompile(`^[a-z_]{2,40}$`)

func (in *ViewInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	if !resourceRe.MatchString(in.Resource) {
		return errs.Invalid("invalid_resource", "Unknown resource.")
	}
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		return errs.Invalid("invalid_name", "Name must be 1 to 100 characters.", errs.FieldError{Field: "name", Code: "length"})
	}
	if len(in.Filters) == 0 {
		in.Filters = json.RawMessage(`{}`)
	}
	var obj map[string]any
	if len(in.Filters) > 8<<10 || json.Unmarshal(in.Filters, &obj) != nil {
		return errs.Invalid("invalid_filters", "Filters must be a JSON object up to 8 KB.")
	}
	if len(in.Columns) > 50 || len(in.Sort) > 100 {
		return errs.Invalid("invalid_view", "Too many columns or sort too long.")
	}
	if in.Columns == nil {
		in.Columns = []string{}
	}
	return nil
}

func (s *Service) ListViews(ctx context.Context, resource string) ([]View, error) {
	e, _ := authz.FromContext(ctx)
	var out []View
	err := s.tdb.WithStore(ctx, storeID(ctx), func(tx db.TenantTx) error {
		rows, err := shelldb.New(tx).ListViews(ctx, shelldb.ListViewsParams{Resource: resource, OwnerUserID: e.UserID})
		for _, v := range rows {
			out = append(out, viewOf(v, e.UserID))
		}
		return err
	})
	if out == nil {
		out = []View{}
	}
	return out, wrap(err)
}

func (s *Service) CreateView(ctx context.Context, in ViewInput) (View, error) {
	if err := in.validate(); err != nil {
		return View{}, err
	}
	e, _ := authz.FromContext(ctx)
	var out View
	err := s.tdb.WithStore(ctx, storeID(ctx), func(tx db.TenantTx) error {
		v, err := shelldb.New(tx).InsertView(ctx, shelldb.InsertViewParams{StoreID: tx.StoreID(), ID: ids.New(), Resource: in.Resource,
			Name: in.Name, Filters: in.Filters, Sort: in.Sort, Columns: in.Columns, IsShared: in.Shared, OwnerUserID: e.UserID})
		out = viewOf(v, e.UserID)
		return err
	})
	return out, wrap(err)
}

var errViewNotFound = errs.NotFound("view_not_found", "View not found.")

// UpdateView: only the creator edits a view (shared views are read-only to others).
func (s *Service) UpdateView(ctx context.Context, id uuid.UUID, in ViewInput) (View, error) {
	e, _ := authz.FromContext(ctx)
	var out View
	err := s.tdb.WithStore(ctx, storeID(ctx), func(tx db.TenantTx) error {
		q := shelldb.New(tx)
		cur, err := q.GetView(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && cur.OwnerUserID != e.UserID && !cur.IsShared) {
			return errViewNotFound
		}
		if err != nil {
			return err
		}
		if cur.OwnerUserID != e.UserID {
			return errs.Forbidden("view_not_owned", "Only the person who created this view can change it.")
		}
		in.Resource = cur.Resource
		if err := in.validate(); err != nil {
			return err
		}
		pos := cur.Position
		if in.Position != nil {
			pos = *in.Position
		}
		v, err := q.UpdateView(ctx, shelldb.UpdateViewParams{ID: id, Name: in.Name, Filters: in.Filters, Sort: in.Sort, Columns: in.Columns,
			IsShared: in.Shared, Position: pos, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This view was changed elsewhere. Reload and try again.")
		}
		out = viewOf(v, e.UserID)
		return err
	})
	return out, wrap(err)
}

func (s *Service) DeleteView(ctx context.Context, id uuid.UUID) error {
	e, _ := authz.FromContext(ctx)
	return wrap(s.tdb.WithStore(ctx, storeID(ctx), func(tx db.TenantTx) error {
		q := shelldb.New(tx)
		cur, err := q.GetView(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && cur.OwnerUserID != e.UserID) {
			return errViewNotFound
		}
		if err != nil {
			return err
		}
		_, err = q.DeleteView(ctx, id)
		return err
	}))
}

func (s *Service) httpListViews(w http.ResponseWriter, r *http.Request) {
	v, err := s.ListViews(r.Context(), r.URL.Query().Get("resource"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"views": v})
}

func (s *Service) httpCreateView(w http.ResponseWriter, r *http.Request) {
	var in ViewInput
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	v, err := s.CreateView(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, v)
}

func (s *Service) httpUpdateView(w http.ResponseWriter, r *http.Request) {
	var in ViewInput
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := idParam(r)
	var v View
	if err == nil {
		v, err = s.UpdateView(r.Context(), id, in)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Service) httpDeleteView(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.DeleteView(r.Context(), id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- bulk jobs ----------

type Job struct {
	ID         uuid.UUID       `json:"id"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	Progress   int32           `json:"progress"`
	Total      int32           `json:"total"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      *string         `json:"error,omitempty"`
	CreatedBy  *uuid.UUID      `json:"created_by,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
}

func jobOf(j shelldb.BulkJob) Job {
	return Job{ID: j.ID, Kind: j.Kind, Status: string(j.Status), Progress: j.Progress, Total: j.Total, Result: j.Result,
		Error: j.Error, CreatedBy: j.CreatedBy, CreatedAt: j.CreatedAt, FinishedAt: j.FinishedAt}
}

// StartJob records a merchant-visible job inside tx; the caller enqueues the
// River job in the same tx (jobs.InsertForStore) carrying the returned id.
func StartJob(ctx context.Context, tx db.TenantTx, kind string, total int, params any) (uuid.UUID, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return uuid.Nil, err
	}
	var by *uuid.UUID
	if e, ok := authz.FromContext(ctx); ok {
		by = &e.UserID
	}
	j, err := shelldb.New(tx).InsertBulkJob(ctx, shelldb.InsertBulkJobParams{StoreID: tx.StoreID(), ID: ids.New(), Kind: kind,
		Total: int32(min(total, 1<<30)), Params: raw, CreatedBy: by}) //nolint:gosec // clamped
	return j.ID, err
}

// Runner reports a job's progress from a worker. Progress returns
// ErrCancelled once the merchant cancelled, so the worker stops early.
type Runner struct {
	TDB *db.TenantDB
	RC  redis.Cmdable
}

var ErrCancelled = errors.New("shell: job cancelled")

func (r Runner) Begin(ctx context.Context, store, id uuid.UUID) error {
	return r.TDB.WithStore(ctx, store, func(tx db.TenantTx) error {
		_, err := shelldb.New(tx).StartBulkJob(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCancelled
		}
		return err
	})
}

func (r Runner) Progress(ctx context.Context, store, id uuid.UUID, done int) error {
	err := r.TDB.WithStore(ctx, store, func(tx db.TenantTx) error {
		_, err := shelldb.New(tx).BulkJobProgress(ctx, shelldb.BulkJobProgressParams{ID: id, Progress: int32(min(done, 1<<30))}) //nolint:gosec // clamped
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCancelled
		}
		return err
	})
	if err == nil {
		_ = events.Publish(ctx, r.RC, store, "job.progress", map[string]any{"id": id, "progress": done})
	}
	return err
}

func (r Runner) Finish(ctx context.Context, store, id uuid.UUID, result any, jobErr error) error {
	status, msg := shelldb.BulkJobStatusSucceeded, (*string)(nil)
	if jobErr != nil {
		status = shelldb.BulkJobStatusFailed
		m := jobErr.Error()
		msg = &m
	}
	raw, _ := json.Marshal(result)
	err := r.TDB.WithStore(ctx, store, func(tx db.TenantTx) error {
		return shelldb.New(tx).FinishBulkJob(ctx, shelldb.FinishBulkJobParams{ID: id, Status: status, Result: raw, Error: msg})
	})
	if err == nil {
		_ = events.Publish(ctx, r.RC, store, "job.finished", map[string]any{"id": id, "status": status})
	}
	return err
}

func (s *Service) httpListJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := []Job{}
	err := s.tdb.WithStore(ctx, storeID(ctx), func(tx db.TenantTx) error {
		rows, err := shelldb.New(tx).ListBulkJobs(ctx)
		for _, j := range rows {
			out = append(out, jobOf(j))
		}
		return err
	})
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": out})
}

func (s *Service) httpGetJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := idParam(r)
	var j shelldb.BulkJob
	if err == nil {
		err = s.tdb.WithStore(ctx, storeID(ctx), func(tx db.TenantTx) error {
			j, err = shelldb.New(tx).GetBulkJob(ctx, id)
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("job_not_found", "Job not found.")
			}
			return err
		})
	}
	if err != nil {
		httpx.WriteError(w, r, wrap(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, jobOf(j))
}

// httpCancelJob: the job's creator or the owner may cancel.
func (s *Service) httpCancelJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	e, _ := authz.FromContext(ctx)
	id, err := idParam(r)
	if err == nil {
		err = s.tdb.WithStore(ctx, storeID(ctx), func(tx db.TenantTx) error {
			q := shelldb.New(tx)
			j, err := q.GetBulkJob(ctx, id)
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("job_not_found", "Job not found.")
			}
			if err != nil {
				return err
			}
			if !e.Owner() && (j.CreatedBy == nil || *j.CreatedBy != e.UserID) {
				return errs.Forbidden("job_not_owned", "Only the person who started this job can cancel it.")
			}
			n, err := q.CancelBulkJob(ctx, id)
			if err != nil {
				return err
			}
			if n == 0 {
				return errs.Conflict("job_finished", "This job has already finished.")
			}
			return audit.Write(ctx, tx, audit.Entry{Action: "job.cancelled", ResourceType: "bulk_job", ResourceID: id.String(),
				Metadata: map[string]any{"kind": j.Kind}})
		})
	}
	if err != nil {
		httpx.WriteError(w, r, wrap(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

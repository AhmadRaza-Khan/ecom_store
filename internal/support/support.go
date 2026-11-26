// Package support is "Contact support" in the admin's help panel
// (specs-v2/59 §4): a staff member's question goes to the support inbox
// with what support needs to answer it attached — the store, the person,
// the page they were on and the errors they just saw — so nobody has to
// ask "which store?". The inbox is a helpdesk address (Help Scout, Freshdesk,
// Crisp… all turn emails into tickets, specs 31 §support); replying answers
// the staff member. Only an audit row (topic and reference, not the
// message) stays in Sooquna.
package support

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Topics the form offers (web/admin HelpDrawer).
var Topics = []string{"orders", "products", "payments", "shipping", "domains", "storefront", "billing", "account", "bug", "other"}

// perUser: enough for a bad day, not a flood.
var perUser = ratelimit.Limit{Rate: 6.0 / 3600, Burst: 6}

type Config struct {
	// Inbox receives the requests (SUPPORT_INBOX, else CONTACT_INBOX);
	// empty: the form says to email support instead.
	Inbox string
	// AdminURL links the email to the store's admin.
	AdminURL string
}

type Service struct {
	cfg      Config
	tdb      *db.TenantDB
	platform *pgxpool.Pool
	jobs     *jobs.Client
	limiter  *ratelimit.Limiter
	log      *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, platform *pgxpool.Pool, jc *jobs.Client, limiter *ratelimit.Limiter, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, platform: platform, jobs: jc, limiter: limiter, log: log}
}

// ClientError is an error the admin showed shortly before (its API reply).
type ClientError struct {
	Status    int       `json:"status"`
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	RequestID string    `json:"request_id"`
	Path      string    `json:"path"` // the API path, ids and all
	At        time.Time `json:"at"`
}

// Input is the form plus the context the admin attaches.
type Input struct {
	Topic   string        `json:"topic"`
	Subject string        `json:"subject"`
	Message string        `json:"message"`
	Page    string        `json:"page"`   // the admin page, e.g. /store/x/orders/123
	Locale  string        `json:"locale"` // the admin's language
	Errors  []ClientError `json:"errors"` // newest last, at most 5 kept
}

// Request is what reaches the inbox.
type Request struct {
	Reference   string        `json:"reference"`
	Topic       string        `json:"topic"`
	Subject     string        `json:"subject"`
	Message     string        `json:"message"`
	Page        string        `json:"page,omitempty"`
	Locale      string        `json:"locale,omitempty"`
	Errors      []ClientError `json:"errors,omitempty"`
	StoreID     uuid.UUID     `json:"store_id"`
	StoreHandle string        `json:"store_handle"`
	StoreName   string        `json:"store_name"`
	Country     string        `json:"country,omitempty"`
	UserID      uuid.UUID     `json:"user_id"`
	UserName    string        `json:"user_name"`
	UserEmail   string        `json:"user_email"`
	Role        string        `json:"role"` // owner | staff | collaborator
	UserAgent   string        `json:"user_agent,omitempty"`
	ReceivedAt  time.Time     `json:"received_at"`
}

func clean(s string, max int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

func oneLine(s string, max int) string { return clean(strings.Join(strings.Fields(s), " "), max) }

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_support_request", msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// validate normalizes the form into a Request (without who and where).
func validate(in Input) (Request, error) {
	r := Request{Topic: in.Topic, Subject: oneLine(in.Subject, 150), Message: clean(in.Message, 5000),
		Page: oneLine(in.Page, 300), Locale: oneLine(in.Locale, 10)}
	if r.Topic == "" {
		r.Topic = "other"
	}
	if !slices.Contains(Topics, r.Topic) {
		return r, fieldErr("topic", "invalid", "Choose a topic.")
	}
	if r.Subject == "" {
		return r, fieldErr("subject", "required", "Add a short subject.")
	}
	if utf8.RuneCountInString(r.Message) < 10 {
		return r, fieldErr("message", "too_short", "Tell us a little more (at least 10 characters).")
	}
	if r.Page != "" && !strings.HasPrefix(r.Page, "/") {
		r.Page = ""
	}
	errsIn := in.Errors
	if len(errsIn) > 5 {
		errsIn = errsIn[len(errsIn)-5:]
	}
	for _, e := range errsIn {
		r.Errors = append(r.Errors, ClientError{Status: e.Status, Code: oneLine(e.Code, 80), Message: oneLine(e.Message, 300),
			RequestID: oneLine(e.RequestID, 80), Path: oneLine(e.Path, 300), At: e.At})
	}
	return r, nil
}

// reference is a short code staff can quote ("SQ-7K3M9P").
func reference() string {
	const alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // no 0/O, 1/I/L
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "SQ-" + string(b)
}

// ErrUnavailable: no support inbox configured.
var ErrUnavailable = errs.Unavailable("support_unavailable", "Contacting support from here is unavailable. Please email support instead.", nil)

// Send queues a request for the support inbox and returns its reference.
func (s *Service) Send(ctx context.Context, in Input, userAgent string) (string, error) {
	if s.cfg.Inbox == "" {
		return "", ErrUnavailable
	}
	e, ok := authz.FromContext(ctx)
	sc, ok2 := tenancy.FromContext(ctx)
	if !ok || !ok2 || e.UserID == uuid.Nil {
		return "", authz.ErrForbidden
	}
	if res, err := s.limiter.Allow(ctx, "support:user:"+e.UserID.String(), perUser); err != nil {
		return "", err
	} else if !res.Allowed {
		return "", errs.RateLimited("too_many_requests", "You've sent several requests already. We'll reply to those soon.", res.RetryAfter)
	}
	req, err := validate(in)
	if err != nil {
		return "", err
	}
	if err := s.platform.QueryRow(ctx, `SELECT email, name FROM users WHERE id = $1`, e.UserID).Scan(&req.UserEmail, &req.UserName); err != nil {
		return "", fmt.Errorf("support: user: %w", err)
	}
	req.Reference = reference()
	req.StoreID, req.StoreHandle, req.StoreName, req.Country = sc.ID, sc.Handle, sc.Name, sc.Country
	req.UserID, req.Role = e.UserID, e.Kind
	req.UserAgent = oneLine(userAgent, 300)
	req.ReceivedAt = time.Now().UTC()
	err = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, NotifyArgs{To: s.cfg.Inbox, AdminURL: s.cfg.AdminURL, Request: req}, nil); err != nil {
			return fmt.Errorf("support: queue: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "support.request_sent", ResourceType: "support_request", ResourceID: req.Reference,
			Metadata: map[string]any{"topic": req.Topic, "page": req.Page}})
	})
	if err != nil {
		return "", err
	}
	return req.Reference, nil
}

// StoreRoutes mounts POST /stores/{id}/support/requests: any member may ask.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Post("/support/requests", authz.Decl{AnyMember: true}, s.httpSend)
}

func (s *Service) httpSend(w http.ResponseWriter, r *http.Request) {
	var in Input
	if err := httpx.DecodeJSON(w, r, &in, 32<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ref, err := s.Send(r.Context(), in, r.UserAgent())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"reference": ref})
}

// ---------- delivery ----------

// NotifyArgs emails one request to the support inbox. The job (and so the
// message) is deleted by River's completed-job retention.
type NotifyArgs struct {
	To       string  `json:"to"`
	AdminURL string  `json:"admin_url"`
	Request  Request `json:"request"`
}

func (NotifyArgs) Kind() string { return "support.notify" }

func (a NotifyArgs) StoreID() uuid.UUID { return a.Request.StoreID }

func (NotifyArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 10} }

type NotifyWorker struct {
	river.WorkerDefaults[NotifyArgs]
	Mailer mailer.Mailer
}

func (w *NotifyWorker) Work(ctx context.Context, job *river.Job[NotifyArgs]) error {
	if _, err := w.Mailer.Send(ctx, Message(job.Args)); err != nil {
		if errors.Is(err, mailer.ErrPermanent) {
			return river.JobCancel(err)
		}
		return err
	}
	return nil
}

// Message is the email support receives; replying answers the staff member.
func Message(a NotifyArgs) mailer.Message {
	r := a.Request
	var b strings.Builder
	row := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-12s %s\n", k+":", v)
		}
	}
	row("Reference", r.Reference)
	row("Topic", r.Topic)
	row("From", fmt.Sprintf("%s <%s> (%s)", r.UserName, r.UserEmail, r.Role))
	row("Store", fmt.Sprintf("%s (%s, %s)", r.StoreName, r.StoreHandle, r.StoreID))
	row("Country", r.Country)
	if a.AdminURL != "" {
		row("Admin", strings.TrimRight(a.AdminURL, "/")+"/store/"+r.StoreHandle)
	}
	row("Page", r.Page)
	row("Language", r.Locale)
	row("Browser", r.UserAgent)
	row("Received", r.ReceivedAt.Format(time.RFC1123))
	b.WriteString("\n" + r.Message + "\n")
	if len(r.Errors) > 0 {
		b.WriteString("\nRecent errors in the admin (newest last):\n")
		for _, e := range r.Errors {
			fmt.Fprintf(&b, "- %s  %d %s  %s  request %s\n  %s\n", e.At.UTC().Format(time.RFC3339), e.Status, e.Code, e.Path, e.RequestID, e.Message)
		}
	}
	return mailer.Message{
		FromName: "Sooquna admin",
		To:       a.To,
		ReplyTo:  r.UserEmail,
		Subject:  fmt.Sprintf("[%s] %s — %s (%s)", r.Reference, r.Subject, r.StoreName, r.Topic),
		Text:     b.String(),
	}
}

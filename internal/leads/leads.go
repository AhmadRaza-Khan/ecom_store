// Package leads is the marketing site's contact form (specs 04 §6): a public
// endpoint that checks the message (Turnstile, honeypot, rate limits) and
// emails it to the sales inbox. Nothing is stored beyond the delivery job.
package leads

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// Topics and business types the form offers (web/marketing src/content/contact.ts).
var (
	Topics        = []string{"sales", "enterprise", "support", "partners", "press", "other"}
	BusinessTypes = []string{"new_seller", "retail_brand", "fashion", "beauty_fragrance", "food", "agency", "other"}
)

// minFillTime: a person takes longer than this to fill in the form.
const minFillTime = 3 * time.Second

var (
	perIP    = ratelimit.Limit{Rate: 5.0 / 3600, Burst: 5} // 5 an hour
	perEmail = ratelimit.Limit{Rate: 3.0 / 3600, Burst: 3}
)

// Captcha verifies a Turnstile token (auth.Turnstile).
type Captcha interface {
	Verify(ctx context.Context, token, ip string) (bool, error)
}

type Config struct {
	Inbox    string // CONTACT_INBOX
	IPSource httpx.ClientIPSource
}

type Service struct {
	cfg     Config
	jobs    *jobs.Client
	limiter *ratelimit.Limiter
	captcha Captcha // nil: not checked (local and test)
	log     *slog.Logger
}

func NewService(cfg Config, jc *jobs.Client, limiter *ratelimit.Limiter, captcha Captcha, log *slog.Logger) *Service {
	return &Service{cfg: cfg, jobs: jc, limiter: limiter, captcha: captcha, log: log}
}

// Input is the form.
type Input struct {
	Name         string            `json:"name"`
	Email        string            `json:"email"`
	Phone        string            `json:"phone"`
	Company      string            `json:"company"`
	BusinessType string            `json:"business_type"`
	Topic        string            `json:"topic"`
	Message      string            `json:"message"`
	Lang         string            `json:"lang"`
	Page         string            `json:"page"` // where the form was sent from
	UTM          map[string]string `json:"utm"`
	Turnstile    string            `json:"turnstile"`
	// Bot traps: a field people never see, and how long the form was open.
	Website   string `json:"website"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

// Lead is what reaches the inbox.
type Lead struct {
	Name         string            `json:"name"`
	Email        string            `json:"email"`
	Phone        string            `json:"phone,omitempty"`
	Company      string            `json:"company,omitempty"`
	BusinessType string            `json:"business_type,omitempty"`
	Topic        string            `json:"topic"`
	Message      string            `json:"message"`
	Lang         string            `json:"lang"`
	Page         string            `json:"page,omitempty"`
	UTM          map[string]string `json:"utm,omitempty"`
	IP           string            `json:"ip,omitempty"`
	ReceivedAt   time.Time         `json:"received_at"`
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_contact", msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func clean(s string, max int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

func oneLine(s string, max int) string {
	return clean(strings.Join(strings.Fields(s), " "), max)
}

// validate normalizes the input into a Lead.
func validate(in Input) (Lead, error) {
	l := Lead{
		Name: oneLine(in.Name, 120), Email: strings.ToLower(oneLine(in.Email, 254)), Phone: oneLine(in.Phone, 32),
		Company: oneLine(in.Company, 160), BusinessType: in.BusinessType, Topic: in.Topic,
		Message: clean(in.Message, 5000), Lang: i18n.Negotiate(in.Lang, ""), Page: oneLine(in.Page, 300),
	}
	if l.Name == "" {
		return l, fieldErr("name", "required", "Enter your name.")
	}
	if a, err := mail.ParseAddress(l.Email); err != nil || a.Address != l.Email || !strings.Contains(l.Email[strings.LastIndexByte(l.Email, '@'):], ".") {
		return l, fieldErr("email", "invalid", "Enter a valid email address.")
	}
	if l.Phone != "" && strings.Trim(l.Phone, "+0123456789 -()") != "" {
		return l, fieldErr("phone", "invalid", "Enter a phone number with digits only.")
	}
	if l.Topic == "" {
		l.Topic = "sales"
	}
	if !slices.Contains(Topics, l.Topic) {
		return l, fieldErr("topic", "invalid", "Choose a topic.")
	}
	if l.BusinessType != "" && !slices.Contains(BusinessTypes, l.BusinessType) {
		return l, fieldErr("business_type", "invalid", "Choose a business type.")
	}
	if n := utf8.RuneCountInString(l.Message); n < 10 {
		return l, fieldErr("message", "too_short", "Tell us a little more (at least 10 characters).")
	}
	if len(in.UTM) > 0 {
		l.UTM = map[string]string{}
		for k, v := range in.UTM {
			if strings.HasPrefix(k, "utm_") && len(l.UTM) < 5 && len(k) <= 20 {
				l.UTM[k] = oneLine(v, 200)
			}
		}
	}
	return l, nil
}

// ErrUnavailable: no inbox configured.
var ErrUnavailable = errs.Unavailable("contact_unavailable", "The contact form is unavailable. Please email us instead.", nil)

// Submit checks a message and queues it for the inbox. Bots that trip a trap
// get the same answer as people (nothing to learn from), and nothing is sent.
func (s *Service) Submit(ctx context.Context, in Input, ip string) error {
	if s.cfg.Inbox == "" {
		return ErrUnavailable
	}
	if res, err := s.limiter.Allow(ctx, "leads:ip:"+ip, perIP); err != nil {
		return err
	} else if !res.Allowed {
		return errs.RateLimited("too_many_messages", "Too many messages. Please try again later.", res.RetryAfter)
	}
	l, err := validate(in)
	if err != nil {
		return err
	}
	if in.Website != "" || in.ElapsedMS < minFillTime.Milliseconds() {
		s.log.InfoContext(ctx, "leads: dropped a bot submission", slog.Bool("honeypot", in.Website != ""), slog.Int64("elapsed_ms", in.ElapsedMS))
		return nil
	}
	if s.captcha != nil {
		ok, err := s.captcha.Verify(ctx, in.Turnstile, ip)
		if err != nil {
			return errs.Unavailable("captcha_unavailable", "We couldn't check the form. Please try again in a minute.", err)
		}
		if !ok {
			return errs.Invalid("captcha_failed", "Please complete the check and send again.")
		}
	}
	if res, err := s.limiter.Allow(ctx, "leads:email:"+l.Email, perEmail); err != nil {
		return err
	} else if !res.Allowed {
		return errs.RateLimited("too_many_messages", "Too many messages. Please try again later.", res.RetryAfter)
	}
	l.IP, l.ReceivedAt = ip, time.Now().UTC()
	if _, err := s.jobs.Insert(ctx, NotifyArgs{To: s.cfg.Inbox, Lead: l}, nil); err != nil {
		return fmt.Errorf("leads: queue: %w", err)
	}
	return nil
}

// Handler serves POST /public/v1/leads.
func (s *Service) Handler(w http.ResponseWriter, r *http.Request) {
	var in Input
	if err := httpx.DecodeJSON(w, r, &in, 32<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.Submit(r.Context(), in, httpx.ClientIP(r, s.cfg.IPSource).String()); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

// ---------- delivery ----------

// NotifyArgs emails one lead to the inbox. The job (and so the message) is
// deleted by River's completed-job retention.
type NotifyArgs struct {
	To   string `json:"to"`
	Lead Lead   `json:"lead"`
}

func (NotifyArgs) Kind() string { return "leads.notify" }

func (NotifyArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 10} }

type NotifyWorker struct {
	river.WorkerDefaults[NotifyArgs]
	Mailer mailer.Mailer
}

func (w *NotifyWorker) Work(ctx context.Context, job *river.Job[NotifyArgs]) error {
	if _, err := w.Mailer.Send(ctx, Message(job.Args.To, job.Args.Lead)); err != nil {
		if errors.Is(err, mailer.ErrPermanent) {
			return river.JobCancel(err)
		}
		return err
	}
	return nil
}

// Message is the email sales receives; replying answers the sender.
func Message(to string, l Lead) mailer.Message {
	var b strings.Builder
	row := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-14s %s\n", k+":", v)
		}
	}
	row("Name", l.Name)
	row("Email", l.Email)
	row("Phone", l.Phone)
	row("Company", l.Company)
	row("Business", l.BusinessType)
	row("Topic", l.Topic)
	row("Language", l.Lang)
	row("Page", l.Page)
	keys := make([]string, 0, len(l.UTM))
	for k := range l.UTM {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		row(k, l.UTM[k])
	}
	row("Received", l.ReceivedAt.Format(time.RFC1123))
	row("IP", l.IP)
	b.WriteString("\n" + l.Message + "\n")
	return mailer.Message{
		FromName: "Sooquna website",
		To:       to,
		ReplyTo:  l.Email,
		Subject:  fmt.Sprintf("[%s] %s via sooquna.com", l.Topic, l.Name),
		Text:     b.String(),
	}
}

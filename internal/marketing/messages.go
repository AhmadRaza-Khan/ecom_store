package marketing

// Marketing messages: one row per email a campaign or an automation sends.
// The sender re-checks consent and the suppression list right before
// sending, counts the plan's monthly quota, and adds RFC 8058 one-click
// unsubscribe headers. Opens (a pixel), clicks (a redirect through the
// store) and unsubscribes come back on the store's domain; an order placed
// within 5 days of a click is attributed to the email that was clicked.

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

const (
	attributionWindow = 5 * 24 * time.Hour
	sendBatch         = 200
	sendParallel      = 8
)

var ErrQuota = errs.Conflict("marketing_quota", "This store has used its marketing emails for this month. Upgrade the plan to send more.")

// ---------- quota ----------

// quota returns the month's limit and what's used (limit 0: no limit).
func (s *Service) quota(ctx context.Context, tx db.TenantTx) (limit, used int64, err error) {
	if s.limits != nil {
		if limit, err = s.limits.Limit(ctx, tx.StoreID(), "marketing_emails"); err != nil {
			return 0, 0, err
		}
	}
	err = tx.QueryRow(ctx, `SELECT count(*) FROM marketing_messages WHERE sent_at >= date_trunc('month', now()) AND status = 'sent'`).Scan(&used)
	return limit, used, err
}

// Usage is the month's marketing email count (Marketing page).
type Usage struct {
	Limit int64 `json:"limit"`
	Used  int64 `json:"used"`
}

// ---------- sending ----------

// SendArgs sends queued messages: a campaign's next batch, or one
// automation email.
type SendArgs struct {
	jobs.Store
	CampaignID *uuid.UUID `json:"campaign_id,omitempty"`
	MessageID  *uuid.UUID `json:"message_id,omitempty"`
	// Batch numbers a campaign's chain of jobs (one after another).
	Batch int `json:"batch,omitempty"`
}

func (SendArgs) Kind() string { return "marketing.send" }
func (SendArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10}
}

type SendWorker struct {
	river.WorkerDefaults[SendArgs]
	Marketing *Service
}

func (w *SendWorker) Timeout(*river.Job[SendArgs]) time.Duration { return 10 * time.Minute }

func (w *SendWorker) Work(ctx context.Context, j *river.Job[SendArgs]) error {
	s := w.Marketing
	if s.mail == nil {
		return errors.New("marketing: no mailer")
	}
	ctx, err := s.forStore(ctx, j.Args.ID)
	if err != nil {
		return err
	}
	if j.Args.MessageID != nil {
		_, err := s.deliver(ctx, j.Args.ID, nil, j.Args.MessageID)
		return err
	}
	if j.Args.CampaignID == nil {
		return nil
	}
	n, err := s.deliver(ctx, j.Args.ID, j.Args.CampaignID, nil)
	if err != nil {
		return err
	}
	if n == 0 {
		return s.finishCampaign(ctx, *j.Args.CampaignID)
	}
	// More to send: the next batch is a new job (keeps each one short).
	_, err = s.jobs.Insert(ctx, SendArgs{Store: j.Args.Store, CampaignID: j.Args.CampaignID, Batch: j.Args.Batch + 1}, nil)
	return err
}

type queued struct {
	ID         uuid.UUID
	CampaignID *uuid.UUID
	FlowID     *uuid.UUID
	FlowStep   *int
	CustomerID uuid.UUID
	Email      string
	Locale     string
	Token      string
	Vars       map[string]string
	FirstName  string
	LastName   string
	Consent    string
}

// deliver sends up to a batch of queued messages; it returns how many it
// handled (0: the campaign is done).
func (s *Service) deliver(ctx context.Context, storeID uuid.UUID, campaignID, messageID *uuid.UUID) (int, error) {
	var list []queued
	var subject, preheader, utm string
	var content Content
	var b brand
	var replyTo string
	var stop bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		where, arg := "m.campaign_id = $1", any(campaignID)
		if messageID != nil {
			where, arg = "m.id = $1", any(messageID)
		}
		rows, err := tx.Query(ctx, `SELECT m.id, m.campaign_id, m.flow_id, m.flow_step, m.customer_id, m.email::text, m.locale, m.token, m.vars,
			c.first_name, c.last_name, c.email_marketing_state
			FROM marketing_messages m JOIN customers c ON c.store_id = m.store_id AND c.id = m.customer_id
			WHERE `+where+` AND m.status = 'queued' ORDER BY m.id LIMIT $2`, arg, sendBatch)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (queued, error) {
			var q queued
			var vars []byte
			err := r.Scan(&q.ID, &q.CampaignID, &q.FlowID, &q.FlowStep, &q.CustomerID, &q.Email, &q.Locale, &q.Token, &vars,
				&q.FirstName, &q.LastName, &q.Consent)
			_ = json.Unmarshal(vars, &q.Vars)
			return q, err
		})
		if err != nil || len(list) == 0 {
			return err
		}
		if campaignID != nil {
			var status string
			if err := tx.QueryRow(ctx, `SELECT status, subject, preheader, content, name FROM campaigns WHERE id = $1`, campaignID).
				Scan(&status, &subject, &preheader, &content, &utm); err != nil {
				return err
			}
			if status != "sending" {
				stop = true // cancelled meanwhile
				return nil
			}
			utm = slug(utm)
		} else {
			f, err := s.flowStepContent(ctx, tx, *list[0].FlowID, *list[0].FlowStep)
			if err != nil {
				return err
			}
			subject, preheader, content, utm = f.Subject, f.Preheader, f.Content, f.UTM
		}
		limit, used, err := s.quota(ctx, tx)
		if err != nil {
			return err
		}
		if limit > 0 && used+int64(len(list)) > limit {
			stop = true
			return s.overQuota(ctx, tx, campaignID, list, limit)
		}
		if b, err = s.loadBrand(ctx, tx, content); err != nil {
			return err
		}
		_ = tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, '') FROM store_settings`).Scan(&replyTo)
		return nil
	})
	if err != nil || stop || len(list) == 0 {
		return 0, err
	}
	sem := make(chan struct{}, sendParallel)
	var wg sync.WaitGroup
	var transient atomic.Int32
	for _, q := range list {
		sem <- struct{}{}
		wg.Add(1)
		go func(q queued) {
			defer func() { <-sem; wg.Done() }()
			status, providerID, msgErr := s.sendOne(ctx, storeID, q, b, content, subject, preheader, utm, replyTo)
			if status == "queued" {
				transient.Add(1)
			}
			if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
				_, err := tx.Exec(ctx, `UPDATE marketing_messages SET status = $2, provider_id = $3, error = $4,
					sent_at = CASE WHEN $2 = 'sent' THEN now() END WHERE id = $1`, q.ID, status, providerID, msgErr)
				return err
			}); err != nil {
				s.log.WarnContext(ctx, "marketing message", slog.Any("error", err))
			}
		}(q)
	}
	wg.Wait()
	if int(transient.Load()) == len(list) {
		return 0, errors.New("marketing: the mail provider is unavailable") // retried with backoff
	}
	return len(list), nil
}

// sendOne re-checks consent and suppression, renders and sends.
func (s *Service) sendOne(ctx context.Context, storeID uuid.UUID, q queued, b brand, c Content, subject, preheader, utm, replyTo string) (string, *string, string) {
	if q.Consent != "subscribed" {
		return "suppressed", nil, "not subscribed"
	}
	if suppressed, err := s.notify.Suppressed(ctx, storeID, q.Email); err == nil && suppressed {
		return "suppressed", nil, "address suppressed (bounce or complaint)"
	}
	vars := map[string]string{"first_name": q.FirstName, "last_name": q.LastName}
	for k, v := range q.Vars {
		vars[k] = v
	}
	base := b.ShopURL + "/.sooquna/m/"
	unsub := base + "u/" + q.Token
	html, text, err := b.render(c, renderOpts{Locale: q.Locale, Subject: subject, Preheader: preheader, Vars: vars, UTMCampaign: utm,
		Track: func(bi, i int, _ string) string {
			return base + "c/" + q.Token + "?b=" + strconv.Itoa(bi) + "&i=" + strconv.Itoa(i)
		}, OpenPixel: base + "o/" + q.Token, Unsubscribe: unsub})
	if err != nil {
		return "failed", nil, err.Error()
	}
	id, err := s.mail.Send(ctx, mailer.Message{FromName: b.Name, ReplyTo: replyTo, To: q.Email, Subject: subjectFor(subject, vars, b.Name),
		Text: text, HTML: html, Headers: map[string]string{
			"List-Unsubscribe":      "<" + unsub + ">",
			"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
			"X-Sooquna-Message":     q.ID.String(),
		}})
	if err != nil {
		if errors.Is(err, mailer.ErrPermanent) {
			return "failed", nil, err.Error()
		}
		// transient: stays queued, the next batch (or retry) tries again
		return "queued", nil, err.Error()
	}
	return "sent", &id, ""
}

// overQuota stops sending for the month and tells the owner once.
func (s *Service) overQuota(ctx context.Context, tx db.TenantTx, campaignID *uuid.UUID, list []queued, limit int64) error {
	if campaignID != nil {
		if _, err := tx.Exec(ctx, `UPDATE campaigns SET status = 'sent', sent_at = coalesce(sent_at, now()),
			stats = stats || jsonb_build_object('error', 'quota') WHERE id = $1`, campaignID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE marketing_messages SET status = 'failed', error = 'monthly quota reached'
			WHERE campaign_id = $1 AND status = 'queued'`, campaignID); err != nil {
			return err
		}
	} else {
		ids := make([]uuid.UUID, len(list))
		for i, q := range list {
			ids[i] = q.ID
		}
		if _, err := tx.Exec(ctx, `UPDATE marketing_messages SET status = 'failed', error = 'monthly quota reached' WHERE id = ANY($1)`, ids); err != nil {
			return err
		}
	}
	go func() { //nolint:contextcheck // best effort, outside the transaction
		bg := context.WithoutCancel(ctx)
		_ = s.notify.NotifyOwner(bg, tx.StoreID(), "campaign_quota", map[string]string{"limit": strconv.FormatInt(limit, 10),
			"event": time.Now().UTC().Format("2006-01")})
	}()
	return nil
}

// ---------- tracking (storefront) ----------

// StorefrontRoutes mounts opens, clicks, unsubscribes and product feeds.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Get("/.sooquna/m/o/{token}", s.httpOpen)
	r.Get("/.sooquna/m/c/{token}", s.httpClick)
	r.Get("/.sooquna/m/u/{token}", s.httpUnsubscribePage)
	r.Post("/.sooquna/m/u/{token}", s.httpUnsubscribe)
	r.Get("/.sooquna/feeds/{file}", s.httpFeed)
}

var pixelGIF = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

type trackedMessage struct {
	ID         uuid.UUID
	CampaignID *uuid.UUID
	FlowID     *uuid.UUID
	FlowStep   *int
	CustomerID uuid.UUID
	Locale     string
	Email      string
	Unsub      bool
}

func (s *Service) byToken(ctx context.Context, tx db.TenantTx, token string) (trackedMessage, error) {
	var m trackedMessage
	if len(token) < 20 || len(token) > 64 {
		return m, ErrNotFound
	}
	err := tx.QueryRow(ctx, `SELECT id, campaign_id, flow_id, flow_step, customer_id, locale, email::text, unsubscribed_at IS NOT NULL
		FROM marketing_messages WHERE token = $1`, token).Scan(&m.ID, &m.CampaignID, &m.FlowID, &m.FlowStep, &m.CustomerID, &m.Locale, &m.Email, &m.Unsub)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

func (s *Service) httpOpen(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE marketing_messages SET opened_at = now() WHERE token = $1 AND opened_at IS NULL`, chi.URLParam(r, "token"))
		return err
	})
	w.Header().Set("Content-Type", "image/gif")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	_, _ = w.Write(pixelGIF)
}

func (s *Service) httpClick(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	target := s.storefront(ctx) + "/"
	bi, _ := strconv.Atoi(r.URL.Query().Get("b"))
	i, _ := strconv.Atoi(r.URL.Query().Get("i"))
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		m, err := s.byToken(ctx, tx, chi.URLParam(r, "token"))
		if err != nil {
			return err
		}
		var c Content
		var utm string
		if m.CampaignID != nil {
			if err := tx.QueryRow(ctx, `SELECT content, name FROM campaigns WHERE id = $1`, m.CampaignID).Scan(&c, &utm); err != nil {
				return err
			}
			utm = slug(utm)
		} else if m.FlowID != nil && m.FlowStep != nil {
			f, err := s.flowStepContent(ctx, tx, *m.FlowID, *m.FlowStep)
			if err != nil {
				return err
			}
			c, utm = f.Content, f.UTM
		}
		b, err := s.loadBrand(ctx, tx, Content{Blocks: productBlocks(c)})
		if err != nil {
			return err
		}
		if link, ok := b.linkAt(c, bi, i, utm); ok {
			target = link
		}
		_, err = tx.Exec(ctx, `UPDATE marketing_messages SET clicked_at = coalesce(clicked_at, now()), opened_at = coalesce(opened_at, now()) WHERE id = $1`, m.ID)
		return err
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
}

// productBlocks: only what link resolution needs to load.
func productBlocks(c Content) []Block {
	var out []Block
	for _, b := range c.Blocks {
		if b.Type == BlockProducts {
			out = append(out, Block{Type: b.Type, ProductIDs: b.ProductIDs})
		}
	}
	return out
}

var unsubscribePage = template.Must(template.New("u").Parse(`<!doctype html><html lang="{{.Lang}}" dir="{{.Dir}}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex"><title>{{.Store}}</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#f5f5f4;font:16px/1.5 -apple-system,Segoe UI,Tahoma,Arial,sans-serif;color:#1c1917}
main{background:#fff;border-radius:12px;padding:32px;max-width:420px;margin:16px;text-align:center;box-shadow:0 1px 3px rgba(0,0,0,.08)}
h1{font-size:20px;margin:0 0 8px}p{color:#57534e;margin:0 0 20px}button,a.b{font:inherit;background:#1c1917;color:#fff;border:0;border-radius:8px;padding:12px 20px;cursor:pointer;text-decoration:none;display:inline-block}</style>
</head><body><main><h1>{{.Title}}</h1><p>{{.Body}}</p>
{{if .Form}}<form method="post"><button type="submit">{{.Button}}</button></form>{{else}}<a class="b" href="/">{{.Back}}</a>{{end}}</main></body></html>`))

var unsubscribeWords = map[string]map[string]string{
	"en": {"title": "Unsubscribe from {store}?", "body": "You'll stop getting marketing emails from {store} at {email}. Order updates still arrive.",
		"button": "Unsubscribe", "done_title": "You're unsubscribed", "done_body": "{email} won't get marketing emails from {store} anymore.",
		"back": "Back to the store", "missing": "This link is no longer valid."},
	"ar": {"title": "إلغاء الاشتراك في {store}؟", "body": "لن تصلك رسائل التسويق من {store} على {email}. تحديثات الطلبات ستصلك كالمعتاد.",
		"button": "إلغاء الاشتراك", "done_title": "تم إلغاء اشتراكك", "done_body": "لن تصل رسائل التسويق من {store} إلى {email} بعد الآن.",
		"back": "العودة إلى المتجر", "missing": "هذا الرابط لم يعد صالحاً."},
}

func (s *Service) unsubscribeView(w http.ResponseWriter, r *http.Request, m trackedMessage, done bool, found bool) {
	loc := baseLang(m.Locale)
	ws, ok := unsubscribeWords[loc]
	if !ok {
		ws, loc = unsubscribeWords["en"], "en"
	}
	store := current(r.Context()).Name
	rep := strings.NewReplacer("{store}", store, "{email}", m.Email)
	d := map[string]any{"Lang": loc, "Dir": "ltr", "Store": store, "Back": ws["back"]}
	if loc == "ar" {
		d["Dir"] = "rtl"
	}
	switch {
	case !found:
		d["Title"], d["Body"] = store, ws["missing"]
	case done:
		d["Title"], d["Body"] = rep.Replace(ws["done_title"]), rep.Replace(ws["done_body"])
	default:
		d["Title"], d["Body"], d["Button"], d["Form"] = rep.Replace(ws["title"]), rep.Replace(ws["body"]), ws["button"], true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	if !found {
		w.WriteHeader(http.StatusNotFound)
	}
	_ = unsubscribePage.Execute(w, d)
}

func (s *Service) httpUnsubscribePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var m trackedMessage
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		m, err = s.byToken(ctx, tx, chi.URLParam(r, "token"))
		return err
	})
	s.unsubscribeView(w, r, m, m.Unsub, err == nil)
}

// httpUnsubscribe is the form and RFC 8058 one-click POST.
func (s *Service) httpUnsubscribe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.limiter != nil {
		ip := httpx.ClientIP(r, s.cfg.ClientIPSource)
		if res, err := s.limiter.Allow(ctx, "mkt_unsub:"+ip.String(), ratelimit.PerMinute(30, 30)); err == nil && !res.Allowed {
			http.Error(w, "Too many requests", http.StatusTooManyRequests)
			return
		}
	}
	var m trackedMessage
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if m, err = s.byToken(ctx, tx, chi.URLParam(r, "token")); err != nil {
			return err
		}
		if m.Unsub {
			return nil
		}
		if err := s.customers.UnsubscribeEmail(ctx, tx, m.CustomerID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE marketing_messages SET unsubscribed_at = now() WHERE id = $1`, m.ID)
		return err
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		s.log.WarnContext(ctx, "unsubscribe", slog.Any("error", err))
		http.Error(w, "Something went wrong. Try again.", http.StatusInternalServerError)
		return
	}
	s.unsubscribeView(w, r, m, true, err == nil)
}

// ---------- attribution ----------

// attribute credits an order to the last marketing email its customer
// clicked within 5 days.
func (s *Service) attribute(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE marketing_messages m SET attributed_order_id = o.id, attributed_total = o.total
		FROM orders o WHERE o.id = $1 AND o.customer_id IS NOT NULL AND m.id = (
		  SELECT x.id FROM marketing_messages x WHERE x.customer_id = o.customer_id AND x.clicked_at > o.created_at - $2::interval
		    AND x.clicked_at <= o.created_at AND x.attributed_order_id IS NULL ORDER BY x.clicked_at DESC LIMIT 1)`,
		orderID, attributionWindow.String())
	return err
}

// ---------- helpers ----------

// newMessage queues one automation email inside tx.
func (s *Service) newMessage(ctx context.Context, tx db.TenantTx, flowID uuid.UUID, step int, customerID uuid.UUID, email, locale string,
	vars map[string]string) error {
	id := ids.New()
	raw, _ := json.Marshal(vars)
	if vars == nil {
		raw = []byte("{}")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO marketing_messages (store_id, id, flow_id, flow_step, customer_id, email, locale, token, vars)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tx.StoreID(), id, flowID, step, customerID, email, locale, crypto.NewToken(), raw); err != nil {
		return err
	}
	_, err := jobs.InsertForStore(ctx, s.jobs, tx, SendArgs{Store: jobs.Store{ID: tx.StoreID()}, MessageID: &id}, nil)
	return err
}

// slug makes a campaign name a utm_campaign value.
func slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r > 127:
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "email"
	}
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

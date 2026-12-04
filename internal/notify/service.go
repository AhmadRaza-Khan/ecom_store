// Package notify delivers store notifications (specs 23): transactional email
// through the outbox with a message log, suppressions and provider webhooks,
// plus in-app notifications pushed to the admin in real time.
package notify

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/notify/notifydb"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/emailart"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/platform/sample"
)

//go:embed locales/*.json
var localesFS embed.FS

// Messages is the store notification catalog. Merchant-editable Liquid
// templates replace these defaults with module 18.
var Messages = i18n.MustLoad(localesFS, "locales")

// StoreInfo is what templates need about the sending store (module 06).
type StoreInfo struct {
	Name         string
	PrimaryColor string // #rrggbb
	ContactEmail string
	Locale       string
	AdminURL     string // link to the store's admin home
	LogoURL      string // the store's logo for buyer emails; "" shows the name
}

type StoreDirectory interface {
	Info(ctx context.Context, storeID uuid.UUID) (StoreInfo, error)
}

type Service struct {
	tdb      *db.TenantDB
	platform *pgxpool.Pool // suppressions (span stores)
	jobs     *jobs.Client
	rc       redis.Cmdable
	ids      *identity.Service
	authz    *authz.Service
	stores   StoreDirectory
	log      *slog.Logger

	// WhatsApp (whatsapp.go)
	keyring       crypto.Keyring
	waGate        WhatsAppGate
	storefrontURL func(handle string) string
	// Push to staff devices (specs-v2/44).
	push       PushConfig
	vapid      *ecdsa.PrivateKey
	pushHTTP   *http.Client
	apiURL     string
	graph      string
	waHandlers []WhatsAppInbox
}

func NewService(tdb *db.TenantDB, platform *pgxpool.Pool, jc *jobs.Client, rc redis.Cmdable, ids *identity.Service, az *authz.Service, log *slog.Logger) *Service {
	return &Service{tdb: tdb, platform: platform, jobs: jc, rc: rc, ids: ids, authz: az, log: log}
}

// SetStores wires the store directory (module 06, constructed later).
func (s *Service) SetStores(d StoreDirectory) { s.stores = d }

// Email is one email to queue.
type Email struct {
	Type        string // template key, e.g. "trial_ending"
	To          string // address
	Name        string // recipient display name (greeting)
	Locale      string // recipient locale; store locale if empty
	EventID     string // idempotency key of the triggering event
	RelatedType string // e.g. "store", "order"
	RelatedID   string
	Vars        map[string]string // template placeholders
	Link        string            // action button
	Summary     *Summary          // order emails: items and totals
	// Phone also sends the message on WhatsApp (when the store has its
	// number connected and the template is approved). To may then be empty.
	Phone string
	// ButtonPath is the WhatsApp button's link on the store ("orders/<token>").
	ButtonPath string
	// Unsubscribe: a link in the footer to stop these emails (back-in-stock alerts).
	Unsubscribe string
	// Choices: a row of links under the body (review requests: ★1 … ★5).
	Choices []Choice
}

// Choice is one link in Email.Choices.
type Choice struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Summary is the order table in buyer emails (confirmation, shipping, refund).
type Summary struct {
	Lines  []SummaryLine  `json:"lines"`
	Totals []SummaryTotal `json:"totals"`
}

type SummaryLine struct {
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"` // variant, properties
	Quantity int    `json:"quantity"`
	Amount   string `json:"amount"` // formatted
	Image    string `json:"image,omitempty"`
}

type SummaryTotal struct {
	Label  string `json:"label"`
	Amount string `json:"amount"`
	Strong bool   `json:"strong,omitempty"`
}

// SendArgs is the outbox job; vars travel with the job (bodies are not stored).
type SendArgs struct {
	jobs.Store
	MessageID uuid.UUID         `json:"message_id"`
	Type      string            `json:"type"`
	Locale    string            `json:"locale"`
	Name      string            `json:"name"`
	Vars      map[string]string `json:"vars"`
	Link      string            `json:"link"`
	Summary   *Summary          `json:"summary,omitempty"`
	// Unsubscribe is the footer's opt-out link (Email.Unsubscribe).
	Unsubscribe string   `json:"unsubscribe,omitempty"`
	Choices     []Choice `json:"choices,omitempty"`
}

func (SendArgs) Kind() string { return "notify.send" }
func (SendArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 8} // exponential backoff spans ~a day
}

// Send logs and queues an email inside tx. It is idempotent per
// (event, type, recipient) and respects the store's per-type switch.
func (s *Service) Send(ctx context.Context, tx db.TenantTx, e Email) error {
	// Nothing is ever sent about sample data (specs 32), whoever acts on it.
	if isSample, err := sample.Of(ctx, tx, e.RelatedType, e.RelatedID); err != nil || isSample {
		return err
	}
	if err := s.queueWhatsApp(ctx, tx, e); err != nil {
		return err
	}
	if e.To == "" {
		return nil
	}
	q := notifydb.New(tx)
	enabled, err := q.NotificationEnabled(ctx, e.Type)
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	locale := i18n.Negotiate(e.Locale, "")
	subject := Messages.T(locale, e.Type+".subject", flatten(e.Vars)...)
	msg, err := q.InsertMessage(ctx, notifydb.InsertMessageParams{
		StoreID: tx.StoreID(), ID: ids.New(), Type: e.Type, Recipient: strings.ToLower(e.To), Locale: locale,
		Subject: subject, RelatedType: e.RelatedType, RelatedID: e.RelatedID, EventID: e.EventID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // already sent for this event
	}
	if err != nil {
		return err
	}
	_, err = jobs.InsertForStore(ctx, s.jobs, tx, SendArgs{Store: jobs.Store{ID: tx.StoreID()}, MessageID: msg.ID,
		Type: e.Type, Locale: locale, Name: e.Name, Vars: e.Vars, Link: e.Link, Summary: e.Summary, Unsubscribe: e.Unsubscribe, Choices: e.Choices}, nil)
	return err
}

func flatten(vars map[string]string) []string {
	out := make([]string, 0, len(vars)*2)
	for k, v := range vars {
		out = append(out, k, v)
	}
	return out
}

// NotifyOwner emails the store owner and adds an in-app notification
// (implements billing.Notifier). Idempotent per type+event via EventID.
func (s *Service) NotifyOwner(ctx context.Context, storeID uuid.UUID, typ string, vars map[string]string) error {
	ownerID, err := s.authz.OwnerID(ctx, storeID)
	if err != nil {
		return err
	}
	owner, err := s.ids.UserByID(ctx, ownerID)
	if err != nil {
		return err
	}
	info, err := s.info(ctx, storeID)
	if err != nil {
		return err
	}
	if vars == nil {
		vars = map[string]string{}
	}
	if _, ok := vars["store"]; !ok {
		vars["store"] = info.Name
	}
	eventID := typ + ":" + vars["event"]
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if err := s.Send(ctx, tx, Email{Type: typ, To: owner.Email, Name: owner.Name, Locale: owner.Locale, EventID: eventID,
			RelatedType: "store", RelatedID: storeID.String(), Vars: vars, Link: info.AdminURL}); err != nil {
			return err
		}
		return s.addAdmin(ctx, tx, AdminNotification{Type: typ, UserID: &ownerID,
			Title: Messages.T(info.Locale, typ+".title", flatten(vars)...), Link: info.AdminURL, Severity: severityOf(typ), Vars: vars})
	})
}

func severityOf(typ string) string {
	switch typ {
	case "trial_ended", "store_takedown", "billing_store_frozen", "billing_store_closed":
		return "critical"
	case "trial_ending", "inventory_low_stock", "webhook_disabled", "campaign_quota", "store_warning",
		"billing_payment_failed", "billing_payment_reminder", "billing_subscription_cancelled":
		return "warning"
	case "store_welcome", "collaborator_approved", "billing_payment_succeeded":
		return "success"
	}
	return "info"
}

func (s *Service) info(ctx context.Context, storeID uuid.UUID) (StoreInfo, error) {
	if s.stores == nil {
		return StoreInfo{Name: "Sooquna", Locale: "en"}, nil
	}
	return s.stores.Info(ctx, storeID)
}

// ---------- in-app ----------

type AdminNotification struct {
	Type       string
	UserID     *uuid.UUID // nil: every staff member holding Permission
	Title      string
	Body       string
	Link       string
	Severity   string
	Permission authz.Permission
	// Vars re-render Title in each viewer's language (template <type>.title).
	Vars map[string]string
}

// Notify adds an in-app notification in tx and pushes it to open admins.
func (s *Service) Notify(ctx context.Context, tx db.TenantTx, n AdminNotification) error {
	if sample.Is(ctx) {
		return nil // seeding sample orders doesn't page the staff
	}
	return s.addAdmin(ctx, tx, n)
}

func (s *Service) addAdmin(ctx context.Context, tx db.TenantTx, n AdminNotification) error {
	if n.Severity == "" {
		n.Severity = "info"
	}
	vars, err := json.Marshal(n.Vars)
	if err != nil || n.Vars == nil {
		vars = []byte("{}")
	}
	row, err := notifydb.New(tx).InsertAdminNotification(ctx, notifydb.InsertAdminNotificationParams{
		StoreID: tx.StoreID(), ID: ids.New(), UserID: n.UserID, Type: n.Type, Title: n.Title, Body: n.Body,
		Link: n.Link, Severity: n.Severity, Permission: string(n.Permission), Vars: vars,
	})
	if err != nil {
		return err
	}
	if err := s.queuePush(ctx, tx, row.ID); err != nil {
		return err
	}
	// Best effort: the row is the source of truth; the push only refreshes open admins.
	if err := events.Publish(ctx, s.rc, tx.StoreID(), "notification.created", map[string]string{"id": row.ID.String()}); err != nil {
		s.log.InfoContext(ctx, "notification push failed", slog.Any("error", err))
	}
	return nil
}

// ---------- rendering ----------

var layout = template.Must(template.New("email").Parse(`<!doctype html>
<html lang="{{.Lang}}" dir="{{.Dir}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>{{.Subject}}</title></head>
<body style="margin:0;padding:24px;background:#f5f5f4;font-family:-apple-system,Segoe UI,Tahoma,Arial,sans-serif;color:#1c1917">
<table role="presentation" width="100%" style="max-width:560px;margin:0 auto;background:#fff;border-radius:8px{{if not .Header}};border-top:4px solid {{.Color}}{{end}}">
{{if .Platform}}<tr><td style="padding:24px 32px 20px;text-align:start"><table role="presentation" width="100%"><tr>
<td style="text-align:start">{{if .Logo}}<img src="{{.Logo}}" width="160" height="37" alt="Sooquna" style="display:block;border:0;height:auto">{{else}}<span style="font-size:18px;font-weight:700">Sooquna</span>{{end}}</td>
<td style="text-align:end;font-size:13px;color:#57534e">{{.Store}}</td></tr></table></td></tr>
{{else}}<tr><td style="padding:24px 32px 20px;text-align:start">{{if .Logo}}<img src="{{.Logo}}" width="160" alt="{{.Store}}" style="display:block;border:0;width:auto;max-width:160px;max-height:56px;height:auto">{{else}}<span style="font-size:18px;font-weight:700">{{.Store}}</span>{{end}}</td></tr>{{end}}
{{if .Header}}<tr><td bgcolor="{{.Color}}" style="background:{{.Color}};padding:0;line-height:0;font-size:0"><img src="{{.Header}}" width="560" alt="" style="display:block;width:100%;max-width:560px;height:auto;border:0"></td></tr>{{end}}
<tr><td style="padding:{{if .Header}}28px{{else}}8px{{end}} 32px 32px;text-align:start">
<p style="margin:0 0 16px">{{.Greeting}}</p>
<p style="margin:0 0 24px;line-height:1.6">{{.Body}}</p>
{{with .Choices}}<p style="margin:0 0 24px;font-size:28px;letter-spacing:4px" dir="ltr">{{range .}}<a href="{{.URL}}" style="color:#f59e0b;text-decoration:none" aria-label="{{.Label}}">★</a>{{end}}</p>{{end}}
{{with .Summary}}<table role="presentation" width="100%" style="border-collapse:collapse;margin:0 0 24px;font-size:14px">
{{range .Lines}}<tr><td style="padding:8px 0;border-bottom:1px solid #e7e5e4;text-align:start">{{.Title}}{{if .Detail}}<br><span style="color:#78716c;font-size:13px">{{.Detail}}</span>{{end}}</td>
<td style="padding:8px;border-bottom:1px solid #e7e5e4;color:#57534e;white-space:nowrap">× {{.Quantity}}</td>
<td style="padding:8px 0;border-bottom:1px solid #e7e5e4;text-align:end;white-space:nowrap">{{.Amount}}</td></tr>{{end}}
{{range .Totals}}<tr><td colspan="2" style="padding:6px 0;text-align:start;{{if .Strong}}font-weight:700;font-size:16px{{else}}color:#57534e{{end}}">{{.Label}}</td>
<td style="padding:6px 0;text-align:end;white-space:nowrap;{{if .Strong}}font-weight:700;font-size:16px{{end}}">{{.Amount}}</td></tr>{{end}}
</table>{{end}}
{{if .Link}}<p style="margin:0 0 24px"><a href="{{.Link}}" style="display:inline-block;background:{{.Color}};color:{{.OnColor}};padding:12px 20px;border-radius:6px;text-decoration:none">{{.Action}}</a></p>
<p style="margin:0 0 24px;font-size:13px;color:#57534e">{{.Fallback}}<br><span dir="ltr" style="word-break:break-all">{{.Link}}</span></p>{{end}}
<p style="margin:0;font-size:12px;color:#78716c">{{.Footer}}{{if .Unsubscribe}} <a href="{{.Unsubscribe}}" style="color:#78716c">{{.UnsubscribeText}}</a>{{end}}</p>
</td></tr></table></body></html>`))

// buyerEmails go to a store's customers: they carry the store's logo and
// colour. The rest go to merchants and staff, from Sooquna.
var buyerEmails = map[string]bool{
	"customer_login_code": true, "customer_account_invite": true, "customer_password_reset": true,
	"customer_privacy_export": true, "customer_privacy_erase": true,
	"order_confirmation": true, "order_downloads": true, "cod_confirmation": true, "invoice_issued": true, "shipping_confirmation": true,
	"shipping_update": true, "out_for_delivery": true, "delivered": true, "ready_for_pickup": true,
	"order_cancelled": true, "draft_invoice": true, "refund_notification": true, "return_approved": true, "return_declined": true,
	"abandoned_checkout": true, "abandoned_checkout_discount": true, "gift_card_created": true, "gift_card_received": true,
	"back_in_stock": true, "review_request": true, "review_reward": true, "preorder_date_changed": true, "balance_due": true, "order_edited": true, "order_action_code": true,
	"store_message": true, // a workflow's email to a customer (specs-v2/55)
	// the rewards program (specs-v2/50)
	"loyalty_points_available": true, "loyalty_tier_upgraded": true, "loyalty_points_expiring": true, "loyalty_referral_reward": true,
	"loyalty_birthday": true,
}

// Render builds the localized message. A missing template is an error the
// sender records as a failure; it never blocks the business action. artBase
// is the API's URL, which serves the logo and header pictures (emailart);
// empty leaves them out.
func Render(args SendArgs, info StoreInfo, artBase string) (mailer.Message, error) {
	loc := args.Locale
	vars := flatten(args.Vars)
	if args.Vars["store"] == "" {
		vars = append(vars, "store", info.Name)
	}
	key := args.Type + ".subject"
	if Messages.T(loc, key) == key {
		return mailer.Message{}, fmt.Errorf("notify: unknown template %q", args.Type)
	}
	t := func(k string) string { return Messages.T(loc, k, vars...) }
	color, logo := info.PrimaryColor, info.LogoURL
	if !validColor(color) {
		color = "#1c1917"
	}
	platform := !buyerEmails[args.Type]
	if platform {
		color, logo = emailart.Brand, emailart.URL(artBase, emailart.Logo)
	}
	name := args.Name
	if name == "" {
		name = info.Name
	}
	d := struct {
		Lang, Dir, Subject, Store, Greeting, Body, Action, Link, Fallback, Footer string
		Unsubscribe, UnsubscribeText                                              string
		Logo, Header                                                              string
		Platform                                                                  bool
		Color, OnColor                                                            template.CSS
		Summary                                                                   *Summary
		Choices                                                                   []Choice
	}{
		OnColor: "#fff",
		Summary: args.Summary, Choices: args.Choices, Platform: platform, Logo: logo,
		Header: emailart.URL(artBase, emailart.Header(args.Type, color)),
		Lang:   loc, Dir: i18n.Dir(loc), Subject: t(args.Type + ".subject"), Store: info.Name,
		Greeting: Messages.T(loc, "layout.greeting", "name", name), Body: t(args.Type + ".body"),
		Link: args.Link, Fallback: t("layout.fallback"), Footer: t("layout.footer"), Color: template.CSS(color), //nolint:gosec // validated #rrggbb
	}
	if emailart.Ink(color) == "dark" {
		d.OnColor = "#1c1917" // a light store colour: dark button text
	}
	// Buyer emails carry their own footer (they don't manage the store).
	if k := args.Type + ".footer"; Messages.T(loc, k) != k {
		d.Footer = t(k)
	}
	if d.Link != "" {
		d.Action = t(args.Type + ".action")
	}
	if args.Unsubscribe != "" {
		d.Unsubscribe, d.UnsubscribeText = args.Unsubscribe, t("layout.unsubscribe")
	}
	var html bytes.Buffer
	if err := layout.Execute(&html, d); err != nil {
		return mailer.Message{}, err
	}
	text := d.Greeting + "\n\n" + d.Body + "\n\n"
	if d.Summary != nil {
		for _, l := range d.Summary.Lines {
			text += fmt.Sprintf("%s × %d  %s\n", l.Title, l.Quantity, l.Amount)
		}
		for _, t := range d.Summary.Totals {
			text += t.Label + ": " + t.Amount + "\n"
		}
		text += "\n"
	}
	for _, c := range d.Choices {
		text += c.Label + ": " + c.URL + "\n"
	}
	if d.Link != "" {
		text += d.Action + ": " + d.Link + "\n\n"
	}
	text += "--\n" + d.Footer + "\n"
	if d.Unsubscribe != "" {
		text += d.UnsubscribeText + ": " + d.Unsubscribe + "\n"
	}
	// The sender's name is what inboxes show (and take the avatar letter
	// from): the store to its buyers, Sooquna to merchants.
	from := info.Name
	if platform {
		from = "Sooquna"
	}
	return mailer.Message{FromName: from, ReplyTo: info.ContactEmail, Subject: d.Subject, Text: text, HTML: html.String()}, nil
}

func validColor(c string) bool {
	if len(c) != 7 || c[0] != '#' {
		return false
	}
	for _, r := range c[1:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

// Suppressed reports an address that must not be emailed (hard bounces,
// spam complaints), for senders outside the notification log (campaigns).
func (s *Service) Suppressed(ctx context.Context, storeID uuid.UUID, address string) (bool, error) {
	return notifydb.New(s.platform).IsSuppressed(ctx, notifydb.IsSuppressedParams{StoreID: &storeID, Address: strings.ToLower(address)})
}

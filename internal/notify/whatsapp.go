package notify

// WhatsApp notifications through Meta's WhatsApp Business Cloud API (the
// route Sooquna's WhatsApp integrations take). Each store connects its own
// number: phone number id, WhatsApp Business Account id, a system-user access
// token and the app secret (webhook signatures). Messages a business starts
// must use templates Meta has approved, so the platform keeps one standard
// template per notification type, submits them to the store's account in
// English and Arabic, and tracks their approval.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

const graphBase = "https://graph.facebook.com/v21.0"

// waTemplate is one standard template. Params name the values for {{1}},
// {{2}}…: "name" (the customer), "store", or a notification var.
type waTemplate struct {
	Type     string
	Category string // UTILITY | MARKETING | AUTHENTICATION (a one-time code: Meta's own text, a copy-code button)
	Params   []string
	Button   bool // a URL button ("View order")
	Example  []string
	// Version names the template ("…_v2"). Meta doesn't let an approved
	// template change, so a new layout is a new version; Prev are the older
	// ones, still sent while the new one waits for approval.
	Version int
	Prev    []waTemplate
	// QuickReplies are tap buttons; their texts are <type>.quick.<key> in
	// whatsapp/<code>.json and a tap comes back as the payload
	// "<type>:<key>:<related id>" (webhook, WAInbound.Payload).
	QuickReplies []string
	// body, buttonText and quick-reply texts by language: every platform
	// language with this template in whatsapp/<code>.json (filled at start).
	body, buttonText map[string]string
	quickText        map[string][]string
}

// Template text in every language Meta should get it in: whatsapp/<code>.json
// (docs/I18N.md). A language is submitted once its body is there.
//
//go:embed whatsapp
var whatsappFS embed.FS

var waMsgs = i18n.MustLoad(whatsappFS, "whatsapp")

func init() {
	for i := range waTemplates {
		fillTexts(&waTemplates[i])
		for j := range waTemplates[i].Prev {
			fillTexts(&waTemplates[i].Prev[j])
		}
	}
}

func fillTexts(t *waTemplate) {
	t.body, t.buttonText, t.quickText = map[string]string{}, map[string]string{}, map[string][]string{}
	for _, l := range i18n.Supported {
		if waMsgs.Has(l, t.Type+".body") || l == i18n.Default {
			t.body[l] = waMsgs.T(l, t.Type+".body")
			if t.Button || t.Category == categoryAuth {
				t.buttonText[l] = waMsgs.T(l, t.Type+".button")
			}
			for _, k := range t.QuickReplies {
				t.quickText[l] = append(t.quickText[l], waMsgs.T(l, t.Type+".quick."+k))
			}
		}
	}
}

// languages: the languages the template exists in, English first.
func (t waTemplate) languages() []string {
	out := []string{}
	for _, l := range i18n.Supported {
		if _, ok := t.body[l]; ok {
			out = append(out, l)
		}
	}
	return out
}

func (t waTemplate) version() int { return max(t.Version, 1) }

func (t waTemplate) name() string { return "sooquna_" + t.Type + "_v" + strconv.Itoa(t.version()) }

// stateKey is where a template version's approval is kept: the current
// version under its type, older ones under "<type>@v<n>".
func (t waTemplate) stateKey(current bool) string {
	if current {
		return t.Type
	}
	return t.Type + "@v" + strconv.Itoa(t.version())
}

// approved reports whether this version is approved in lang.
func (r waRow) approved(t waTemplate, current bool, lang string) bool {
	st := r.templates[t.stateKey(current)]
	return st.Name == t.name() && st.Languages[lang] == "APPROVED"
}

// pickTemplate is the template version to send for a type in lang (or
// English): the newest approved one.
func (r waRow) pickTemplate(typ, lang string) (waTemplate, string, bool) {
	t, ok := waTemplateFor(typ)
	if !ok {
		return t, "", false
	}
	for _, l := range []string{lang, "en"} {
		if r.approved(t, true, l) {
			return t, l, true
		}
		for i := len(t.Prev) - 1; i >= 0; i-- {
			if r.approved(t.Prev[i], false, l) {
				return t.Prev[i], l, true
			}
		}
	}
	return t, "", false
}

// waTemplates are the messages that can go out on WhatsApp.
var waTemplates = []waTemplate{
	{Type: "order_confirmation", Category: "UTILITY", Params: []string{"name", "order", "store"},
		Button: true, Example: []string{"Noor", "#1001", "Sahil Store"}},
	// Version 2 asks with tap buttons (specs-v2/58 §2b); version 1, the link
	// to the order page, goes out until version 2 is approved.
	{Type: "cod_confirmation", Category: "UTILITY", Params: []string{"name", "order", "total", "store"},
		Example: []string{"Noor", "#1001", "QAR 115.00", "Sahil Store"}, Version: 2,
		QuickReplies: []string{"confirm", "cancel", "address"},
		Prev: []waTemplate{{Type: "cod_confirmation", Category: "UTILITY", Params: []string{"name", "order", "total", "store"},
			Button: true, Example: []string{"Noor", "#1001", "QAR 115.00", "Sahil Store"}}}},
	{Type: "shipping_confirmation", Category: "UTILITY", Params: []string{"name", "order", "carrier", "tracking"},
		Button: true, Example: []string{"Noor", "#1001", "Aramex", "1234567890"}},
	{Type: "out_for_delivery", Category: "UTILITY", Params: []string{"name", "order"},
		Button: true, Example: []string{"Noor", "#1001"}},
	{Type: "delivered", Category: "UTILITY", Params: []string{"name", "order", "store"},
		Button: true, Example: []string{"Noor", "#1001", "Sahil Store"}},
	{Type: "ready_for_pickup", Category: "UTILITY", Params: []string{"name", "order", "location"},
		Button: true, Example: []string{"Noor", "#1001", "West Bay"}},
	// A draft order's payment link (specs 13 §4, specs-v2/58).
	{Type: "draft_invoice", Category: "UTILITY", Params: []string{"name", "store", "order", "total"},
		Button: true, Example: []string{"Noor", "Sahil Store", "#D12", "QAR 450.00"}},
	{Type: "order_cancelled", Category: "UTILITY", Params: []string{"name", "order"},
		Button: true, Example: []string{"Noor", "#1001"}},
	{Type: "refund_notification", Category: "UTILITY", Params: []string{"name", "amount", "order"},
		Button: true, Example: []string{"Noor", "QAR 50.00", "#1001"}},
	// Return requests (39): approved or declined.
	{Type: "return_approved", Category: "UTILITY", Params: []string{"name", "return", "order"},
		Button: true, Example: []string{"Noor", "#R1001-1", "#1001"}},
	{Type: "return_declined", Category: "UTILITY", Params: []string{"name", "return", "order"},
		Button: true, Example: []string{"Noor", "#R1001-1", "#1001"}},
	{Type: "back_in_stock", Category: "UTILITY", Params: []string{"product", "store"},
		Button: true, Example: []string{"Linen Shirt", "Sahil Store"}},
	// Review requests for buyers who left a phone (specs-v2/48).
	{Type: "review_request", Category: "UTILITY", Params: []string{"name", "order", "store"},
		Button: true, Example: []string{"Noor", "#1001", "Sahil Store"}},
	// Pre-orders (specs-v2/52): a new ship date, and the balance to pay.
	{Type: "preorder_date_changed", Category: "UTILITY", Params: []string{"name", "order", "date"},
		Button: true, Example: []string{"Noor", "#1001", "2026-12-20"}},
	{Type: "balance_due", Category: "UTILITY", Params: []string{"name", "order", "amount"},
		Button: true, Example: []string{"Noor", "#1001", "QAR 210.00"}},
	{Type: "abandoned_checkout", Category: "MARKETING", Params: []string{"name", "store"},
		Button: true, Example: []string{"Noor", "Sahil Store"}},
	// A customer's change to their order (specs-v2/60), and the code a guest
	// confirms it's them with.
	{Type: "order_edited", Category: "UTILITY", Params: []string{"name", "order", "total"},
		Button: true, Example: []string{"Noor", "#1001", "QAR 320.00"}},
	{Type: "order_action_code", Category: "AUTHENTICATION", Params: []string{"code"}, Example: []string{"123456"}},
	// A customer sign-in code (specs 10 §4, specs-v2/58).
	{Type: "customer_login_code", Category: "AUTHENTICATION", Params: []string{"code"}, Example: []string{"123456"}},
	// The inbox's reply outside WhatsApp's 24-hour window (whatsapp_inbox.go).
	{Type: TypeConversationFollowUp, Category: "UTILITY", Params: []string{"name", "store"},
		Example: []string{"Noor", "Sahil Store"}},
}

const categoryAuth = "AUTHENTICATION"

// WhatsAppTemplateReady reports whether a message of typ can go out on
// WhatsApp now: the store's number is connected and the template approved.
func (s *Service) WhatsAppTemplateReady(ctx context.Context, tx db.TenantTx, typ string) bool {
	r, err := loadWA(ctx, tx)
	if err != nil || !r.enabled || r.status != "connected" {
		return false
	}
	_, _, ok := r.pickTemplate(typ, i18n.Default)
	return ok
}

func waTemplateFor(typ string) (waTemplate, bool) {
	for _, t := range waTemplates {
		if t.Type == typ {
			return t, true
		}
	}
	return waTemplate{}, false
}

var (
	ErrWhatsAppOff  = errs.Conflict("whatsapp_not_connected", "Connect your WhatsApp Business number first.")
	waNumericID     = regexp.MustCompile(`^[0-9]{5,32}$`)
	errWhatsAppAuth = errors.New("whatsapp: the access token was rejected")
)

// WhatsAppGate decides whether a notification type may go out on WhatsApp
// for the store (store features: order updates, back in stock…).
type WhatsAppGate func(ctx context.Context, tx db.TenantTx, typ string) bool

// SetWhatsApp connects the keyring (credentials), the feature gate, the
// public storefront URL (button links) and the Graph API base (tests).
func (s *Service) SetWhatsApp(kr crypto.Keyring, gate WhatsAppGate, storefrontURL func(handle string) string, apiURL string) {
	s.keyring, s.waGate, s.storefrontURL, s.apiURL = kr, gate, storefrontURL, apiURL
}

// SetGraphBase points the Graph API at a test server.
func (s *Service) SetGraphBase(u string) { s.graph = u }

func (s *Service) graphURL() string {
	if s.graph != "" {
		return s.graph
	}
	return graphBase
}

type waCreds struct {
	AccessToken string `json:"access_token"`
	AppSecret   string `json:"app_secret"`
}

func waAAD(storeID uuid.UUID) []byte { return []byte("whatsapp:" + storeID.String()) }

type waTemplateState struct {
	Name      string            `json:"name"`
	Languages map[string]string `json:"languages"` // en: APPROVED | PENDING | REJECTED | ""
	Reason    string            `json:"reason,omitempty"`
}

type waRow struct {
	enabled                                    bool
	phoneID, wabaID, display, verified, verify string
	creds                                      []byte
	templates                                  map[string]waTemplateState
	status, lastError                          string
	quality, limit                             string // Meta's quality rating (GREEN…) and messaging limit (TIER_1K…)
	connectedAt                                *time.Time
	version                                    int
}

func loadWA(ctx context.Context, tx db.TenantTx) (waRow, error) {
	var r waRow
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT enabled, phone_number_id, waba_id, display_phone, verified_name, verify_token, credentials, templates, status,
		last_error, connected_at, version, quality_rating, messaging_limit FROM whatsapp_settings`).Scan(&r.enabled, &r.phoneID, &r.wabaID, &r.display,
		&r.verified, &r.verify, &r.creds, &raw, &r.status, &r.lastError, &r.connectedAt, &r.version, &r.quality, &r.limit)
	if errors.Is(err, pgx.ErrNoRows) {
		return waRow{status: "disconnected", templates: map[string]waTemplateState{}}, nil
	}
	if err != nil {
		return r, err
	}
	r.templates = map[string]waTemplateState{}
	_ = json.Unmarshal(raw, &r.templates)
	return r, nil
}

func (s *Service) waCreds(storeID uuid.UUID, r waRow) (waCreds, error) {
	var c waCreds
	if s.keyring == nil || len(r.creds) == 0 {
		return c, ErrWhatsAppOff
	}
	raw, err := s.keyring.Decrypt(r.creds, waAAD(storeID))
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(raw, &c)
}

// ---------- admin ----------

// WhatsAppTemplate is a standard template and its approval per language.
type WhatsAppTemplate struct {
	Type     string            `json:"type"`
	Name     string            `json:"name"`
	Category string            `json:"category"`
	Status   map[string]string `json:"status"` // en/ar: APPROVED | PENDING | REJECTED | ""
	Reason   string            `json:"reason,omitempty"`
	Body     map[string]string `json:"body"`
}

// WhatsAppSettings is Settings > Notifications > WhatsApp (no secrets).
type WhatsAppSettings struct {
	Enabled       bool               `json:"enabled"`
	Status        string             `json:"status"`
	LastError     string             `json:"last_error,omitempty"`
	PhoneNumberID string             `json:"phone_number_id"`
	WABAID        string             `json:"waba_id"`
	DisplayPhone  string             `json:"display_phone"`
	VerifiedName  string             `json:"verified_name"`
	HasToken      bool               `json:"has_token"`
	WebhookURL    string             `json:"webhook_url"`
	VerifyToken   string             `json:"verify_token"`
	ConnectedAt   *time.Time         `json:"connected_at"`
	Templates     []WhatsAppTemplate `json:"templates"`
	// QualityRating: GREEN | YELLOW | RED (Meta's view of the number);
	// MessagingLimit: TIER_250, TIER_1K… business-started chats a day.
	QualityRating  string `json:"quality_rating"`
	MessagingLimit string `json:"messaging_limit"`
	Version        int    `json:"version"`
}

func (s *Service) waView(storeID uuid.UUID, r waRow) WhatsAppSettings {
	out := WhatsAppSettings{Enabled: r.enabled, Status: r.status, LastError: r.lastError, PhoneNumberID: r.phoneID, WABAID: r.wabaID,
		DisplayPhone: r.display, VerifiedName: r.verified, HasToken: len(r.creds) > 0, VerifyToken: r.verify, ConnectedAt: r.connectedAt, Version: r.version,
		QualityRating: r.quality, MessagingLimit: r.limit}
	if s.apiURL != "" {
		out.WebhookURL = strings.TrimRight(s.apiURL, "/") + "/hooks/whatsapp/" + storeID.String()
	}
	for _, t := range waTemplates {
		st := r.templates[t.Type]
		v := WhatsAppTemplate{Type: t.Type, Name: t.name(), Category: t.Category, Status: map[string]string{}, Reason: st.Reason, Body: t.body}
		for _, l := range t.languages() {
			v.Status[l] = ""
		}
		for l, x := range st.Languages {
			v.Status[l] = x
		}
		out.Templates = append(out.Templates, v)
	}
	return out
}

func (s *Service) WhatsApp(ctx context.Context) (WhatsAppSettings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return WhatsAppSettings{}, err
	}
	sc := storeOf(ctx)
	var out WhatsAppSettings
	err := s.tdb.WithStore(ctx, sc, func(tx db.TenantTx) error {
		r, err := loadWA(ctx, tx)
		out = s.waView(sc, r)
		return err
	})
	return out, err
}

// ConnectInput connects (or reconnects) a number. Empty secrets keep the
// stored ones.
type ConnectInput struct {
	PhoneNumberID string `json:"phone_number_id"`
	WABAID        string `json:"waba_id"`
	AccessToken   string `json:"access_token"`
	AppSecret     string `json:"app_secret"`
	Version       int    `json:"version"`
}

func waFieldErr(field, msg string) error {
	return errs.Invalid("invalid_"+field, msg, errs.FieldError{Field: field, Code: "invalid", Message: msg})
}

// ConnectWhatsApp checks the credentials with Meta, then saves them.
func (s *Service) ConnectWhatsApp(ctx context.Context, in ConnectInput) (WhatsAppSettings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return WhatsAppSettings{}, err
	}
	in.PhoneNumberID, in.WABAID = strings.TrimSpace(in.PhoneNumberID), strings.TrimSpace(in.WABAID)
	in.AccessToken, in.AppSecret = strings.TrimSpace(in.AccessToken), strings.TrimSpace(in.AppSecret)
	if !waNumericID.MatchString(in.PhoneNumberID) {
		return WhatsAppSettings{}, waFieldErr("phone_number_id", "Enter the Phone number ID from WhatsApp Manager (digits only).")
	}
	if !waNumericID.MatchString(in.WABAID) {
		return WhatsAppSettings{}, waFieldErr("waba_id", "Enter the WhatsApp Business Account ID (digits only).")
	}
	if s.keyring == nil {
		return WhatsAppSettings{}, errs.Internal(errors.New("whatsapp: no keyring"))
	}
	storeID := storeOf(ctx)
	var before waRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		before, err = loadWA(ctx, tx)
		return err
	}); err != nil {
		return WhatsAppSettings{}, err
	}
	if before.version != in.Version && before.version != 0 {
		return WhatsAppSettings{}, errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
	}
	creds := waCreds{AccessToken: in.AccessToken, AppSecret: in.AppSecret}
	if old, err := s.waCreds(storeID, before); err == nil {
		if creds.AccessToken == "" {
			creds.AccessToken = old.AccessToken
		}
		if creds.AppSecret == "" {
			creds.AppSecret = old.AppSecret
		}
	}
	if creds.AccessToken == "" {
		return WhatsAppSettings{}, waFieldErr("access_token", "Paste a permanent access token from a system user.")
	}
	if creds.AppSecret == "" {
		return WhatsAppSettings{}, waFieldErr("app_secret", "Paste your Meta app's App secret (it signs delivery updates).")
	}
	// Ask Meta who this number is: proves the id and the token.
	var phone struct {
		Display  string `json:"display_phone_number"`
		Verified string `json:"verified_name"`
		Quality  string `json:"quality_rating"`
		Limit    string `json:"messaging_limit_tier"`
	}
	if err := s.graph1(ctx, creds.AccessToken, http.MethodGet, "/"+in.PhoneNumberID+"?fields=display_phone_number,verified_name,quality_rating,messaging_limit_tier",
		nil, &phone); err != nil {
		return WhatsAppSettings{}, waFieldErr("access_token", "Meta didn't accept these details: "+err.Error())
	}
	raw, _ := json.Marshal(creds) //nolint:gosec // encrypted on the next line, never stored or logged in clear
	enc, err := s.keyring.Encrypt(raw, waAAD(storeID))
	if err != nil {
		return WhatsAppSettings{}, err
	}
	verify := before.verify
	if verify == "" {
		verify = crypto.NewToken()
	}
	var out WhatsAppSettings
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		quality := strings.ToUpper(phone.Quality)
		if _, ok := qualityRank[quality]; !ok {
			quality = ""
		}
		if _, err := tx.Exec(ctx, `INSERT INTO whatsapp_settings (store_id, enabled, phone_number_id, waba_id, display_phone, verified_name, credentials,
			  verify_token, status, last_error, connected_at, quality_rating, messaging_limit, quality_checked_at)
			VALUES ($1, true, $2, $3, $4, $5, $6, $7, 'connected', '', now(), $8, $9, now())
			ON CONFLICT (store_id) DO UPDATE SET enabled = true, phone_number_id = $2, waba_id = $3, display_phone = $4, verified_name = $5,
			  credentials = $6, verify_token = $7, status = 'connected', last_error = '', connected_at = now(),
			  quality_rating = $8, messaging_limit = $9, quality_checked_at = now(),
			  templates = CASE WHEN whatsapp_settings.waba_id = $3 THEN whatsapp_settings.templates ELSE '{}' END,
			  version = whatsapp_settings.version + 1`,
			storeID, in.PhoneNumberID, in.WABAID, phone.Display, phone.Verified, enc, verify, quality, clipStr(strings.ToUpper(phone.Limit), 32)); err != nil {
			return err
		}
		r, err := loadWA(ctx, tx)
		out = s.waView(storeID, r)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp.connected", ResourceType: "store", ResourceID: storeID.String(),
			Metadata: map[string]any{"phone": phone.Display, "waba_id": in.WABAID}})
	})
	return out, err
}

// SetWhatsAppEnabled pauses or resumes WhatsApp messages.
func (s *Service) SetWhatsAppEnabled(ctx context.Context, enabled bool, version int) (WhatsAppSettings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return WhatsAppSettings{}, err
	}
	storeID := storeOf(ctx)
	var out WhatsAppSettings
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE whatsapp_settings SET enabled = $1, version = version + 1 WHERE version = $2 AND status <> 'disconnected'`, enabled, version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		r, err := loadWA(ctx, tx)
		out = s.waView(storeID, r)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp.updated", ResourceType: "store", ResourceID: storeID.String(),
			Metadata: map[string]any{"enabled": enabled}})
	})
	return out, err
}

// DisconnectWhatsApp forgets the number and its credentials.
func (s *Service) DisconnectWhatsApp(ctx context.Context) error {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return err
	}
	storeID := storeOf(ctx)
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE whatsapp_settings SET enabled = false, credentials = NULL, status = 'disconnected', templates = '{}',
			version = version + 1`); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp.disconnected", ResourceType: "store", ResourceID: storeID.String()})
	})
}

func (s *Service) connected(ctx context.Context) (uuid.UUID, waRow, waCreds, error) {
	storeID := storeOf(ctx)
	var r waRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		r, err = loadWA(ctx, tx)
		return err
	}); err != nil {
		return storeID, r, waCreds{}, err
	}
	if r.status == "disconnected" {
		return storeID, r, waCreds{}, ErrWhatsAppOff
	}
	c, err := s.waCreds(storeID, r)
	return storeID, r, c, err
}

// SubmitTemplates sends the standard templates to the store's WhatsApp
// Business Account for Meta's review (English and Arabic). Templates
// already there are left as they are.
func (s *Service) SubmitTemplates(ctx context.Context) (WhatsAppSettings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return WhatsAppSettings{}, err
	}
	storeID, r, creds, err := s.connected(ctx)
	if err != nil {
		return WhatsAppSettings{}, err
	}
	base := ""
	if s.storefrontURL != nil {
		// One fixed base for every button (shop and hosted paths): the
		// platform address, which redirects to the primary domain, so a
		// domain change never needs the templates approved again.
		sc, _ := tenancy.FromContext(ctx)
		base = storelinks.Platform(s.storefrontURL(sc.Handle)).Hosted() + "/"
	}
	for _, t := range waTemplates {
		// The stored state is an older version's: keep it (still sent until
		// this one is approved) and start the new version's.
		if cur, ok := r.templates[t.Type]; ok && cur.Name != "" && cur.Name != t.name() {
			for _, p := range t.Prev {
				if p.name() == cur.Name {
					r.templates[p.stateKey(false)] = cur
				}
			}
			r.templates[t.Type] = waTemplateState{Name: t.name(), Languages: map[string]string{}}
		}
		for _, lang := range t.languages() {
			if st := r.templates[t.Type].Languages[lang]; st == "APPROVED" || st == "PENDING" {
				continue
			}
			comps := []map[string]any{{"type": "BODY", "text": t.body[lang], "example": map[string]any{"body_text": [][]string{t.Example}}}}
			if t.Category == categoryAuth { // Meta writes the text; the code expires with the challenge
				comps = []map[string]any{{"type": "BODY", "add_security_recommendation": true}, {"type": "FOOTER", "code_expiration_minutes": 10},
					{"type": "BUTTONS", "buttons": []map[string]any{{"type": "OTP", "otp_type": "COPY_CODE", "text": t.buttonText[lang]}}}}
			}
			if t.Button && base != "" {
				comps = append(comps, map[string]any{"type": "BUTTONS", "buttons": []map[string]any{{"type": "URL", "text": t.buttonText[lang],
					"url": base + "{{1}}", "example": []string{base + "orders/abc123"}}}})
			}
			if len(t.QuickReplies) > 0 {
				var buttons []map[string]any
				for _, text := range t.quickText[lang] {
					buttons = append(buttons, map[string]any{"type": "QUICK_REPLY", "text": text})
				}
				comps = append(comps, map[string]any{"type": "BUTTONS", "buttons": buttons})
			}
			body := map[string]any{"name": t.name(), "language": lang, "category": t.Category, "components": comps}
			var res struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}
			st := r.templates[t.Type]
			if st.Languages == nil {
				st.Languages = map[string]string{}
			}
			st.Name = t.name()
			err := s.graph1(ctx, creds.AccessToken, http.MethodPost, "/"+r.wabaID+"/message_templates", body, &res)
			var ge *graphError
			switch {
			case err == nil:
				st.Languages[lang] = cmpStr(res.Status, "PENDING")
			case errors.As(err, &ge) && ge.exists():
				st.Languages[lang] = "PENDING" // there already: the sync reads its real status
			default:
				st.Languages[lang] = "ERROR"
				st.Reason = err.Error()
			}
			r.templates[t.Type] = st
		}
	}
	return s.saveTemplates(ctx, storeID, r.templates, "whatsapp.templates_submitted")
}

// SyncTemplates reads the templates' approval from Meta.
func (s *Service) SyncTemplates(ctx context.Context) (WhatsAppSettings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return WhatsAppSettings{}, err
	}
	storeID, r, creds, err := s.connected(ctx)
	if err != nil {
		return WhatsAppSettings{}, err
	}
	var res struct {
		Data []struct {
			Name     string `json:"name"`
			Language string `json:"language"`
			Status   string `json:"status"`
			Reason   string `json:"rejected_reason"`
		} `json:"data"`
	}
	if err := s.graph1(ctx, creds.AccessToken, http.MethodGet, "/"+r.wabaID+"/message_templates?fields=name,language,status,rejected_reason&limit=250", nil, &res); err != nil {
		return WhatsAppSettings{}, errs.Conflict("whatsapp_error", "Meta: "+err.Error())
	}
	stateOf := func(t waTemplate) waTemplateState {
		st := waTemplateState{Name: t.name(), Languages: map[string]string{}}
		for _, d := range res.Data {
			if d.Name == t.name() {
				lang := strings.SplitN(d.Language, "_", 2)[0]
				st.Languages[lang] = d.Status
				if d.Reason != "" && d.Reason != "NONE" {
					st.Reason = d.Reason
				}
			}
		}
		return st
	}
	for _, t := range waTemplates {
		r.templates[t.Type] = stateOf(t)
		for _, p := range t.Prev {
			if st := stateOf(p); len(st.Languages) > 0 {
				r.templates[p.stateKey(false)] = st
			} else {
				delete(r.templates, p.stateKey(false))
			}
		}
	}
	return s.saveTemplates(ctx, storeID, r.templates, "whatsapp.templates_synced")
}

func (s *Service) saveTemplates(ctx context.Context, storeID uuid.UUID, t map[string]waTemplateState, action string) (WhatsAppSettings, error) {
	raw, _ := json.Marshal(t)
	var out WhatsAppSettings
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE whatsapp_settings SET templates = $1, version = version + 1`, raw); err != nil {
			return err
		}
		r, err := loadWA(ctx, tx)
		out = s.waView(storeID, r)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "store", ResourceID: storeID.String()})
	})
	return out, err
}

// TestWhatsApp sends Meta's built-in "hello_world" template to a number
// (it exists on every account, approved).
func (s *Service) TestWhatsApp(ctx context.Context, to string) error {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return err
	}
	_, r, creds, err := s.connected(ctx)
	if err != nil {
		return err
	}
	num := waNumber(to)
	if len(num) < 8 {
		return waFieldErr("to", "Enter a phone number with its country code, like +974 5512 3456.")
	}
	body := map[string]any{"messaging_product": "whatsapp", "to": num, "type": "template",
		"template": map[string]any{"name": "hello_world", "language": map[string]string{"code": "en_US"}}}
	if err := s.graph1(ctx, creds.AccessToken, http.MethodPost, "/"+r.phoneID+"/messages", body, nil); err != nil {
		return errs.Conflict("whatsapp_error", "Meta: "+err.Error())
	}
	return nil
}

// ---------- sending ----------

// waNumber is a phone as WhatsApp wants it: digits with the country code.
func waNumber(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return strings.TrimPrefix(b.String(), "00")
}

// WhatsAppArgs is the WhatsApp send job.
type WhatsAppArgs struct {
	jobs.Store
	MessageID uuid.UUID `json:"message_id"`
	Template  string    `json:"template"`
	Language  string    `json:"language"`
	Params    []string  `json:"params"`
	Button    string    `json:"button,omitempty"`   // URL suffix on the storefront
	Payloads  []string  `json:"payloads,omitempty"` // one per quick-reply button
}

func (WhatsAppArgs) Kind() string { return "notify.whatsapp" }
func (WhatsAppArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 6}
}

// queueWhatsApp sends e on WhatsApp too when the store has its number
// connected, the template is approved and the customer gave a phone.
func (s *Service) queueWhatsApp(ctx context.Context, tx db.TenantTx, e Email) error {
	if e.Phone == "" {
		return nil
	}
	if _, ok := waTemplateFor(e.Type); !ok {
		return nil
	}
	r, err := loadWA(ctx, tx)
	if err != nil || !r.enabled || r.status != "connected" {
		return err
	}
	var on bool
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT enabled FROM notification_settings WHERE type = $1 AND channel = 'whatsapp'), true)`, e.Type).Scan(&on); err != nil {
		return err
	}
	if !on || (s.waGate != nil && !s.waGate(ctx, tx, e.Type)) {
		return nil
	}
	t, lang, approved := r.pickTemplate(e.Type, i18n.Negotiate(e.Locale, ""))
	if !approved {
		return nil // not approved yet: email only
	}
	to := waNumber(e.Phone)
	if len(to) < 8 {
		return nil
	}
	info, err := s.info(ctx, tx.StoreID())
	if err != nil {
		return err
	}
	params := make([]string, len(t.Params))
	for i, k := range t.Params {
		var v string
		switch k {
		case "name":
			v = e.Name
			if v == "" {
				v = map[string]string{"en": "there", "ar": "عميلنا"}[lang]
			}
		case "store":
			v = info.Name
		default:
			v = e.Vars[k]
		}
		if strings.TrimSpace(v) == "" {
			v = "-"
		}
		params[i] = strings.Join(strings.Fields(v), " ") // no newlines or tabs in parameters
	}
	msg, err := insertWAMessage(ctx, tx, e, to, lang)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // already sent for this event
	}
	if err != nil {
		return err
	}
	args := WhatsAppArgs{Store: jobs.Store{ID: tx.StoreID()}, MessageID: msg, Template: t.name(), Language: lang, Params: params}
	if t.Button {
		args.Button = strings.TrimPrefix(e.ButtonPath, "/")
	}
	if t.Category == categoryAuth { // the copy-code button carries the code
		args.Button = e.Vars["code"]
	}
	for _, k := range t.QuickReplies {
		args.Payloads = append(args.Payloads, t.Type+":"+k+":"+e.RelatedID)
	}
	_, err = jobs.InsertForStore(ctx, s.jobs, tx, args, nil)
	return err
}

func insertWAMessage(ctx context.Context, tx db.TenantTx, e Email, to, lang string) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO messages (store_id, id, type, channel, recipient, locale, subject, related_type, related_id, event_id)
		VALUES ($1, $2, $3, 'whatsapp', $4, $5, '', $6, $7, $8) ON CONFLICT (store_id, event_id, type, recipient) DO NOTHING RETURNING id`,
		tx.StoreID(), ids.New(), e.Type, to, lang, e.RelatedType, e.RelatedID, e.EventID).Scan(&id)
	return id, err
}

// WhatsAppWorker delivers queued WhatsApp messages.
type WhatsAppWorker struct {
	river.WorkerDefaults[WhatsAppArgs]
	Notify *Service
}

func (w *WhatsAppWorker) Work(ctx context.Context, job *river.Job[WhatsAppArgs]) error {
	s, a := w.Notify, job.Args
	var r waRow
	var status string
	err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		if err := tx.QueryRow(ctx, `SELECT status::text FROM messages WHERE id = $1`, a.MessageID).Scan(&status); err != nil {
			return err
		}
		var err error
		r, err = loadWA(ctx, tx)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != "queued" {
		return nil
	}
	fail := func(reason string) error {
		return s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE messages SET status = 'failed', error = $2 WHERE id = $1`, a.MessageID, reason)
			return err
		})
	}
	if r.status != "connected" || !r.enabled {
		return fail("WhatsApp is not connected")
	}
	creds, err := s.waCreds(a.ID, r)
	if err != nil {
		return fail("WhatsApp credentials unavailable")
	}
	var to string
	if err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT recipient FROM messages WHERE id = $1`, a.MessageID).Scan(&to)
	}); err != nil {
		return err
	}
	params := make([]map[string]string, len(a.Params))
	for i, p := range a.Params {
		params[i] = map[string]string{"type": "text", "text": p}
	}
	comps := []map[string]any{{"type": "body", "parameters": params}}
	if a.Button != "" {
		comps = append(comps, map[string]any{"type": "button", "sub_type": "url", "index": "0",
			"parameters": []map[string]string{{"type": "text", "text": a.Button}}})
	}
	for i, p := range a.Payloads {
		comps = append(comps, map[string]any{"type": "button", "sub_type": "quick_reply", "index": strconv.Itoa(i),
			"parameters": []map[string]string{{"type": "payload", "payload": p}}})
	}
	body := map[string]any{"messaging_product": "whatsapp", "to": to, "type": "template",
		"template": map[string]any{"name": a.Template, "language": map[string]string{"code": a.Language}, "components": comps}}
	var res struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	err = s.graph1(ctx, creds.AccessToken, http.MethodPost, "/"+r.phoneID+"/messages", body, &res)
	var ge *graphError
	if errors.As(err, &ge) && ge.status < 500 && ge.status != http.StatusTooManyRequests {
		_ = fail(ge.Error())
		return river.JobCancel(err)
	}
	if err != nil {
		return err // network, Meta outage, rate limit: retried
	}
	providerID := ""
	if len(res.Messages) > 0 {
		providerID = res.Messages[0].ID
	}
	return s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE messages SET status = 'sent', provider = 'whatsapp', provider_id = $2, sent_at = now() WHERE id = $1`, a.MessageID, providerID)
		return err
	})
}

// ---------- Graph API ----------

type graphError struct {
	status  int
	Message string `json:"message"`
	Code    int    `json:"code"`
	Sub     int    `json:"error_subcode"`
}

func (e *graphError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("HTTP %d", e.status)
	}
	return e.Message
}

// exists: "a template with this name already exists in this language".
func (e *graphError) exists() bool {
	return e.Sub == 2388024 || strings.Contains(strings.ToLower(e.Message), "already exists")
}

var waClient = &http.Client{Timeout: 15 * time.Second}

func (s *Service) graph1(ctx context.Context, token, method, path string, body, into any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.graphURL()+path, rd) //nolint:gosec // Meta's Graph API; ids are validated digits
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := waClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var wrap struct {
			Error graphError `json:"error"`
		}
		_ = json.Unmarshal(raw, &wrap)
		wrap.Error.status = resp.StatusCode
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("%w: %s", errWhatsAppAuth, wrap.Error.Error())
		}
		return &wrap.Error
	}
	if into != nil && len(raw) > 0 {
		return json.Unmarshal(raw, into)
	}
	return nil
}

func cmpStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---------- webhooks ----------

// WhatsAppWebhookRoutes mounts /hooks/whatsapp/{store_id}: Meta's
// subscription check (GET) and delivery updates (POST, signed with the
// store's app secret).
func (s *Service) WhatsAppWebhookRoutes(r chi.Router) {
	r.Get("/hooks/whatsapp/{store_id}", s.httpWAVerify)
	r.Post("/hooks/whatsapp/{store_id}", s.httpWAHook)
}

func (s *Service) waRowFor(ctx context.Context, r *http.Request) (uuid.UUID, waRow, bool) {
	storeID, err := uuid.Parse(chi.URLParam(r, "store_id"))
	if err != nil {
		return storeID, waRow{}, false
	}
	var row waRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		row, err = loadWA(ctx, tx)
		return err
	}); err != nil || row.verify == "" {
		return storeID, row, false
	}
	return storeID, row, true
}

func (s *Service) httpWAVerify(w http.ResponseWriter, r *http.Request) {
	_, row, ok := s.waRowFor(r.Context(), r)
	q := r.URL.Query()
	if !ok || q.Get("hub.mode") != "subscribe" || !crypto.Equal([]byte(q.Get("hub.verify_token")), []byte(row.verify)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, q.Get("hub.challenge")) //nolint:gosec // Meta's handshake echoes it; plain text, after the verify token matched
}

type waHook struct {
	Entry []struct {
		Changes []struct {
			Field string `json:"field"`
			Value struct {
				waHookValue
				waAccountEvent
				Statuses []struct {
					ID        string `json:"id"`
					Status    string `json:"status"` // sent | delivered | read | failed
					Timestamp string `json:"timestamp"`
					Errors    []struct {
						Title string `json:"title"`
						Code  int    `json:"code"`
					} `json:"errors"`
				} `json:"statuses"`
			} `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

func (s *Service) httpWAHook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	storeID, row, ok := s.waRowFor(ctx, r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	creds, err := s.waCreds(storeID, row)
	if err != nil || !validSignature(raw, r.Header.Get("X-Hub-Signature-256"), creds.AppSecret) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	var hook waHook
	if err := json.Unmarshal(raw, &hook); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var after func(context.Context)
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var inbound []WAInbound
		var statuses []WAStatus
		for _, e := range hook.Entry {
			for _, c := range e.Changes {
				inbound = append(inbound, parseInbound(c.Value.waHookValue)...)
				for _, st := range c.Value.Statuses {
					ws := WAStatus{ProviderID: st.ID, Status: st.Status, At: time.Now().UTC()}
					if sec, err := strconv.ParseInt(st.Timestamp, 10, 64); err == nil {
						ws.At = time.Unix(sec, 0).UTC()
					}
					if len(st.Errors) > 0 {
						ws.Error = st.Errors[0].Title
					}
					statuses = append(statuses, ws)
				}
				for _, st := range c.Value.Statuses {
					var status, reason string
					switch st.Status {
					case "delivered":
						status = "delivered"
					case "read":
						status = "read"
					case "failed":
						status = "failed"
						if len(st.Errors) > 0 {
							reason = st.Errors[0].Title
						}
					default:
						continue
					}
					// Never step back: read after delivered, not the reverse.
					if _, err := tx.Exec(ctx, `UPDATE messages SET status = $2::message_status, error = nullif($3, '')
						WHERE provider = 'whatsapp' AND provider_id = $1 AND NOT (status = 'read' AND $2 = 'delivered')`, st.ID, status, reason); err != nil {
						return err
					}
				}
			}
		}
		for _, e := range hook.Entry {
			for _, c := range e.Changes {
				if err := s.accountEvent(ctx, tx, row, c.Field, c.Value.waAccountEvent); err != nil {
					return err
				}
			}
		}
		if len(inbound) == 0 && len(statuses) == 0 {
			return nil
		}
		var afters []func(context.Context)
		for _, h := range s.waHandlers {
			a, err := h.HandleWhatsApp(ctx, tx, inbound, statuses)
			if err != nil {
				return err
			}
			if a != nil {
				afters = append(afters, a)
			}
		}
		if len(afters) > 0 {
			after = func(ctx context.Context) {
				for _, a := range afters {
					a(ctx)
				}
			}
		}
		return nil
	})
	if err == nil && after != nil {
		after(ctx)
	}
	if err != nil {
		s.log.WarnContext(ctx, "whatsapp webhook", slog.Any("error", err))
		http.Error(w, "retry", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func validSignature(body []byte, header, secret string) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || secret == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	return crypto.Equal([]byte(strings.ToLower(sig)), []byte(want))
}

// ---------- admin HTTP ----------

func (s *Service) whatsAppRoutes(rt *authz.Router) {
	rt.Get("/whatsapp", authz.Decl{Permission: authz.SettingsNotifications}, s.httpWA)
	rt.Put("/whatsapp", authz.Decl{Permission: authz.SettingsNotifications}, s.httpWAConnect)
	rt.Patch("/whatsapp", authz.Decl{Permission: authz.SettingsNotifications}, s.httpWAEnable)
	rt.Delete("/whatsapp", authz.Decl{Permission: authz.SettingsNotifications}, s.httpWADisconnect)
	rt.Post("/whatsapp/templates/submit", authz.Decl{Permission: authz.SettingsNotifications}, s.httpWASubmit)
	rt.Post("/whatsapp/templates/sync", authz.Decl{Permission: authz.SettingsNotifications}, s.httpWASync)
	rt.Post("/whatsapp/test", authz.Decl{Permission: authz.SettingsNotifications, NoAudit: true, Why: "sends Meta's sample message, nothing changes"}, s.httpWATest)
}

func waReply(w http.ResponseWriter, r *http.Request, v WhatsAppSettings, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Service) httpWA(w http.ResponseWriter, r *http.Request) {
	v, err := s.WhatsApp(r.Context())
	waReply(w, r, v, err)
}

func (s *Service) httpWAConnect(w http.ResponseWriter, r *http.Request) {
	var in ConnectInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	v, err := s.ConnectWhatsApp(r.Context(), in)
	waReply(w, r, v, err)
}

func (s *Service) httpWAEnable(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
		Version int  `json:"version"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	v, err := s.SetWhatsAppEnabled(r.Context(), in.Enabled, in.Version)
	waReply(w, r, v, err)
}

func (s *Service) httpWADisconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.DisconnectWhatsApp(r.Context()); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpWASubmit(w http.ResponseWriter, r *http.Request) {
	v, err := s.SubmitTemplates(r.Context())
	waReply(w, r, v, err)
}

func (s *Service) httpWASync(w http.ResponseWriter, r *http.Request) {
	v, err := s.SyncTemplates(r.Context())
	waReply(w, r, v, err)
}

func (s *Service) httpWATest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		To string `json:"to"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.TestWhatsApp(r.Context(), in.To); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"sent": true})
}

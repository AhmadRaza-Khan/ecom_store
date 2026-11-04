package analytics

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// Customer events integrations (spec 26 §5): merchants paste ids, never
// scripts. Browser pixels load from those ids (with consent); purchases
// also go server-side (Meta Conversions API, TikTok Events API, Snapchat
// Conversions API, GA4 Measurement Protocol) with the order id as the
// event id, so the platforms deduplicate the two.

type providerDef struct {
	Public  []fieldDef
	Secret  []fieldDef
	Docs    string
	Purpose string
}

type fieldDef struct {
	Key      string `json:"key"`
	Required bool   `json:"required"`
	Pattern  string `json:"pattern,omitempty"`
	re       *regexp.Regexp
}

func fd(key string, required bool, pattern string) fieldDef {
	f := fieldDef{Key: key, Required: required, Pattern: pattern}
	if pattern != "" {
		f.re = regexp.MustCompile(pattern)
	}
	return f
}

var providers = map[string]providerDef{
	"ga4": {Public: []fieldDef{fd("measurement_id", true, `^G-[A-Z0-9]{4,20}$`)}, Secret: []fieldDef{fd("api_secret", false, `^[A-Za-z0-9_\-]{10,64}$`)},
		Docs: "https://support.google.com/analytics/answer/9539598"},
	"google_ads": {Public: []fieldDef{fd("conversion_id", true, `^AW-[0-9]{6,15}$`), fd("conversion_label", false, `^[A-Za-z0-9_\-]{4,40}$`)},
		Docs: "https://support.google.com/google-ads/answer/6095821"},
	"meta": {Public: []fieldDef{fd("pixel_id", true, `^[0-9]{10,20}$`), fd("test_event_code", false, `^[A-Z0-9]{3,20}$`)},
		Secret: []fieldDef{fd("access_token", false, `^[A-Za-z0-9]{40,400}$`)}, Docs: "https://developers.facebook.com/docs/marketing-api/conversions-api/get-started"},
	"tiktok": {Public: []fieldDef{fd("pixel_id", true, `^[A-Z0-9]{15,30}$`)}, Secret: []fieldDef{fd("access_token", false, `^[A-Za-z0-9]{20,200}$`)},
		Docs: "https://business-api.tiktok.com/portal/docs?id=1771100865818625"},
	"snapchat": {Public: []fieldDef{fd("pixel_id", true, `^[a-f0-9\-]{20,40}$`)}, Secret: []fieldDef{fd("access_token", false, `^[A-Za-z0-9._\-]{20,600}$`)},
		Docs: "https://developers.snap.com/api/marketing-api/Conversions-API"},
}

var providerOrder = []string{"ga4", "google_ads", "meta", "tiktok", "snapchat"}

type Integration struct {
	Provider       string            `json:"provider"`
	Enabled        bool              `json:"enabled"`
	Config         map[string]string `json:"config"`
	HasCredentials bool              `json:"has_credentials"`
	ServerSide     bool              `json:"server_side"` // purchases also go server-side
	Fields         []fieldDef        `json:"fields"`
	SecretFields   []fieldDef        `json:"secret_fields"`
	Docs           string            `json:"docs"`
	LastError      string            `json:"last_error,omitempty"`
	Sent           int64             `json:"sent_30d"`
	Version        int               `json:"version"`
}

func credsAAD(store uuid.UUID, provider string) []byte {
	return []byte("pixel:" + store.String() + ":" + provider)
}

func (s *Service) Integrations(ctx context.Context) ([]Integration, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return nil, err
	}
	out := []Integration{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for _, p := range providerOrder {
			def := providers[p]
			in := Integration{Provider: p, Config: map[string]string{}, Fields: def.Public, SecretFields: def.Secret, Docs: def.Docs}
			var raw, creds []byte
			err := tx.QueryRow(ctx, `SELECT enabled, config, credentials, last_error, version FROM customer_event_integrations WHERE provider = $1`, p).
				Scan(&in.Enabled, &raw, &creds, &in.LastError, &in.Version)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			_ = json.Unmarshal(raw, &in.Config)
			in.HasCredentials = len(creds) > 0
			in.ServerSide = in.HasCredentials && in.Enabled
			_ = tx.QueryRow(ctx, `SELECT count(*) FROM conversion_events WHERE provider = $1 AND status = 'sent' AND created_at > now() - interval '30 days'`, p).Scan(&in.Sent)
			out = append(out, in)
		}
		return nil
	})
	return out, err
}

type IntegrationInput struct {
	Enabled bool              `json:"enabled"`
	Config  map[string]string `json:"config"`
	Secrets map[string]string `json:"secrets"` // empty keeps the saved ones
	Version int               `json:"version"`
}

func (s *Service) UpdateIntegration(ctx context.Context, provider string, in IntegrationInput) (Integration, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Integration{}, err
	}
	def, ok := providers[provider]
	if !ok {
		return Integration{}, ErrNotFound
	}
	cfg := map[string]string{}
	for _, f := range def.Public {
		v := strings.TrimSpace(in.Config[f.Key])
		if v == "" {
			if f.Required && in.Enabled {
				return Integration{}, fieldErr("config."+f.Key, "required", "Enter "+f.Key+".")
			}
			continue
		}
		if f.re != nil && !f.re.MatchString(v) {
			return Integration{}, fieldErr("config."+f.Key, "invalid", "This doesn't look like a valid "+f.Key+".")
		}
		cfg[f.Key] = v
	}
	storeID := current(ctx).ID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var version int
		var credsEnc []byte
		err := tx.QueryRow(ctx, `SELECT version, credentials FROM customer_event_integrations WHERE provider = $1 FOR UPDATE`, provider).Scan(&version, &credsEnc)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if version != in.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		secrets := map[string]string{}
		if len(credsEnc) > 0 && s.keyring != nil {
			if raw, err := s.keyring.Decrypt(credsEnc, credsAAD(storeID, provider)); err == nil {
				_ = json.Unmarshal(raw, &secrets)
			}
		}
		for _, f := range def.Secret {
			v := strings.TrimSpace(in.Secrets[f.Key])
			if v == "" {
				continue
			}
			if f.re != nil && !f.re.MatchString(v) {
				return fieldErr("secrets."+f.Key, "invalid", "This doesn't look like a valid "+f.Key+".")
			}
			secrets[f.Key] = v
		}
		var enc []byte
		if len(secrets) > 0 && s.keyring != nil {
			raw, _ := json.Marshal(secrets)
			if enc, err = s.keyring.Encrypt(raw, credsAAD(storeID, provider)); err != nil {
				return err
			}
		}
		raw, _ := json.Marshal(cfg)
		if _, err := tx.Exec(ctx, `INSERT INTO customer_event_integrations (store_id, provider, enabled, config, credentials, last_error)
			VALUES ($1, $2, $3, $4, $5, '') ON CONFLICT (store_id, provider) DO UPDATE SET enabled = $3, config = $4, credentials = $5, last_error = '',
			version = customer_event_integrations.version + 1`, storeID, provider, in.Enabled, raw, enc); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer_events.integration_updated", ResourceType: "store", ResourceID: storeID.String(),
			Metadata: map[string]any{"provider": provider, "enabled": in.Enabled, "server_side": len(secrets) > 0}})
	})
	if err != nil {
		return Integration{}, err
	}
	s.purgePixels(ctx, storeID)
	list, err := s.Integrations(ctx)
	for _, i := range list {
		if i.Provider == provider {
			return i, err
		}
	}
	return Integration{}, err
}

func (s *Service) purgePixels(ctx context.Context, store uuid.UUID) {
	if s.rc != nil {
		_ = s.rc.Del(ctx, cache.ForStore(store).Key("pixels_client")).Err()
		_ = cache.ForStore(store).BumpEpoch(ctx, s.rc) // pages carry the pixel config
	}
}

// ---------- custom pixels ----------

type CustomPixel struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Code      string    `json:"code"`
	Enabled   bool      `json:"enabled"`
	Analytics bool      `json:"analytics"`
	Marketing bool      `json:"marketing"`
	UpdatedAt time.Time `json:"updated_at"`
	Version   int       `json:"version"`
}

func (s *Service) CustomPixels(ctx context.Context) ([]CustomPixel, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return nil, err
	}
	out := []CustomPixel{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, name, code, enabled, analytics, marketing, updated_at, version FROM custom_pixels ORDER BY created_at`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (CustomPixel, error) {
			var p CustomPixel
			return p, r.Scan(&p.ID, &p.Name, &p.Code, &p.Enabled, &p.Analytics, &p.Marketing, &p.UpdatedAt, &p.Version)
		})
		return err
	})
	return out, err
}

func (s *Service) SaveCustomPixel(ctx context.Context, id *uuid.UUID, in CustomPixel) (CustomPixel, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return CustomPixel{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 80 {
		return CustomPixel{}, fieldErr("name", "invalid", "Name the pixel (up to 80 characters).")
	}
	if len(in.Code) > 50000 {
		return CustomPixel{}, fieldErr("code", "too_long", "Keep the code under 50 KB.")
	}
	storeID := current(ctx).ID
	var out CustomPixel
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if id == nil {
			nid := ids.New()
			id = &nid
			if _, err := tx.Exec(ctx, `INSERT INTO custom_pixels (store_id, id, name, code, enabled, analytics, marketing) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				storeID, nid, in.Name, in.Code, in.Enabled, in.Analytics, in.Marketing); err != nil {
				return err
			}
		} else {
			tag, err := tx.Exec(ctx, `UPDATE custom_pixels SET name = $2, code = $3, enabled = $4, analytics = $5, marketing = $6, version = version + 1
				WHERE id = $1 AND version = $7`, *id, in.Name, in.Code, in.Enabled, in.Analytics, in.Marketing, in.Version)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return errs.Conflict("version_conflict", "This pixel changed or was deleted. Reload.")
			}
		}
		if err := tx.QueryRow(ctx, `SELECT id, name, code, enabled, analytics, marketing, updated_at, version FROM custom_pixels WHERE id = $1`, *id).
			Scan(&out.ID, &out.Name, &out.Code, &out.Enabled, &out.Analytics, &out.Marketing, &out.UpdatedAt, &out.Version); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer_events.custom_pixel_saved", ResourceType: "store", ResourceID: storeID.String(),
			Metadata: map[string]any{"pixel": out.Name, "enabled": out.Enabled}})
	})
	if err == nil {
		s.purgePixels(ctx, storeID)
	}
	return out, err
}

func (s *Service) DeleteCustomPixel(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return err
	}
	storeID := current(ctx).ID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM custom_pixels WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer_events.custom_pixel_deleted", ResourceType: "store", ResourceID: storeID.String()})
	})
	if err == nil {
		s.purgePixels(ctx, storeID)
	}
	return err
}

// ---------- server-side conversions ----------

// ConversionArgs sends one purchase to one platform.
type ConversionArgs struct {
	jobs.Store
	Provider string    `json:"provider"`
	OrderID  uuid.UUID `json:"order_id"`
}

func (ConversionArgs) Kind() string { return "analytics.conversion" }
func (ConversionArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 8}
}

// SubscribeConversions queues purchases for the integrations that have a
// server token (worker).
func (s *Service) SubscribeConversions(bus *outbox.Bus) {
	bus.Subscribe("analytics.conversions", "order.created", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an order id: nothing to send
		}
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err // sample data has no outside effects (specs 32)
		}
		rows, err := tx.Query(ctx, `SELECT provider FROM customer_event_integrations WHERE enabled AND credentials IS NOT NULL`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, p := range list {
			if p == "google_ads" {
				continue // Google Ads imports from GA4 (no server token here)
			}
			tag, err := tx.Exec(ctx, `INSERT INTO conversion_events (store_id, provider, event_id, order_id) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
				tx.StoreID(), p, id.String(), id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ConversionArgs{Store: jobs.Store{ID: tx.StoreID()}, Provider: p, OrderID: id}, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

type ConversionWorker struct {
	river.WorkerDefaults[ConversionArgs]
	Analytics *Service
}

type purchase struct {
	orderID                      uuid.UUID
	name, email, phone, currency string
	total                        int64
	ip, ua, url                  string
	visitor                      *uuid.UUID
	at                           time.Time
	items                        []purchaseItem
}

type purchaseItem struct {
	ID, Title string
	Quantity  int64
	Price     int64
}

func hashed(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return ""
	}
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

func digits(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (w *ConversionWorker) Work(ctx context.Context, job *river.Job[ConversionArgs]) error {
	s, a := w.Analytics, job.Args
	ctx, err := s.forStore(ctx, a.ID)
	if err != nil {
		return err
	}
	var p purchase
	var cfg map[string]string
	var secrets map[string]string
	err = s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		var raw, enc []byte
		if err := tx.QueryRow(ctx, `SELECT config, credentials FROM customer_event_integrations WHERE provider = $1 AND enabled`, a.Provider).Scan(&raw, &enc); err != nil {
			return err
		}
		_ = json.Unmarshal(raw, &cfg)
		if s.keyring == nil || len(enc) == 0 {
			return errors.New("no credentials")
		}
		dec, err := s.keyring.Decrypt(enc, credsAAD(a.ID, a.Provider))
		if err != nil {
			return err
		}
		_ = json.Unmarshal(dec, &secrets)
		var ip *string
		if err := tx.QueryRow(ctx, `SELECT o.id, o.name, coalesce(o.email, ''), coalesce(o.phone, ''), o.currency, o.total, o.processed_at,
			  host(c.ip), coalesce(c.user_agent, ''), (SELECT s.visitor_id FROM analytics_sessions s WHERE s.id = c.analytics_session)
			FROM orders o LEFT JOIN checkouts c ON c.store_id = o.store_id AND c.id = o.checkout_id WHERE o.id = $1`, a.OrderID).
			Scan(&p.orderID, &p.name, &p.email, &p.phone, &p.currency, &p.total, &p.at, &ip, &p.ua, &p.visitor); err != nil {
			return err
		}
		if ip != nil {
			p.ip = *ip
		}
		rows, err := tx.Query(ctx, `SELECT coalesce(product_id::text, id::text), title, quantity, price FROM order_lines WHERE order_id = $1 ORDER BY position`, a.OrderID)
		if err != nil {
			return err
		}
		p.items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (purchaseItem, error) {
			var it purchaseItem
			return it, r.Scan(&it.ID, &it.Title, &it.Quantity, &it.Price)
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.cfg.StorefrontURL != nil {
		p.url = storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle)).Checkout()
	}
	sendErr := s.sendConversion(ctx, a.Provider, cfg, secrets, p)
	status, msg := "sent", ""
	if sendErr != nil {
		status, msg = "failed", sendErr.Error()
	}
	if err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE conversion_events SET status = $3, error = $4, sent_at = now() WHERE provider = $1 AND event_id = $2`,
			a.Provider, a.OrderID.String(), status, msg); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE customer_event_integrations SET last_error = $2 WHERE provider = $1`, a.Provider, msg)
		return err
	}); err != nil {
		return err
	}
	var perm *permanentErr
	if errors.As(sendErr, &perm) {
		return river.JobCancel(sendErr)
	}
	return sendErr
}

type permanentErr struct{ msg string }

func (e *permanentErr) Error() string { return e.msg }

var convClient = &http.Client{Timeout: 15 * time.Second}

func (s *Service) base(provider, def string) string {
	if b := s.conversionBase[provider]; b != "" {
		return b
	}
	return def
}

// SetConversionBase points a provider at a test server.
func (s *Service) SetConversionBase(provider, base string) { s.conversionBase[provider] = base }

func (s *Service) sendConversion(ctx context.Context, provider string, cfg, secrets map[string]string, p purchase) error {
	dec := float64(1)
	for i := 0; i < decimalsOf(p.currency); i++ {
		dec *= 10
	}
	value := float64(p.total) / dec
	eventID := p.orderID.String()
	ext := ""
	if p.visitor != nil {
		ext = hashed(p.visitor.String())
	}
	var target string
	var body any
	headers := map[string]string{}
	switch provider {
	case "meta":
		user := map[string]any{"client_ip_address": p.ip, "client_user_agent": p.ua}
		if e := hashed(p.email); e != "" {
			user["em"] = []string{e}
		}
		if ph := hashed(digits(p.phone)); ph != "" {
			user["ph"] = []string{ph}
		}
		if ext != "" {
			user["external_id"] = []string{ext}
		}
		ids := make([]string, 0, len(p.items))
		var n int64
		for _, it := range p.items {
			ids = append(ids, it.ID)
			n += it.Quantity
		}
		payload := map[string]any{"data": []any{map[string]any{"event_name": "Purchase", "event_time": p.at.Unix(), "event_id": eventID,
			"action_source": "website", "event_source_url": p.url, "user_data": user,
			"custom_data": map[string]any{"currency": p.currency, "value": value, "content_ids": ids, "content_type": "product", "num_items": n, "order_id": p.name}}}}
		if c := cfg["test_event_code"]; c != "" {
			payload["test_event_code"] = c
		}
		target = s.base("meta", "https://graph.facebook.com/v21.0") + "/" + url.PathEscape(cfg["pixel_id"]) + "/events?access_token=" + url.QueryEscape(secrets["access_token"])
		body = payload
	case "tiktok":
		contents := make([]map[string]any, 0, len(p.items))
		for _, it := range p.items {
			contents = append(contents, map[string]any{"content_id": it.ID, "quantity": it.Quantity, "price": float64(it.Price) / dec})
		}
		user := map[string]any{"ip": p.ip, "user_agent": p.ua}
		if e := hashed(p.email); e != "" {
			user["email"] = e
		}
		if ph := hashed("+" + digits(p.phone)); digits(p.phone) != "" {
			user["phone"] = ph
		}
		if ext != "" {
			user["external_id"] = ext
		}
		target = s.base("tiktok", "https://business-api.tiktok.com/open_api/v1.3") + "/event/track/"
		headers["Access-Token"] = secrets["access_token"]
		body = map[string]any{"event_source": "web", "event_source_id": cfg["pixel_id"], "data": []any{map[string]any{"event": "CompletePayment",
			"event_time": p.at.Unix(), "event_id": eventID, "user": user, "page": map[string]any{"url": p.url},
			"properties": map[string]any{"currency": p.currency, "value": value, "content_type": "product", "contents": contents, "order_id": p.name}}}}
	case "snapchat":
		user := map[string]any{"client_ip_address": p.ip, "client_user_agent": p.ua}
		if e := hashed(p.email); e != "" {
			user["em"] = []string{e}
		}
		if ph := hashed(digits(p.phone)); ph != "" {
			user["ph"] = []string{ph}
		}
		target = s.base("snapchat", "https://tr.snapchat.com/v3") + "/" + url.PathEscape(cfg["pixel_id"]) + "/events?access_token=" + url.QueryEscape(secrets["access_token"])
		body = map[string]any{"data": []any{map[string]any{"event_name": "PURCHASE", "action_source": "WEB", "event_time": p.at.Unix(), "event_id": eventID,
			"event_source_url": p.url, "user_data": user, "custom_data": map[string]any{"currency": p.currency, "value": value, "order_id": p.name}}}}
	case "ga4":
		if secrets["api_secret"] == "" {
			return &permanentErr{"GA4 needs a Measurement Protocol API secret for server-side purchases"}
		}
		client := eventID
		if p.visitor != nil {
			client = p.visitor.String()
		}
		items := []map[string]any{}
		for _, it := range p.items {
			items = append(items, map[string]any{"item_id": it.ID, "item_name": it.Title, "quantity": it.Quantity, "price": float64(it.Price) / dec})
		}
		target = s.base("ga4", "https://www.google-analytics.com") + "/mp/collect?measurement_id=" + url.QueryEscape(cfg["measurement_id"]) +
			"&api_secret=" + url.QueryEscape(secrets["api_secret"])
		body = map[string]any{"client_id": client, "events": []any{map[string]any{"name": "purchase", "params": map[string]any{
			"transaction_id": p.name, "value": value, "currency": p.currency, "items": items}}}}
	default:
		return &permanentErr{"unknown provider " + provider}
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw)) //nolint:gosec // the platforms' fixed hosts
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := convClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	resp, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("%s: HTTP %d", provider, res.StatusCode)
	}
	if res.StatusCode >= 300 {
		return &permanentErr{fmt.Sprintf("%s rejected the event (HTTP %d): %s", provider, res.StatusCode, clip(string(resp), 300))}
	}
	// TikTok answers 200 with a code.
	if provider == "tiktok" {
		var tr struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(resp, &tr) == nil && tr.Code != 0 {
			return &permanentErr{"tiktok: " + tr.Message}
		}
	}
	return nil
}

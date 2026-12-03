package apps

// Webhooks (30 §4). Domain events become topics; for each active
// subscription the payload is the resource as the subscriber would read it
// through the public API (same shape, same scopes), signed with HMAC-SHA256
// and POSTed to an HTTPS endpoint with a 5 second timeout. A failed delivery
// is retried 19 times over about 48 hours; an endpoint that keeps failing
// for 48 hours is disabled and the store owner (and the app's developer) is
// told. Each endpoint gets at most 10 deliveries in flight, and a circuit
// breaker pauses deliveries to an endpoint that keeps failing so it can't
// hold up the others.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// QueueWebhooks keeps deliveries off the general queues.
const QueueWebhooks = "webhooks"

const (
	deliveryTimeout    = 5 * time.Second
	disableAfter       = 48 * time.Hour
	endpointConcurrent = 10
	maxBody            = 512 << 10 // payloads larger than this are cut to {id, ...}
	logSnippet         = 2 << 10
)

// ---------- topics ----------

// Topic is a webhook topic and the domain events behind it.
type Topic struct {
	ownApp   bool   // only the app named in the event's app_id gets it
	Name     string `json:"name"`
	Resource string `json:"resource"` // scope an app needs to subscribe ("" = none)
	events   []string
	// path is the public API resource sent as the payload; "" sends what
	// payload() builds.
	path    func(e outbox.Event) string
	payload func(ctx context.Context, s *Service, tx db.TenantTx, e outbox.Event, fetched []byte, pii bool) (any, error)
	when    func(e outbox.Event) bool // only some events of the type
}

func byID(prefix string) func(e outbox.Event) string {
	return func(e outbox.Event) string { return prefix + "/" + e.Resource.ID }
}

// deleted sends {id} (the resource is gone).
func deleted(_ context.Context, _ *Service, _ db.TenantTx, e outbox.Event, _ []byte, _ bool) (any, error) {
	return map[string]any{"id": e.Resource.ID}, nil
}

// eventData sends what the event carries.
func eventData(_ context.Context, _ *Service, _ db.TenantTx, e outbox.Event, _ []byte, _ bool) (any, error) {
	out := map[string]any{}
	if len(e.Data) > 0 {
		if err := json.Unmarshal(e.Data, &out); err != nil {
			return nil, err
		}
	}
	out["id"] = e.Resource.ID
	return out, nil
}

// pick takes one item (by the event's data key) from a list in the order.
func pick(list, dataKey string) func(context.Context, *Service, db.TenantTx, outbox.Event, []byte, bool) (any, error) {
	return func(_ context.Context, _ *Service, _ db.TenantTx, e outbox.Event, fetched []byte, _ bool) (any, error) {
		var order map[string]any
		if err := json.Unmarshal(fetched, &order); err != nil {
			return nil, err
		}
		var data map[string]any
		_ = json.Unmarshal(e.Data, &data)
		want := fmt.Sprint(data[dataKey])
		items, _ := order[list].([]any)
		for _, it := range items {
			if m, ok := it.(map[string]any); ok && fmt.Sprint(m["id"]) == want {
				m["order_id"] = e.Resource.ID
				return m, nil
			}
		}
		return map[string]any{"id": want, "order_id": e.Resource.ID}, nil
	}
}

func domainPayload(ctx context.Context, _ *Service, tx db.TenantTx, e outbox.Event, _ []byte, _ bool) (any, error) {
	var host, status, kind string
	var primary bool
	err := tx.QueryRow(ctx, `SELECT host, status::text, kind::text, is_primary FROM domains WHERE id = $1`, e.Resource.ID).Scan(&host, &status, &kind, &primary)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]any{"id": e.Resource.ID}, nil
	}
	return map[string]any{"id": e.Resource.ID, "host": host, "status": status, "kind": kind, "is_primary": primary}, err
}

// checkoutPayload reads the checkout (contact details need read_customer_pii).
func checkoutPayload(ctx context.Context, s *Service, tx db.TenantTx, e outbox.Event, _ []byte, pii bool) (any, error) {
	var token, status, currency, email, phone, locale string
	var customerID, orderID *uuid.UUID
	var subtotal, discount, shipping, tax, total int64
	var lines []byte
	var abandoned, completed *time.Time
	var created, updated time.Time
	err := tx.QueryRow(ctx, `SELECT token, status, currency, coalesce(email, ''), coalesce(phone, ''), locale, customer_id, completed_order_id,
		subtotal, discount_total, shipping_total, tax_total, total, line_items, abandoned_at, completed_at, created_at, updated_at
		FROM checkouts WHERE id = $1`, e.Resource.ID).Scan(&token, &status, &currency, &email, &phone, &locale, &customerID, &orderID, &subtotal,
		&discount, &shipping, &tax, &total, &lines, &abandoned, &completed, &created, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]any{"id": e.Resource.ID}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": e.Resource.ID, "token": token, "status": status, "currency": currency, "locale": locale, "customer_id": customerID,
		"order_id": orderID, "subtotal": subtotal, "total_discounts": discount, "total_shipping": shipping, "total_tax": tax, "total": total,
		"line_items": json.RawMessage(lines), "abandoned_at": abandoned, "completed_at": completed, "created_at": created, "updated_at": updated,
		"recovery_url": s.links(ctx).CheckoutRecovery(token)}
	if pii {
		out["email"], out["phone"] = email, phone
	}
	return out, nil
}

// cartPayload reads the cart's lines.
func cartPayload(ctx context.Context, _ *Service, tx db.TenantTx, e outbox.Event, _ []byte, _ bool) (any, error) {
	var token, currency, note string
	var updated time.Time
	err := tx.QueryRow(ctx, `SELECT token, currency, note, updated_at FROM carts WHERE id = $1`, e.Resource.ID).Scan(&token, &currency, &note, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // gone (became an order, or expired)
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT l.line_key, l.variant_id, v.product_id, l.quantity, l.properties, v.price
		FROM cart_lines l JOIN variants v ON v.store_id = l.store_id AND v.id = l.variant_id WHERE l.cart_id = $1 ORDER BY l.position`, e.Resource.ID)
	if err != nil {
		return nil, err
	}
	type line struct {
		Key        string          `json:"key"`
		VariantID  uuid.UUID       `json:"variant_id"`
		ProductID  uuid.UUID       `json:"product_id"`
		Quantity   int             `json:"quantity"`
		Properties json.RawMessage `json:"properties"`
		Price      int64           `json:"price"`
	}
	lines, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (line, error) {
		var l line
		return l, r.Scan(&l.Key, &l.VariantID, &l.ProductID, &l.Quantity, &l.Properties, &l.Price)
	})
	if err != nil {
		return nil, err
	}
	if lines == nil {
		lines = []line{}
	}
	return map[string]any{"id": e.Resource.ID, "token": token, "currency": currency, "note": note, "line_items": lines, "updated_at": updated}, nil
}

// links is the store's customer-facing links (storelinks).
func (s *Service) links(ctx context.Context) storelinks.Links {
	if s.cfg.StorefrontURL == nil {
		return storelinks.Links{}
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle))
}

// Topics (2026-10).
var Topics = []Topic{
	{Name: "app/uninstalled", events: []string{"app.uninstalled"}, payload: eventData},
	{Name: "shop/update", events: []string{"shop.updated"}, path: func(outbox.Event) string { return "/shop" }},
	// Only to the app that started the bulk operation (specs-v2/56).
	{Name: "bulk_operations/finish", events: []string{"bulk_operation.finished"}, payload: eventData, ownApp: true},
	{Name: "products/create", Resource: "products", events: []string{"product.created"}, path: byID("/products")},
	{Name: "products/update", Resource: "products", events: []string{"product.updated", "product.published"}, path: byID("/products")},
	{Name: "products/delete", Resource: "products", events: []string{"product.deleted"}, payload: deleted},
	{Name: "collections/create", Resource: "products", events: []string{"collection.created"}, path: byID("/collections")},
	{Name: "collections/update", Resource: "products", events: []string{"collection.updated"}, path: byID("/collections")},
	{Name: "collections/delete", Resource: "products", events: []string{"collection.deleted"}, payload: deleted},
	{Name: "inventory_levels/update", Resource: "inventory", events: []string{"inventory_level.updated"},
		path: func(e outbox.Event) string { return "/inventory/levels?item_ids=" + e.Resource.ID }},
	{Name: "reviews/create", Resource: "reviews", events: []string{"review.created"}, payload: eventData},
	{Name: "reviews/update", Resource: "reviews", events: []string{"review.updated"}, payload: eventData},
	{Name: "back_in_stock_subscriptions/create", Resource: "products", events: []string{"back_in_stock_subscription.created"}, payload: eventData},
	{Name: "inventory_items/update", Resource: "inventory", events: []string{"inventory_item.updated"},
		path: func(e outbox.Event) string { return "/inventory/levels?item_ids=" + e.Resource.ID }},
	{Name: "locations/create", Resource: "locations", events: []string{"location.created"}, path: byID("/locations")},
	{Name: "locations/update", Resource: "locations", events: []string{"location.updated"}, path: byID("/locations")},
	{Name: "locations/delete", Resource: "locations", events: []string{"location.deleted"}, payload: deleted},
	{Name: "customers/create", Resource: "customers", events: []string{"customer.created"}, path: byID("/customers")},
	// Rewards program (specs-v2/50): every points change, tier changes, referrals.
	{Name: "loyalty_transactions/create", Resource: "loyalty", events: []string{"loyalty.transaction_created"}, payload: eventData},
	{Name: "loyalty_accounts/tier_changed", Resource: "loyalty", events: []string{"loyalty.tier_changed"}, payload: eventData},
	{Name: "referrals/create", Resource: "loyalty", events: []string{"referral.created"}, payload: eventData},
	{Name: "referrals/update", Resource: "loyalty", events: []string{"referral.updated"}, payload: eventData},
	{Name: "customers/update", Resource: "customers", events: []string{"customer.updated"}, path: byID("/customers")},
	{Name: "customers/delete", Resource: "customers", events: []string{"customer.deleted"}, payload: deleted},
	{Name: "customers/redact", Resource: "customers", events: []string{"customer.erased"}, payload: eventData},
	{Name: "customers/data_request", Resource: "customers", events: []string{"privacy_request.created"}, payload: eventData},
	{Name: "orders/create", Resource: "orders", events: []string{"order.created"}, path: byID("/orders")},
	{Name: "orders/updated", Resource: "orders", events: []string{"order.updated"}, path: byID("/orders")},
	{Name: "orders/edited", Resource: "orders", events: []string{"order.edited"}, path: byID("/orders")},
	{Name: "orders/paid", Resource: "orders", events: []string{"order.paid"}, path: byID("/orders")},
	{Name: "orders/cancelled", Resource: "orders", events: []string{"order.cancelled"}, path: byID("/orders")},
	{Name: "orders/fulfilled", Resource: "orders", events: []string{"order.fulfilled"}, path: byID("/orders"), when: dataIs("fulfillment_status", "fulfilled")},
	{Name: "orders/partially_fulfilled", Resource: "orders", events: []string{"order.partially_fulfilled"}, path: byID("/orders")},
	{Name: "order_transactions/create", Resource: "orders", events: []string{"order_transaction.created"}, path: byID("/orders"),
		payload: pick("transactions", "transaction_id")},
	{Name: "refunds/create", Resource: "orders", events: []string{"refund.created"}, path: byID("/orders"), payload: pick("refunds", "refund_id")},
	{Name: "fulfillments/create", Resource: "fulfillments", events: []string{"fulfillment.created"}, path: byID("/orders"),
		payload: pick("fulfillments", "fulfillment_id")},
	{Name: "fulfillments/update", Resource: "fulfillments", events: []string{"fulfillment.updated"}, path: byID("/orders"),
		payload: pick("fulfillments", "fulfillment_id")},
	{Name: "fulfillment_events/create", Resource: "fulfillments", events: []string{"fulfillment_event.created"}, payload: eventData},
	{Name: "returns/request", Resource: "returns", events: []string{"return.requested"}, path: byID("/returns")},
	{Name: "returns/update", Resource: "returns", events: []string{"return.updated"}, path: byID("/returns")},
	{Name: "draft_orders/create", Resource: "draft_orders", events: []string{"draft_order.created"}, path: byID("/draft-orders")},
	{Name: "draft_orders/update", Resource: "draft_orders", events: []string{"draft_order.updated"}, path: byID("/draft-orders")},
	{Name: "draft_orders/delete", Resource: "draft_orders", events: []string{"draft_order.deleted"}, payload: deleted},
	{Name: "checkouts/create", Resource: "orders", events: []string{"checkout.created"}, payload: checkoutPayload},
	{Name: "checkouts/update", Resource: "orders", events: []string{"checkout.updated"}, payload: checkoutPayload},
	{Name: "carts/update", Resource: "orders", events: []string{"cart.updated"}, payload: cartPayload},
	{Name: "discounts/create", Resource: "discounts", events: []string{"discount.created"}, path: byID("/discounts")},
	{Name: "discounts/update", Resource: "discounts", events: []string{"discount.updated"}, path: byID("/discounts")},
	{Name: "discounts/delete", Resource: "discounts", events: []string{"discount.deleted"}, payload: deleted},
	{Name: "gift_cards/create", Resource: "gift_cards", events: []string{"gift_card.created"}, path: byID("/gift-cards")},
	{Name: "gift_cards/update", Resource: "gift_cards", events: []string{"gift_card.updated"}, path: byID("/gift-cards")},
	{Name: "themes/publish", Resource: "themes", events: []string{"theme.published"}, path: byID("/themes")},
	{Name: "themes/update", Resource: "themes", events: []string{"theme.updated"}, path: byID("/themes")},
	{Name: "themes/delete", Resource: "themes", events: []string{"theme.deleted"}, payload: deleted},
	// Launch events (specs-v2/57): every change applied, or put back.
	{Name: "launchpad/started", Resource: "launchpad", events: []string{"launch_event.started"}, path: byID("/launch-events")},
	{Name: "launchpad/ended", Resource: "launchpad", events: []string{"launch_event.ended"}, path: byID("/launch-events")},
	// WhatsApp conversations (specs-v2/58, 30): a message received or sent,
	// then its delivery status. No phone number: the customer id.
	{Name: "whatsapp_messages/create", Resource: "customers", events: []string{"whatsapp_message.created"}, payload: eventData},
	{Name: "whatsapp_messages/update", Resource: "customers", events: []string{"whatsapp_message.updated"}, payload: eventData},
	{Name: "domains/create", events: []string{"domain.added"}, payload: domainPayload},
	{Name: "domains/update", events: []string{"domain.verified", "domain.updated", "domain.disconnected"}, payload: domainPayload},
	{Name: "domains/destroy", events: []string{"domain.removed"}, payload: deleted},
}

func TopicOf(name string) (Topic, bool) {
	for _, t := range Topics {
		if t.Name == name {
			return t, true
		}
	}
	return Topic{}, false
}

func dataIs(key, want string) func(e outbox.Event) bool {
	return func(e outbox.Event) bool {
		var data map[string]any
		_ = json.Unmarshal(e.Data, &data)
		return fmt.Sprint(data[key]) == want
	}
}

func topicsFor(e outbox.Event) []Topic {
	var out []Topic
	for _, t := range Topics {
		if slices.Contains(t.events, e.Type) && (t.when == nil || t.when(e)) {
			out = append(out, t)
		}
	}
	return out
}

// ---------- subscriptions ----------

type Subscription struct {
	ID                  uuid.UUID  `json:"id"`
	AppID               *uuid.UUID `json:"app_id"`
	AppName             string     `json:"app_name,omitempty"`
	Topic               string     `json:"topic"`
	Endpoint            string     `json:"endpoint"`
	DestinationType     string     `json:"destination_type"`       // https, eventbridge or pubsub (specs-v2/67)
	AWSRoleARN          string     `json:"aws_role_arn,omitempty"` // EventBridge: the role we assume
	APIVersion          string     `json:"api_version"`
	Fields              []string   `json:"fields"`
	MetafieldNamespaces []string   `json:"metafield_namespaces"`
	Status              string     `json:"status"`
	FailureSince        *time.Time `json:"failure_since"`
	DisabledAt          *time.Time `json:"disabled_at"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	Version             int        `json:"version"`
}

type SubscriptionInput struct {
	AppID *uuid.UUID `json:"app_id"` // admin: an app's subscription; nil: the store's own
	Topic string     `json:"topic"`
	// Endpoint is an https:// URL, an EventBridge event bus ARN or
	// pubsub://{project}:{topic} (specs-v2/67).
	Endpoint            string   `json:"endpoint"`
	AWSRoleARN          string   `json:"aws_role_arn,omitempty"` // EventBridge: the IAM role we assume to send events
	APIVersion          string   `json:"api_version"`
	Fields              []string `json:"fields"`
	MetafieldNamespaces []string `json:"metafield_namespaces"`
	Version             int      `json:"version"`
}

const subCols = `w.id, w.app_id, coalesce(a.name, ''), w.topic, w.endpoint, w.destination_type, w.api_version, w.fields, w.metafield_namespaces, w.status,
	w.failure_since, w.disabled_at, w.created_at, w.updated_at, w.version, w.destination_config_enc`

const subFrom = ` FROM webhook_subscriptions w LEFT JOIN apps a ON a.store_id = w.store_id AND a.id = w.app_id`

func (s *Service) scanSub(r pgx.CollectableRow) (Subscription, error) {
	var w Subscription
	var enc []byte
	err := r.Scan(&w.ID, &w.AppID, &w.AppName, &w.Topic, &w.Endpoint, &w.DestinationType, &w.APIVersion, &w.Fields, &w.MetafieldNamespaces, &w.Status,
		&w.FailureSince, &w.DisabledAt, &w.CreatedAt, &w.UpdatedAt, &w.Version, &enc)
	if err == nil && enc != nil {
		if c, err := s.openDest(enc, w.ID); err == nil {
			w.AWSRoleARN = c.RoleARN
		}
	}
	return w, err
}

func (s *Service) sealDest(c destConfig, sub uuid.UUID) ([]byte, error) {
	if c == (destConfig{}) {
		return nil, nil
	}
	b, _ := json.Marshal(c)
	return s.seal(string(b), sub)
}

func (s *Service) openDest(enc []byte, sub uuid.UUID) (destConfig, error) {
	var c destConfig
	if enc == nil {
		return c, nil
	}
	b, err := s.open(enc, sub)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(b), &c)
}

// subscriber decides whose subscriptions a call manages: an app through the
// public API manages its own; staff manage the store's and its apps'.
func (s *Service) subscriber(ctx context.Context, appID *uuid.UUID) (*uuid.UUID, bool, error) {
	if c, ok := CallerFrom(ctx); ok && c.AppID != uuid.Nil { // staff in the GraphQL explorer have no app
		return &c.AppID, true, nil
	}
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		if appID == nil || authz.Require(ctx, authz.AppsManage) != nil {
			return nil, false, err
		}
	}
	return appID, false, nil
}

func (in *SubscriptionInput) validate(ctx context.Context, s *Service) error {
	in.Endpoint = strings.TrimSpace(in.Endpoint)
	if _, ok := TopicOf(in.Topic); !ok {
		return fieldErr("topic", "invalid", "Unknown topic.")
	}
	if destinationType(in.Endpoint) != destHTTPS {
		if err := s.validateDestination(ctx, in); err != nil {
			return err
		}
		return in.validateRest()
	}
	in.AWSRoleARN = ""
	u, err := url.Parse(in.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(in.Endpoint) > 2048 {
		return fieldErr("endpoint", "invalid", "Use an https:// address.")
	}
	if err := s.http.CheckURL(in.Endpoint); err != nil {
		return fieldErr("endpoint", "not_allowed", "That address can't receive webhooks.")
	}
	host := u.Hostname()
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".localhost") {
		return fieldErr("endpoint", "not_allowed", "That address can't receive webhooks.")
	}
	if ip, err := netip.ParseAddr(host); err == nil && !netsafe.Allowed(ip) && (!s.allowPrivate || !ip.IsLoopback()) {
		return fieldErr("endpoint", "not_allowed", "Private and reserved network addresses can't receive webhooks.")
	}
	return in.validateRest()
}

func (in *SubscriptionInput) validateRest() error {
	if in.APIVersion == "" {
		in.APIVersion = CurrentVersion
	}
	if v, ok := VersionOf(in.APIVersion); !ok || !v.Supported(time.Now()) {
		return fieldErr("api_version", "invalid", "Choose a supported API version.")
	}
	if len(in.Fields) > 50 || len(in.MetafieldNamespaces) > 20 {
		return fieldErr("fields", "too_many", "Choose up to 50 fields and 20 namespaces.")
	}
	if in.Fields == nil {
		in.Fields = []string{}
	}
	if in.MetafieldNamespaces == nil {
		in.MetafieldNamespaces = []string{}
	}
	return nil
}

func (s *Service) Subscriptions(ctx context.Context, appID *uuid.UUID) ([]Subscription, error) {
	app, self, err := s.subscriber(ctx, appID)
	if err != nil {
		return nil, err
	}
	var out []Subscription
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		q, args := `SELECT `+subCols+subFrom+` WHERE w.app_id IS NULL ORDER BY w.created_at`, []any{}
		switch {
		case app != nil:
			q, args = `SELECT `+subCols+subFrom+` WHERE w.app_id = $1 ORDER BY w.created_at`, []any{*app}
		case !self && appID == nil:
			q = `SELECT ` + subCols + subFrom + ` ORDER BY w.app_id NULLS FIRST, w.created_at`
		}
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, s.scanSub)
		return err
	})
	if out == nil {
		out = []Subscription{}
	}
	return out, err
}

func (s *Service) subIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, app *uuid.UUID, self bool) (Subscription, error) {
	rows, err := tx.Query(ctx, `SELECT `+subCols+subFrom+` WHERE w.id = $1`, id)
	if err != nil {
		return Subscription{}, err
	}
	w, err := pgx.CollectExactlyOneRow(rows, s.scanSub)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && self && (w.AppID == nil || *w.AppID != *app)) {
		return w, errs.NotFound("webhook_not_found", "Webhook subscription not found.")
	}
	return w, err
}

// SigningKey is the store's webhook signing key: it signs the store's own
// webhooks (apps' webhooks are signed with the app's client secret).
type SigningKey struct {
	Key       string     `json:"key"`
	CreatedAt time.Time  `json:"created_at"`
	RotatedAt *time.Time `json:"rotated_at"`
}

func newSigningKey() string { return "whsec_" + random62(40) }

// signingKey reads the store's key, creating it on first use.
func (s *Service) signingKey(ctx context.Context, tx db.TenantTx) (SigningKey, error) {
	var k SigningKey
	var enc []byte
	err := tx.QueryRow(ctx, `SELECT secret_enc, created_at, rotated_at FROM webhook_signing_keys`).Scan(&enc, &k.CreatedAt, &k.RotatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		if enc, err = s.seal(newSigningKey(), tx.StoreID()); err != nil {
			return k, err
		}
		// Two first uses at once keep whichever key was stored first.
		if _, err = tx.Exec(ctx, `INSERT INTO webhook_signing_keys (store_id, secret_enc) VALUES ($1, $2) ON CONFLICT (store_id) DO NOTHING`,
			tx.StoreID(), enc); err != nil {
			return k, err
		}
		err = tx.QueryRow(ctx, `SELECT secret_enc, created_at, rotated_at FROM webhook_signing_keys`).Scan(&enc, &k.CreatedAt, &k.RotatedAt)
	}
	if err != nil {
		return k, err
	}
	k.Key, err = s.open(enc, tx.StoreID())
	return k, err
}

// Subscription reads one subscription (an app's own, or any for staff).
func (s *Service) Subscription(ctx context.Context, id uuid.UUID) (Subscription, error) {
	var out Subscription
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.subIn(ctx, tx, id, nil, false)
		if err != nil {
			return err
		}
		app, self, err := s.subscriber(ctx, cur.AppID)
		if err != nil {
			return err
		}
		out, err = s.subIn(ctx, tx, id, app, self)
		return err
	})
	return out, err
}

func (s *Service) CreateSubscription(ctx context.Context, in SubscriptionInput) (Subscription, error) {
	app, self, err := s.subscriber(ctx, in.AppID)
	if err != nil {
		return Subscription{}, err
	}
	if err := in.validate(ctx, s); err != nil {
		return Subscription{}, err
	}
	var w Subscription
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		topic, _ := TopicOf(in.Topic)
		if app != nil {
			var scopes []string
			var status string
			err := tx.QueryRow(ctx, `SELECT scopes, status FROM apps WHERE id = $1`, *app).Scan(&scopes, &status)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if status != "active" {
				return errUninstalled
			}
			if topic.Resource != "" && !authz.HasScope(scopes, topic.Resource, false) {
				return fieldErr("topic", "missing_scope", "The app needs the read_"+topic.Resource+" scope for this topic.")
			}
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM webhook_subscriptions`).Scan(&n); err != nil {
			return err
		}
		if n >= 500 {
			return fieldErr("topic", "too_many", "A store can have up to 500 webhook subscriptions.")
		}
		id := ids.New()
		if app == nil {
			if _, err := s.signingKey(ctx, tx); err != nil { // the key exists before the first delivery
				return err
			}
		}
		enc, err := s.sealDest(destConfig{RoleARN: in.AWSRoleARN}, id)
		if err != nil {
			return err
		}
		if err := s.probe(ctx, tx, id, app, in); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO webhook_subscriptions (store_id, id, app_id, topic, endpoint, api_version, fields, metafield_namespaces,
			destination_type, destination_config_enc)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, tx.StoreID(), id, app, in.Topic, in.Endpoint, in.APIVersion, in.Fields, in.MetafieldNamespaces,
			destinationType(in.Endpoint), enc)
		if err != nil {
			if isUniqueViolation(err) {
				return fieldErr("endpoint", "taken", "This endpoint already gets this topic.")
			}
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "webhook.created", ResourceType: "webhook", ResourceID: id.String(),
			Metadata: map[string]any{"topic": in.Topic, "app_id": app}}); err != nil {
			return err
		}
		w, err = s.subIn(ctx, tx, id, app, self)
		return err
	})
	return w, err
}

func (s *Service) UpdateSubscription(ctx context.Context, id uuid.UUID, in SubscriptionInput) (Subscription, error) {
	var w Subscription
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.subIn(ctx, tx, id, nil, false)
		if err != nil {
			return err
		}
		app, self, err := s.subscriber(ctx, cur.AppID)
		if err != nil {
			return err
		}
		if self && (cur.AppID == nil || *cur.AppID != *app) {
			return errs.NotFound("webhook_not_found", "Webhook subscription not found.")
		}
		in.Topic = cur.Topic
		if err := in.validate(ctx, s); err != nil {
			return err
		}
		if in.Version != 0 && in.Version != cur.Version {
			return ErrVersion
		}
		if in.Endpoint != cur.Endpoint || in.AWSRoleARN != cur.AWSRoleARN {
			if err := s.probe(ctx, tx, id, cur.AppID, in); err != nil {
				return err
			}
		}
		enc, err := s.sealDest(destConfig{RoleARN: in.AWSRoleARN}, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE webhook_subscriptions SET endpoint = $2, api_version = $3, fields = $4, metafield_namespaces = $5,
			destination_type = $6, destination_config_enc = $7, version = version + 1 WHERE id = $1`, id, in.Endpoint, in.APIVersion, in.Fields,
			in.MetafieldNamespaces, destinationType(in.Endpoint), enc); err != nil {
			if isUniqueViolation(err) {
				return fieldErr("endpoint", "taken", "This endpoint already gets this topic.")
			}
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "webhook.updated", ResourceType: "webhook", ResourceID: id.String()}); err != nil {
			return err
		}
		w, err = s.subIn(ctx, tx, id, app, self)
		return err
	})
	return w, err
}

// SetSubscriptionActive re-enables a disabled subscription (or disables one).
func (s *Service) SetSubscriptionActive(ctx context.Context, id uuid.UUID, active bool) (Subscription, error) {
	var w Subscription
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.subIn(ctx, tx, id, nil, false)
		if err != nil {
			return err
		}
		app, self, err := s.subscriber(ctx, cur.AppID)
		if err != nil {
			return err
		}
		if self && (cur.AppID == nil || *cur.AppID != *app) {
			return errs.NotFound("webhook_not_found", "Webhook subscription not found.")
		}
		q := `UPDATE webhook_subscriptions SET status = 'active', failure_since = NULL, disabled_at = NULL, version = version + 1 WHERE id = $1`
		if !active {
			q = `UPDATE webhook_subscriptions SET status = 'disabled', disabled_at = now(), version = version + 1 WHERE id = $1`
		}
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
		if active {
			_ = s.rc.Del(ctx, breakerKey(id), failKey(id)).Err()
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: map[bool]string{true: "webhook.enabled", false: "webhook.disabled"}[active],
			ResourceType: "webhook", ResourceID: id.String()}); err != nil {
			return err
		}
		w, err = s.subIn(ctx, tx, id, app, self)
		return err
	})
	return w, err
}

func (s *Service) DeleteSubscription(ctx context.Context, id uuid.UUID) error {
	return s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.subIn(ctx, tx, id, nil, false)
		if err != nil {
			return err
		}
		app, self, err := s.subscriber(ctx, cur.AppID)
		if err != nil {
			return err
		}
		if self && (cur.AppID == nil || *cur.AppID != *app) {
			return errs.NotFound("webhook_not_found", "Webhook subscription not found.")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM webhook_subscriptions WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "webhook.deleted", ResourceType: "webhook", ResourceID: id.String(),
			Metadata: map[string]any{"topic": cur.Topic}})
	})
}

// WebhookSigningKey shows the store's signing key (Settings › Notifications,
// like Sooquna's "Your webhooks will be signed with …").
func (s *Service) WebhookSigningKey(ctx context.Context) (SigningKey, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return SigningKey{}, err
	}
	var k SigningKey
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		k, err = s.signingKey(ctx, tx)
		return err
	})
	return k, err
}

// RotateSigningKey replaces the key: deliveries from now on (retries
// included) are signed with the new one.
func (s *Service) RotateSigningKey(ctx context.Context) (SigningKey, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return SigningKey{}, err
	}
	var k SigningKey
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		enc, err := s.seal(newSigningKey(), tx.StoreID())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO webhook_signing_keys (store_id, secret_enc, rotated_at) VALUES ($1, $2, now())
			ON CONFLICT (store_id) DO UPDATE SET secret_enc = excluded.secret_enc, rotated_at = now()`, tx.StoreID(), enc); err != nil {
			return err
		}
		if k, err = s.signingKey(ctx, tx); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "webhook.signing_key_rotated", ResourceType: "store", ResourceID: tx.StoreID().String()})
	})
	return k, err
}

// ---------- dispatch ----------

// Subscribe connects webhooks to every domain event (worker).
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("webhooks", "*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		topics := topicsFor(e)
		if len(topics) == 0 {
			return nil
		}
		// Sample data never reaches apps (specs 32).
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err
		}
		ctx, err := s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		for _, t := range topics {
			if t.Name == "app/uninstalled" {
				continue // sent directly when the app is uninstalled
			}
			if err := s.dispatch(ctx, tx, t, e); err != nil {
				return err
			}
		}
		return nil
	})
}

type subRow struct {
	ID         uuid.UUID
	AppID      *uuid.UUID
	Scopes     []string
	Endpoint   string
	Version    string
	Fields     []string
	Namespaces []string
}

func (s *Service) dispatch(ctx context.Context, tx db.TenantTx, t Topic, e outbox.Event) error {
	rows, err := tx.Query(ctx, `SELECT w.id, w.app_id, coalesce(a.scopes, '{}'), w.endpoint, w.api_version, w.fields, w.metafield_namespaces
		FROM webhook_subscriptions w LEFT JOIN apps a ON a.store_id = w.store_id AND a.id = w.app_id
		WHERE w.topic = $1 AND w.status = 'active' AND (w.app_id IS NULL OR a.status = 'active')`, t.Name)
	if err != nil {
		return err
	}
	subs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (subRow, error) {
		var x subRow
		return x, r.Scan(&x.ID, &x.AppID, &x.Scopes, &x.Endpoint, &x.Version, &x.Fields, &x.Namespaces)
	})
	if err != nil || len(subs) == 0 {
		return err
	}
	cache := map[string][]byte{} // per scope set: one fetch serves subscriptions that see the same thing
	var owner struct {
		AppID *uuid.UUID `json:"app_id"`
	}
	if t.ownApp {
		_ = json.Unmarshal(e.Data, &owner)
	}
	for _, sub := range subs {
		if t.ownApp && (owner.AppID == nil || sub.AppID == nil || *sub.AppID != *owner.AppID) {
			continue
		}
		if sub.AppID != nil && t.Resource != "" && !authz.HasScope(sub.Scopes, t.Resource, false) {
			continue
		}
		body, err := s.payload(ctx, tx, t, e, sub, cache)
		if err != nil {
			return err
		}
		if body == nil {
			continue // not visible to this subscriber (gone, or out of its scopes)
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, DeliverArgs{Store: jobs.Store{ID: tx.StoreID()}, SubscriptionID: sub.ID,
			EventID: e.ID, WebhookID: ids.New(), Topic: t.Name, Body: string(body), TriggeredAt: e.OccurredAt, ResourceID: e.Resource.ID}, nil); err != nil {
			return err
		}
	}
	return nil
}

// callerFor is how a subscription reads resources: an app with its scopes,
// the store's own webhooks with every read scope.
func callerFor(storeID uuid.UUID, sub subRow, version string) (Caller, authz.Effective) {
	scopes := sub.Scopes
	if sub.AppID == nil {
		scopes = make([]string, 0, len(authz.APIScopes)+2)
		scopes = append(scopes, authz.ScopeAllOrders, authz.ScopeCustomerPII)
		for _, sc := range authz.APIScopes {
			scopes = append(scopes, "read_"+sc.Key)
		}
	}
	c := Caller{StoreID: storeID, Kind: "admin", Scopes: scopes, APIVersion: version, AppName: "Webhooks"}
	if sub.AppID != nil {
		c.AppID = *sub.AppID
	}
	eff := authz.Effective{StoreID: storeID, Kind: "app", ActorName: "Webhooks", Permissions: authz.ScopePermissionsFor(scopes, false), AppID: sub.AppID}
	if !slices.Contains(scopes, authz.ScopeAllOrders) {
		since := time.Now().AddDate(0, 0, -60)
		eff.OrdersSince = &since
	}
	return c, eff
}

func (s *Service) payload(ctx context.Context, tx db.TenantTx, t Topic, e outbox.Event, sub subRow, cache map[string][]byte) ([]byte, error) {
	var fetched []byte
	if t.path != nil {
		if s.fetch == nil {
			return nil, errors.New("apps: no resource fetcher")
		}
		key := strings.Join(sub.Scopes, ",") + "|" + sub.Version
		if b, ok := cache[key]; ok {
			fetched = b
		} else {
			c, eff := callerFor(tx.StoreID(), sub, sub.Version)
			status, body, err := s.fetch(WithCaller(ctx, c), eff, t.path(e))
			if err != nil {
				return nil, err
			}
			switch {
			case status == http.StatusNotFound || status == http.StatusForbidden:
				cache[key] = nil
				return nil, nil
			case status >= 300:
				return nil, fmt.Errorf("apps: payload for %s: status %d", t.Name, status)
			}
			cache[key], fetched = body, body
		}
		if fetched == nil {
			return nil, nil
		}
	}
	var out any
	if t.payload != nil {
		pii := sub.AppID == nil || slices.Contains(sub.Scopes, authz.ScopeCustomerPII)
		v, err := t.payload(ctx, s, tx, e, fetched, pii)
		if err != nil || v == nil {
			return nil, err
		}
		out = v
	} else if err := json.Unmarshal(fetched, &out); err != nil {
		return nil, err
	}
	m, isMap := out.(map[string]any)
	if isMap && len(sub.Namespaces) > 0 && (t.Resource == "products" || t.Resource == "customers" || t.Resource == "orders") {
		m["metafields"] = s.metafields(ctx, tx, e.Resource.Type, e.Resource.ID, sub.Namespaces)
	}
	if isMap && len(sub.Fields) > 0 {
		filtered := map[string]any{}
		for _, f := range append([]string{"id", "updated_at"}, sub.Fields...) {
			if v, ok := m[f]; ok {
				filtered[f] = v
			}
		}
		out = filtered
	}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody && isMap {
		body, err = json.Marshal(map[string]any{"id": m["id"], "updated_at": m["updated_at"], "truncated": true})
	}
	return body, err
}

func (s *Service) metafields(ctx context.Context, tx db.TenantTx, ownerType, ownerID string, namespaces []string) []map[string]any {
	rows, err := tx.Query(ctx, `SELECT namespace, key, type, value FROM metafields WHERE owner_type = $1 AND owner_id::text = $2 AND namespace = ANY($3)
		ORDER BY namespace, key`, ownerType, ownerID, namespaces)
	if err != nil {
		return []map[string]any{}
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var ns, key, typ string
		var val json.RawMessage
		if rows.Scan(&ns, &key, &typ, &val) == nil {
			out = append(out, map[string]any{"namespace": ns, "key": key, "type": typ, "value": val})
		}
	}
	return out
}

// queueUninstalled sends app/uninstalled to the app (in the uninstall tx).
func (s *Service) queueUninstalled(ctx context.Context, tx db.TenantTx, a App) error {
	rows, err := tx.Query(ctx, `SELECT id FROM webhook_subscriptions WHERE app_id = $1 AND topic = 'app/uninstalled' AND status = 'active'`, a.ID)
	if err != nil {
		return err
	}
	subs, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"id": a.ID, "name": a.Name, "store_id": tx.StoreID(), "uninstalled_at": s.now().UTC()})
	for _, id := range subs {
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, DeliverArgs{Store: jobs.Store{ID: tx.StoreID()}, SubscriptionID: id, EventID: ids.New(),
			WebhookID: ids.New(), Topic: "app/uninstalled", Body: string(body), TriggeredAt: s.now().UTC()}, nil); err != nil {
			return err
		}
	}
	return nil
}

// queueShopRedact schedules shop/redact for 48 hours after an uninstall, when
// the version the store ran names a privacy.shop_redact_url. It's a privacy
// request, not a topic apps subscribe to: it goes only to that address.
func (s *Service) queueShopRedact(ctx context.Context, tx db.TenantTx, a App) error {
	var versionID *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT app_version_id FROM apps WHERE id = $1`, a.ID).Scan(&versionID); err != nil {
		return err
	}
	m, err := s.installedManifest(ctx, versionID)
	if err != nil || m == nil || m.Webhooks.Privacy.ShopRedactURL == "" {
		return err
	}
	subID := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO webhook_subscriptions (store_id, id, app_id, topic, endpoint, api_version, source)
		VALUES ($1, $2, $3, 'shop/redact', $4, $5, 'manifest')`, tx.StoreID(), subID, a.ID, m.Webhooks.Privacy.ShopRedactURL, m.APIVersion); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"store_id": tx.StoreID(), "store_handle": current(ctx).Handle, "app_id": a.ID})
	_, err = jobs.InsertForStore(ctx, s.jobs, tx, DeliverArgs{Store: jobs.Store{ID: tx.StoreID()}, SubscriptionID: subID, EventID: ids.New(),
		WebhookID: ids.New(), Topic: "shop/redact", Body: string(body), TriggeredAt: s.now().UTC()},
		&river.InsertOpts{ScheduledAt: s.now().Add(shopRedactAfter)})
	return err
}

const shopRedactAfter = 48 * time.Hour

// ---------- delivery ----------

// DeliverArgs delivers one webhook (retried with the same webhook id).
type DeliverArgs struct {
	jobs.Store
	SubscriptionID uuid.UUID `json:"subscription_id" river:"unique"`
	EventID        uuid.UUID `json:"event_id" river:"unique"`
	WebhookID      uuid.UUID `json:"webhook_id"`
	Topic          string    `json:"topic"`
	Body           string    `json:"body"`
	TriggeredAt    time.Time `json:"triggered_at"`
	Manual         bool      `json:"manual,omitempty"`
	ResourceID     string    `json:"resource_id,omitempty"` // Pub/Sub ordering key (specs-v2/67)
}

func (DeliverArgs) Kind() string { return "apps.webhook" }
func (DeliverArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueWebhooks, MaxAttempts: 20, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type DeliverWorker struct {
	river.WorkerDefaults[DeliverArgs]
	Apps *Service
}

func (w *DeliverWorker) Timeout(*river.Job[DeliverArgs]) time.Duration { return 30 * time.Second }

// NextRetry spreads 19 retries over about 48 hours: quickly at first, then
// every few hours, with jitter.
func (w *DeliverWorker) NextRetry(j *river.Job[DeliverArgs]) time.Time {
	return time.Now().Add(retryDelay(j.Attempt))
}

func retryDelay(attempt int) time.Duration {
	d := min(10*time.Second*time.Duration(1<<min(attempt, 12)), 5*time.Hour)
	return d + time.Duration(rand.Int64N(int64(d/5)+1)) //nolint:gosec // jitter
}

func (w *DeliverWorker) Work(ctx context.Context, j *river.Job[DeliverArgs]) error {
	s := w.Apps
	ctx, err := s.forStore(ctx, j.Args.ID)
	if err != nil {
		return err
	}
	return s.deliver(ctx, j.Args, j.Attempt)
}

func breakerKey(sub uuid.UUID) string { return "wh:open:" + sub.String() }
func failKey(sub uuid.UUID) string    { return "wh:fails:" + sub.String() }

type target struct {
	endpoint, version, status string
	roleARN, externalID       string // EventBridge (specs-v2/67)
	failureSince              *time.Time
	appID                     *uuid.UUID
	secret                    []byte
	developer                 string
	appName                   string
}

func (s *Service) target(ctx context.Context, tx db.TenantTx, subID uuid.UUID) (target, error) {
	var t target
	var appSecret []byte
	var partnerApp *uuid.UUID
	var destEnc []byte
	err := tx.QueryRow(ctx, `SELECT w.endpoint, w.api_version, w.status, w.failure_since, w.app_id, a.client_secret_enc, a.partner_app_id,
		coalesce(a.developer_email::text, ''), coalesce(a.name, ''), w.destination_config_enc
		FROM webhook_subscriptions w LEFT JOIN apps a ON a.store_id = w.store_id AND a.id = w.app_id WHERE w.id = $1`, subID).
		Scan(&t.endpoint, &t.version, &t.status, &t.failureSince, &t.appID, &appSecret, &partnerApp, &t.developer, &t.appName, &destEnc)
	if err != nil {
		return t, err
	}
	if destinationType(t.endpoint) == destEventBridge {
		c, err := s.openDest(destEnc, subID)
		if err != nil {
			return t, err
		}
		t.roleARN = c.RoleARN
		if t.externalID, err = s.externalID(ctx, tx); err != nil {
			return t, err
		}
	}
	var secret string
	switch {
	case t.appID == nil:
		var k SigningKey
		k, err = s.signingKey(ctx, tx)
		secret = k.Key
	case partnerApp != nil:
		secret, err = s.partnerSecret(ctx, *partnerApp)
	default:
		secret, err = s.open(appSecret, *t.appID)
	}
	t.secret = []byte(secret)
	return t, err
}

// Sign is the X-Sooquna-Hmac-Sha256 header: base64 HMAC-SHA256 of the raw body.
func Sign(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func (s *Service) deliver(ctx context.Context, a DeliverArgs, attempt int) error {
	var t target
	err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		var err error
		t, err = s.target(ctx, tx, a.SubscriptionID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted since
	}
	if err != nil {
		return err
	}
	if t.status != "active" && a.Topic != "app/uninstalled" && a.Topic != "shop/redact" {
		return nil
	}
	if a.Topic == "shop/redact" && t.appID != nil {
		// Installed again since: the store's data is in use, nothing to erase.
		var back bool
		if err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM apps x JOIN apps y ON y.partner_app_id = x.partner_app_id
				WHERE x.id = $1 AND y.status = 'active')`, *t.appID).Scan(&back)
		}); err != nil {
			return err
		}
		if back {
			return nil
		}
	}
	// Circuit breaker and per-endpoint concurrency.
	if ttl, err := s.rc.PTTL(ctx, breakerKey(a.SubscriptionID)).Result(); err == nil && ttl > 0 && !a.Manual {
		return river.JobSnooze(ttl)
	}
	host, limit := endpointHost(t.endpoint), int64(endpointConcurrent)
	if destinationType(t.endpoint) != destHTTPS {
		host, limit = t.endpoint, cloudConcurrent // a bus or topic takes far more than a web server
	}
	slot := "wh:conc:" + host
	n, err := s.rc.Incr(ctx, slot).Result()
	if err == nil {
		s.rc.Expire(ctx, slot, time.Minute)
		defer s.rc.Decr(context.WithoutCancel(ctx), slot)
		if n > limit {
			return river.JobSnooze(time.Duration(1000+rand.IntN(2000)) * time.Millisecond) //nolint:gosec // jitter
		}
	}
	res := s.post(ctx, t, a)
	if err := s.record(ctx, a, attempt, t, res); err != nil {
		return err
	}
	if res.ok {
		return nil
	}
	if a.Manual {
		return nil // a resend from the admin isn't retried
	}
	return fmt.Errorf("webhook %s: %s", a.Topic, res.summary())
}

type result struct {
	status    int
	latency   time.Duration
	headers   map[string]string
	response  string
	err       string
	ok        bool
	sentBody  string
	startedAt time.Time
}

func (r result) summary() string {
	if r.err != "" {
		return r.err
	}
	return "status " + strconv.Itoa(r.status)
}

func endpointHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return strings.ToLower(u.Host)
}

func (s *Service) post(ctx context.Context, t target, a DeliverArgs) result {
	r := s.send(ctx, t, a)
	outcome := "success"
	if !r.ok {
		outcome = "failure"
	}
	deliveriesByDestination.WithLabelValues(destinationType(t.endpoint), outcome).Inc()
	return r
}

func (s *Service) send(ctx context.Context, t target, a DeliverArgs) result {
	body := []byte(a.Body)
	sc := current(ctx)
	headers := map[string]string{
		"Content-Type":           "application/json",
		"User-Agent":             "Sooquna-Webhooks/1.0",
		"X-Sooquna-Topic":        a.Topic,
		"X-Sooquna-Store-Domain": s.storeDomain(sc),
		"X-Sooquna-Store-Id":     sc.ID.String(),
		"X-Sooquna-Webhook-Id":   a.WebhookID.String(),
		"X-Sooquna-Event-Id":     a.EventID.String(),
		"X-Sooquna-Api-Version":  t.version,
		"X-Sooquna-Triggered-At": a.TriggeredAt.UTC().Format(time.RFC3339Nano),
		"X-Sooquna-Hmac-Sha256":  Sign(t.secret, body),
	}
	if destinationType(t.endpoint) != destHTTPS {
		if s.dest == nil {
			return result{headers: headers, sentBody: a.Body, startedAt: s.now(), err: "cloud event destinations aren't set up on this platform"}
		}
		return s.sendCloud(ctx, t, a, headers)
	}
	r := result{headers: headers, sentBody: a.Body, startedAt: s.now()}
	cctx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, t.endpoint, bytes.NewReader(body))
	if err != nil {
		r.err = err.Error()
		return r
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.http.Do(req)
	r.latency = s.now().Sub(r.startedAt)
	if err != nil {
		switch {
		case errors.Is(err, netsafe.ErrBlocked):
			r.err = "the endpoint's address isn't allowed (private or reserved network)"
		case errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Timeout"):
			r.err = "timed out after 5 seconds"
		default:
			r.err = err.Error()
		}
		return r
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, logSnippet))
	r.status, r.response, r.ok = resp.StatusCode, string(snippet), resp.StatusCode >= 200 && resp.StatusCode < 300
	return r
}

// storeDomain is the store's domain (its primary host, or its platform one).
func (s *Service) storeDomain(sc tenancy.StoreContext) string {
	if sc.PrimaryHost != "" {
		return sc.PrimaryHost
	}
	if s.cfg.StorefrontURL != nil {
		if u, err := url.Parse(s.cfg.StorefrontURL(sc.Handle)); err == nil {
			return u.Host
		}
	}
	return sc.Handle
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// record logs the attempt and keeps the subscription's health.
func (s *Service) record(ctx context.Context, a DeliverArgs, attempt int, t target, r result) error {
	headers, _ := json.Marshal(redactHeaders(r.headers))
	sent := ""
	if attempt <= 1 || a.Manual {
		sent = r.sentBody // the full payload once (resend uses it)
	}
	var code *int
	if r.status != 0 {
		code = &r.status
	}
	disabled := false
	err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO webhook_deliveries (store_id, created_at, id, subscription_id, webhook_id, event_id, topic, attempt,
			status_code, latency_ms, request_headers, request_body, response_body, error, success, manual)
			VALUES ($1, now(), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`, a.ID, ids.New(), a.SubscriptionID, a.WebhookID,
			a.EventID, a.Topic, attempt, code, int(r.latency.Milliseconds()), headers, sent, r.response, r.err, r.ok, a.Manual); err != nil {
			return err
		}
		if r.ok {
			_, err := tx.Exec(ctx, `UPDATE webhook_subscriptions SET failure_since = NULL WHERE id = $1 AND failure_since IS NOT NULL`, a.SubscriptionID)
			return err
		}
		var since time.Time
		if err := tx.QueryRow(ctx, `UPDATE webhook_subscriptions SET failure_since = coalesce(failure_since, now()) WHERE id = $1 RETURNING failure_since`,
			a.SubscriptionID).Scan(&since); err != nil {
			return err
		}
		if s.now().Sub(since) >= disableAfter && t.status == "active" {
			if _, err := tx.Exec(ctx, `UPDATE webhook_subscriptions SET status = 'disabled', disabled_at = now(), version = version + 1 WHERE id = $1`,
				a.SubscriptionID); err != nil {
				return err
			}
			disabled = true
			return audit.Write(ctx, tx, audit.Entry{Action: "webhook.auto_disabled", ResourceType: "webhook", ResourceID: a.SubscriptionID.String(),
				Metadata: map[string]any{"topic": a.Topic, "endpoint": t.endpoint, "failing_since": since}})
		}
		return nil
	})
	if err != nil {
		return err
	}
	if r.ok {
		_ = s.rc.Del(ctx, failKey(a.SubscriptionID), breakerKey(a.SubscriptionID)).Err()
	} else if n, err := s.rc.Incr(ctx, failKey(a.SubscriptionID)).Result(); err == nil {
		s.rc.Expire(ctx, failKey(a.SubscriptionID), 2*time.Hour)
		if n >= 5 { // open the breaker: 30s, doubling, up to 10 minutes
			open := min(30*time.Second*time.Duration(1<<min(n-5, 5)), 10*time.Minute)
			s.rc.Set(ctx, breakerKey(a.SubscriptionID), "1", open)
		}
	}
	if disabled {
		s.notifyDisabled(ctx, a, t)
	}
	return nil
}

func redactHeaders(h map[string]string) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		if k == "X-Sooquna-Hmac-Sha256" {
			v = v[:min(len(v), 6)] + "…"
		}
		out[k] = v
	}
	return out
}

// notifyDisabled tells the owner (and the app's developer) a webhook stopped.
func (s *Service) notifyDisabled(ctx context.Context, a DeliverArgs, t target) {
	if s.notify == nil {
		return
	}
	vars := map[string]string{"topic": a.Topic, "endpoint": t.endpoint, "app": firstNonEmpty(t.appName, "Store webhooks"), "event": a.SubscriptionID.String()}
	if err := s.notify.NotifyOwner(ctx, a.ID, "webhook_disabled", vars); err != nil {
		s.log.WarnContext(ctx, "webhook disabled notice", slog.Any("error", err))
	}
	if t.developer != "" {
		err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
			return s.notify.Send(ctx, tx, notify.Email{Type: "webhook_disabled_developer", To: t.developer, EventID: "webhook_disabled:" + a.SubscriptionID.String(),
				RelatedType: "webhook", RelatedID: a.SubscriptionID.String(), Vars: vars})
		})
		if err != nil {
			s.log.WarnContext(ctx, "webhook disabled developer notice", slog.Any("error", err))
		}
	}
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}

// ---------- log, test, resend ----------

type Delivery struct {
	ID         uuid.UUID         `json:"id"`
	WebhookID  uuid.UUID         `json:"webhook_id"`
	EventID    uuid.UUID         `json:"event_id"`
	Topic      string            `json:"topic"`
	Attempt    int               `json:"attempt"`
	StatusCode *int              `json:"status_code"`
	LatencyMS  int               `json:"latency_ms"`
	Headers    map[string]string `json:"request_headers"`
	Body       string            `json:"request_body,omitempty"`
	Response   string            `json:"response_body"`
	Error      string            `json:"error"`
	Success    bool              `json:"success"`
	Manual     bool              `json:"manual"`
	CreatedAt  time.Time         `json:"created_at"`
}

// Deliveries is a subscription's log (30 days, newest first).
func (s *Service) Deliveries(ctx context.Context, subID uuid.UUID, limit int) ([]Delivery, error) {
	limit = min(max(limit, 1), 200)
	var out []Delivery
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.subIn(ctx, tx, subID, nil, false)
		if err != nil {
			return err
		}
		app, self, err := s.subscriber(ctx, cur.AppID)
		if err != nil {
			return err
		}
		if self && (cur.AppID == nil || *cur.AppID != *app) {
			return errs.NotFound("webhook_not_found", "Webhook subscription not found.")
		}
		rows, err := tx.Query(ctx, `SELECT id, webhook_id, event_id, topic, attempt, status_code, coalesce(latency_ms, 0), request_headers,
			left(request_body, 4096), response_body, error, success, manual, created_at
			FROM webhook_deliveries WHERE subscription_id = $1 AND created_at > now() - interval '30 days' ORDER BY created_at DESC LIMIT $2`, subID, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Delivery, error) {
			var d Delivery
			var h []byte
			err := r.Scan(&d.ID, &d.WebhookID, &d.EventID, &d.Topic, &d.Attempt, &d.StatusCode, &d.LatencyMS, &h, &d.Body, &d.Response, &d.Error,
				&d.Success, &d.Manual, &d.CreatedAt)
			_ = json.Unmarshal(h, &d.Headers)
			return d, err
		})
		return err
	})
	if out == nil {
		out = []Delivery{}
	}
	return out, err
}

// Resend sends a logged webhook again now (same webhook id).
func (s *Service) Resend(ctx context.Context, subID, webhookID uuid.UUID) (Delivery, error) {
	var a DeliverArgs
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.subIn(ctx, tx, subID, nil, false)
		if err != nil {
			return err
		}
		app, self, err := s.subscriber(ctx, cur.AppID)
		if err != nil {
			return err
		}
		if self && (cur.AppID == nil || *cur.AppID != *app) {
			return errs.NotFound("webhook_not_found", "Webhook subscription not found.")
		}
		var body string
		err = tx.QueryRow(ctx, `SELECT event_id, topic, request_body, created_at FROM webhook_deliveries
			WHERE subscription_id = $1 AND webhook_id = $2 AND request_body <> '' ORDER BY created_at LIMIT 1`, subID, webhookID).
			Scan(&a.EventID, &a.Topic, &body, &a.TriggeredAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("delivery_not_found", "That delivery is no longer in the log.")
		}
		if err != nil {
			return err
		}
		a.Store, a.SubscriptionID, a.WebhookID, a.Body, a.Manual = jobs.Store{ID: tx.StoreID()}, subID, webhookID, body, true
		return audit.Write(ctx, tx, audit.Entry{Action: "webhook.resent", ResourceType: "webhook", ResourceID: subID.String(),
			Metadata: map[string]any{"webhook_id": webhookID}})
	})
	if err != nil {
		return Delivery{}, err
	}
	return s.sendNow(ctx, a)
}

// Test sends a sample payload for the subscription's topic now.
func (s *Service) Test(ctx context.Context, subID uuid.UUID) (Delivery, error) {
	var a DeliverArgs
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.subIn(ctx, tx, subID, nil, false)
		if err != nil {
			return err
		}
		app, self, err := s.subscriber(ctx, cur.AppID)
		if err != nil {
			return err
		}
		if self && (cur.AppID == nil || *cur.AppID != *app) {
			return errs.NotFound("webhook_not_found", "Webhook subscription not found.")
		}
		body, err := s.sample(ctx, tx, cur)
		if err != nil {
			return err
		}
		a = DeliverArgs{Store: jobs.Store{ID: tx.StoreID()}, SubscriptionID: subID, EventID: ids.New(), WebhookID: ids.New(), Topic: cur.Topic,
			Body: string(body), TriggeredAt: s.now().UTC(), Manual: true}
		return audit.Write(ctx, tx, audit.Entry{Action: "webhook.tested", ResourceType: "webhook", ResourceID: subID.String()})
	})
	if err != nil {
		return Delivery{}, err
	}
	return s.sendNow(ctx, a)
}

// sample is a recent real resource for the topic (or a small example).
func (s *Service) sample(ctx context.Context, tx db.TenantTx, sub Subscription) ([]byte, error) {
	t, _ := TopicOf(sub.Topic)
	table := map[string]string{"products": "products", "orders": "orders", "customers": "customers", "draft_orders": "draft_orders",
		"discounts": "discounts", "gift_cards": "gift_cards", "themes": "themes", "locations": "locations", "returns": "return_requests"}[t.Resource]
	if t.path != nil && table != "" && s.fetch != nil {
		var id uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM `+table+` ORDER BY created_at DESC LIMIT 1`).Scan(&id); err == nil {
			row := subRow{ID: sub.ID, AppID: sub.AppID, Endpoint: sub.Endpoint, Version: sub.APIVersion, Fields: sub.Fields, Namespaces: sub.MetafieldNamespaces}
			if sub.AppID != nil {
				_ = tx.QueryRow(ctx, `SELECT scopes FROM apps WHERE id = $1`, *sub.AppID).Scan(&row.Scopes)
			}
			e := outbox.Event{ID: ids.New(), Type: t.events[0], StoreID: tx.StoreID(), OccurredAt: s.now(), Resource: outbox.Resource{Type: t.Resource, ID: id.String()}}
			if t.payload == nil || strings.HasSuffix(t.Name, "/delete") {
				if body, err := s.payload(ctx, tx, t, e, row, map[string][]byte{}); err == nil && body != nil {
					return body, nil
				}
			}
		}
	}
	return json.Marshal(map[string]any{"id": ids.New(), "test": true, "topic": sub.Topic, "store_id": tx.StoreID(), "updated_at": s.now().UTC()})
}

// sendNow delivers in the request (tests, resends) and returns the result.
func (s *Service) sendNow(ctx context.Context, a DeliverArgs) (Delivery, error) {
	var t target
	err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		var err error
		t, err = s.target(ctx, tx, a.SubscriptionID)
		return err
	})
	if err != nil {
		return Delivery{}, err
	}
	r := s.post(ctx, t, a)
	if err := s.record(ctx, a, 1, t, r); err != nil {
		return Delivery{}, err
	}
	d := Delivery{WebhookID: a.WebhookID, EventID: a.EventID, Topic: a.Topic, Attempt: 1, LatencyMS: int(r.latency.Milliseconds()),
		Headers: redactHeaders(r.headers), Body: a.Body, Response: r.response, Error: r.err, Success: r.ok, Manual: true, CreatedAt: r.startedAt}
	if r.status != 0 {
		d.StatusCode = &r.status
	}
	return d, nil
}

// ---------- maintenance ----------

// MaintenanceArgs keeps the log partitions (next days created, older than
// 30 days dropped) and clears used install codes.
type MaintenanceArgs struct{}

func (MaintenanceArgs) Kind() string { return "apps.maintenance" }

type MaintenanceWorker struct {
	river.WorkerDefaults[MaintenanceArgs]
	Pool *pgxpool.Pool // sooquna_platform
}

func (w *MaintenanceWorker) Work(ctx context.Context, _ *river.Job[MaintenanceArgs]) error {
	if _, err := w.Pool.Exec(ctx, `SELECT ensure_api_log_partitions(now()::date - 1, 9)`); err != nil {
		return err
	}
	if _, err := w.Pool.Exec(ctx, `SELECT drop_api_log_partitions(30)`); err != nil {
		return err
	}
	// App function runs are kept 30 days (specs-v2/43).
	_, err := w.Pool.Exec(ctx, `DELETE FROM app_function_runs WHERE created_at < now() - interval '30 days'`)
	return err
}

func MaintenanceJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(6*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return MaintenanceArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// probe sends a test event to a cloud destination before it's saved, so a
// misconfigured role, grant or topic is reported right away (specs-v2/67).
func (s *Service) probe(ctx context.Context, tx db.TenantTx, subID uuid.UUID, app *uuid.UUID, in SubscriptionInput) error {
	if destinationType(in.Endpoint) == destHTTPS {
		return nil
	}
	t := target{endpoint: in.Endpoint, version: in.APIVersion, status: "active", appID: app, roleARN: in.AWSRoleARN}
	if t.appID == nil {
		k, err := s.signingKey(ctx, tx)
		if err != nil {
			return err
		}
		t.secret = []byte(k.Key)
	}
	if destinationType(in.Endpoint) == destEventBridge {
		var err error
		if t.externalID, err = s.externalID(ctx, tx); err != nil {
			return err
		}
	}
	body, _ := json.Marshal(map[string]any{"id": ids.New(), "test": true, "topic": in.Topic, "store_id": tx.StoreID(), "updated_at": s.now().UTC()})
	r := s.post(ctx, t, DeliverArgs{Store: jobs.Store{ID: tx.StoreID()}, SubscriptionID: subID, EventID: ids.New(), WebhookID: ids.New(),
		Topic: in.Topic, Body: string(body), TriggeredAt: s.now().UTC(), Manual: true})
	if !r.ok {
		field := "endpoint"
		if strings.Contains(r.err, "assume the role") || strings.Contains(r.err, "the role ") {
			field = "aws_role_arn"
		}
		return fieldErr(field, "destination_failed", "The test event didn't arrive: "+r.err+".")
	}
	return nil
}

package marketplaces

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound         = errs.NotFound("channel_not_found", "Sales channel not found.")
	ErrStale            = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
	ErrPlan             = errs.Forbidden("plan_feature", "Marketplaces come with the Grow plan and above. Upgrade to connect one.")
	ErrAlreadyConnected = errs.Conflict("channel_connected", "This channel is already connected. Disconnect it first to connect another account.")
)

// OAuthConfig is Sooquna's own SP-API app, when it has one: merchants then
// connect with "Authorize on Amazon" instead of entering credentials.
type OAuthConfig struct {
	AppID        string
	ClientID     string
	ClientSecret string
	RedirectURL  string // https://api…/channels/amazon/callback
	Draft        bool   // the app isn't published yet (version=beta)
}

type Service struct {
	tdb        *db.TenantDB
	pool       *pgxpool.Pool // sooquna_platform: sweeps across stores
	rc         redis.Cmdable
	keyring    crypto.Keyring
	inventory  *inventory.Service
	media      *media.Service
	orders     *orders.Service
	notify     *notify.Service
	billing    *billing.Service
	events     outbox.Emitter
	stores     *tenancy.Resolver
	connectors map[string]Connector
	catalogs   map[string]CatalogConnector // Meta, Google (specs-v2/63)
	items      ItemSource
	oauth      OAuthConfig
	adminURL   string
	log        *slog.Logger
	now        func() time.Time
}

func NewService(tdb *db.TenantDB, pool *pgxpool.Pool, rc redis.Cmdable, kr crypto.Keyring, inv *inventory.Service, ord *orders.Service,
	n *notify.Service, bill *billing.Service, events outbox.Emitter, stores *tenancy.Resolver, log *slog.Logger) *Service {
	return &Service{tdb: tdb, pool: pool, rc: rc, keyring: kr, inventory: inv, orders: ord, notify: n, billing: bill, events: events,
		stores: stores, log: log, now: time.Now, connectors: map[string]Connector{ChannelAmazon: NewAmazon(), ChannelNoon: Noon{}},
		catalogs: map[string]CatalogConnector{ChannelMeta: NewMeta(), ChannelGoogle: NewGoogle()}}
}

// SetCatalog replaces a catalog channel's connector (tests: a fake API).
func (s *Service) SetCatalog(channel string, c CatalogConnector) { s.catalogs[channel] = c }

// SetMarketing gives catalog channels the store's product items (the
// feeds' mapping, module 27).
func (s *Service) SetMarketing(m *marketing.Service) { s.items = m.ChannelItems }

// ItemSource builds catalog items for products (marketing.ChannelItems).
type ItemSource func(ctx context.Context, tx db.TenantTx, channel, locale, country string, products []uuid.UUID) ([]marketing.FeedItem, error)

// Items is the item source in use; SetItems replaces it (tests wrap it).
func (s *Service) Items() ItemSource     { return s.items }
func (s *Service) SetItems(f ItemSource) { s.items = f }

// SetConnector replaces a channel's connector (tests: a fake API).
func (s *Service) SetConnector(channel string, c Connector) { s.connectors[channel] = c }

// SetOAuth turns on Sooquna's SP-API app.
func (s *Service) SetOAuth(c OAuthConfig, adminURL string) { s.oauth, s.adminURL = c, adminURL }

// SetClock is for tests.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	if sc, ok := tenancy.FromContext(ctx); ok && sc.ID == storeID {
		return ctx, nil
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- settings ----------

// Settings are a connection's sync rules.
type Settings struct {
	// PriceRule: same (the store price) or markup (the store price plus
	// Markup percent). A listing's own price overrides either.
	PriceRule string `json:"price_rule"`
	Markup    string `json:"markup"`
	// Rates convert the store's prices into each marketplace's currency
	// ("1 QAR = 1.01 AED": {"AED": "1.01"}); orders come back at the same
	// rate. Not needed when the currencies are the same.
	Rates map[string]string `json:"rates"`
	// StockBuffer units are kept back from every listing.
	StockBuffer int `json:"stock_buffer"`
	// Fulfillment: merchant (we ship, stock is pushed) or marketplace
	// (FBA: the marketplace's stock; orders come in fulfilled).
	Fulfillment string `json:"fulfillment"`
	// MarketplaceInvoices: the marketplace invoices its buyers (no invoice
	// of ours for its orders).
	MarketplaceInvoices bool `json:"marketplace_invoices"`
	ImportOrders        bool `json:"import_orders"`
	// UntrackedQuantity is offered for variants that don't track stock.
	UntrackedQuantity int  `json:"untracked_quantity"`
	Sandbox           bool `json:"sandbox"` // the marketplace's test environment
	// Catalog channels (specs-v2/63): the language and country the catalog
	// is for (the store's), and what the channel set up (Google's data
	// source, Meta's catalog name).
	Language string            `json:"language,omitempty"`
	Country  string            `json:"country,omitempty"`
	Remote   map[string]string `json:"remote,omitempty"`
}

func defaults() Settings {
	return Settings{PriceRule: "same", Markup: "0", Rates: map[string]string{}, Fulfillment: "merchant", MarketplaceInvoices: true,
		ImportOrders: true, UntrackedQuantity: 10}
}

func (st *Settings) validate(storeCurrency string, mkts []Marketplace) error {
	switch st.PriceRule {
	case "", "same":
		st.PriceRule = "same"
	case "markup":
		bps, err := percentBps(st.Markup)
		if err != nil || bps < -5000 || bps > 50000 {
			return fieldErr("settings.markup", "invalid", "Enter a percentage between -50 and 500.")
		}
	default:
		return fieldErr("settings.price_rule", "invalid", "Choose how prices are set.")
	}
	if st.Rates == nil {
		st.Rates = map[string]string{}
	}
	for _, m := range mkts {
		if m.Currency == storeCurrency {
			delete(st.Rates, m.Currency)
			continue
		}
		r, ok := new(big.Rat).SetString(strings.TrimSpace(st.Rates[m.Currency]))
		if !ok || r.Sign() <= 0 {
			return fieldErr("settings.rates."+m.Currency, "required", "Enter how many "+m.Currency+" one "+storeCurrency+" is worth, for "+m.Name+".")
		}
	}
	if st.StockBuffer < 0 || st.StockBuffer > 10000 {
		return fieldErr("settings.stock_buffer", "invalid", "Keep back between 0 and 10,000 units.")
	}
	if st.UntrackedQuantity < 0 || st.UntrackedQuantity > 10000 {
		return fieldErr("settings.untracked_quantity", "invalid", "Enter between 0 and 10,000.")
	}
	switch st.Fulfillment {
	case "", "merchant":
		st.Fulfillment = "merchant"
	case "marketplace":
	default:
		return fieldErr("settings.fulfillment", "invalid", "Choose who ships the orders.")
	}
	return nil
}

func percentBps(s string) (int64, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(cmpOr(s, "0")))
	if !ok {
		return 0, errors.New("not a number")
	}
	r.Mul(r, big.NewRat(100, 1))
	if !r.IsInt() {
		return 0, errors.New("too many decimals")
	}
	return r.Num().Int64(), nil
}

// ---------- connections ----------

type Connection struct {
	ID              uuid.UUID         `json:"id"`
	Channel         string            `json:"channel"`
	Name            string            `json:"name"`
	MarketplaceIDs  []string          `json:"marketplace_ids"`
	Marketplaces    []Marketplace     `json:"marketplaces"`
	Status          string            `json:"status"`
	Credentials     map[string]string `json:"credentials"` // masked
	Settings        Settings          `json:"settings"`
	LastOrderSyncAt *time.Time        `json:"last_order_sync_at"`
	LastStockSyncAt *time.Time        `json:"last_stock_sync_at"`
	LastError       *string           `json:"last_error"`
	LastStatusAt    *time.Time        `json:"last_status_at"`
	Listings        map[string]int    `json:"listings"` // by status
	Orders30d       int               `json:"orders_30d"`
	CreatedAt       time.Time         `json:"created_at"`
	Version         int32             `json:"version"`
}

type connRow struct {
	Connection
	credsEnc []byte
}

const connCols = `id, channel, name, marketplace_ids, status, credentials_encrypted, credentials_hint, settings, last_order_sync_at,
	last_stock_sync_at, last_error, created_at, version, last_status_at`

func scanConn(r pgx.Row) (connRow, error) {
	var c connRow
	var hint, settings []byte
	err := r.Scan(&c.ID, &c.Channel, &c.Name, &c.MarketplaceIDs, &c.Status, &c.credsEnc, &hint, &settings, &c.LastOrderSyncAt,
		&c.LastStockSyncAt, &c.LastError, &c.CreatedAt, &c.Version, &c.LastStatusAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	c.Settings = defaults()
	_ = json.Unmarshal(settings, &c.Settings)
	_ = json.Unmarshal(hint, &c.Credentials)
	if c.Credentials == nil {
		c.Credentials = map[string]string{}
	}
	return c, err
}

func (s *Service) marketplacesOf(channel string, list []string) []Marketplace {
	out := []Marketplace{}
	if IsCatalog(channel) {
		return []Marketplace{{ID: "default", Name: channel}}
	}
	if c, ok := s.connectors[channel]; ok {
		for _, m := range c.Info().Marketplaces {
			if slices.Contains(list, m.ID) {
				out = append(out, m)
			}
		}
	}
	return out
}

func (s *Service) loadConn(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (connRow, error) {
	q := `SELECT ` + connCols + ` FROM channel_connections WHERE id = $1 AND status <> 'disconnected'`
	if lock {
		q += ` FOR UPDATE`
	}
	c, err := scanConn(tx.QueryRow(ctx, q, id))
	if err != nil {
		return c, err
	}
	c.Marketplaces = s.marketplacesOf(c.Channel, c.MarketplaceIDs)
	c.Listings = map[string]int{"pending": 0, "active": 0, "error": 0, "inactive": 0}
	rows, err := tx.Query(ctx, `SELECT status, count(*) FROM channel_listings WHERE connection_id = $1 GROUP BY status`, id)
	if err != nil {
		return c, err
	}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			rows.Close()
			return c, err
		}
		c.Listings[st] = n
	}
	rows.Close()
	err = tx.QueryRow(ctx, `SELECT count(*) FROM channel_orders WHERE connection_id = $1 AND order_id IS NOT NULL AND synced_at > now() - interval '30 days'`,
		id).Scan(&c.Orders30d)
	return c, err
}

func credsAAD(storeID, id uuid.UUID) []byte {
	return []byte("channel_credentials:" + storeID.String() + ":" + id.String())
}

// creds decrypts a connection's credentials. A connection authorized with
// Sooquna's app takes the app's client id and secret.
func (s *Service) creds(storeID uuid.UUID, c connRow) (Creds, error) {
	if len(c.credsEnc) == 0 {
		return nil, errs.Invalid("not_configured", "This channel isn't connected.")
	}
	raw, err := s.keyring.Decrypt(c.credsEnc, credsAAD(storeID, c.ID))
	if err != nil {
		return nil, err
	}
	out := Creds{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out["app"] == "sooquna" {
		out["client_id"], out["client_secret"] = s.oauth.ClientID, s.oauth.ClientSecret
	}
	return out, nil
}

func mask(v string) string {
	if utf8.RuneCountInString(v) <= 4 {
		return "••••"
	}
	r := []rune(v)
	return "••••" + string(r[len(r)-4:])
}

// ChannelView is a channel for Settings › Sales channels.
type ChannelView struct {
	Info
	Connection *Connection `json:"connection"`
}

// Channels lists the channels and their connections.
func (s *Service) Channels(ctx context.Context) ([]ChannelView, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return nil, err
	}
	var out []ChannelView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for _, ch := range []string{ChannelAmazon, ChannelMeta, ChannelGoogle, ChannelTikTok, ChannelSnapchat, ChannelNoon} {
			var info Info
			switch {
			case s.connectors[ch] != nil:
				info = s.connectors[ch].Info()
			case s.catalogs[ch] != nil:
				info = s.catalogs[ch].Info()
			default:
				info = feedOnly(ch)
			}
			if ch == ChannelAmazon {
				info.OAuth = s.oauth.AppID != ""
			}
			// Lists, never null: feed-only channels have no marketplaces or fields.
			if info.Marketplaces == nil {
				info.Marketplaces = []Marketplace{}
			}
			if info.Fields == nil {
				info.Fields = []Field{}
			}
			v := ChannelView{Info: info}
			var id uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM channel_connections WHERE channel = $1 AND status <> 'disconnected'`, ch).Scan(&id)
			if err == nil {
				c, err := s.loadConn(ctx, tx, id, false)
				if err != nil {
					return err
				}
				v.Connection = &c.Connection
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

func (s *Service) Connection(ctx context.Context, id uuid.UUID) (Connection, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return Connection{}, err
	}
	var c connRow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		c, err = s.loadConn(ctx, tx, id, false)
		return err
	})
	return c.Connection, err
}

type ConnectInput struct {
	Channel        string            `json:"channel"`
	MarketplaceIDs []string          `json:"marketplace_ids"`
	Credentials    map[string]string `json:"credentials"`
	Settings       *Settings         `json:"settings"`
}

func (s *Service) allowed(ctx context.Context) error {
	if s.billing == nil {
		return nil
	}
	ok, err := s.billing.Has(ctx, current(ctx).ID, "marketplaces")
	if err != nil {
		return err
	}
	if !ok {
		return ErrPlan
	}
	return nil
}

// allowedFor: marketplaces need the plan; catalogs don't.
func (s *Service) allowedFor(ctx context.Context, connID uuid.UUID) error {
	var channel string
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT channel FROM channel_connections WHERE id = $1`, connID).Scan(&channel)
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if IsCatalog(channel) {
		return nil
	}
	return s.allowed(ctx)
}

// Connect checks the credentials with the marketplace and saves them,
// encrypted.
func (s *Service) Connect(ctx context.Context, in ConnectInput) (Connection, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return Connection{}, err
	}
	if s.catalogs[in.Channel] != nil { // catalogs come with every plan
		return s.connectCatalog(ctx, in)
	}
	if err := s.allowed(ctx); err != nil {
		return Connection{}, err
	}
	conn, ok := s.connectors[in.Channel]
	if !ok {
		return Connection{}, fieldErr("channel", "invalid", "Choose a sales channel.")
	}
	info := conn.Info()
	if !info.Available {
		return Connection{}, errs.Conflict("channel_unavailable", info.Name+" can't be connected yet.")
	}
	creds := Creds{}
	for _, f := range info.Fields {
		v := strings.TrimSpace(in.Credentials[f.Key])
		if v == "" && f.Required {
			return Connection{}, fieldErr("credentials."+f.Key, "required", "Enter this from your "+info.Name+" seller account.")
		}
		if utf8.RuneCountInString(v) > 2000 {
			return Connection{}, fieldErr("credentials."+f.Key, "too_long", "This value is too long.")
		}
		creds[f.Key] = v
	}
	st := defaults()
	if in.Settings != nil {
		st = *in.Settings
	}
	return s.connect(ctx, in.Channel, in.MarketplaceIDs, creds, st)
}

func (s *Service) connect(ctx context.Context, channel string, marketplaceIDs []string, creds Creds, st Settings) (Connection, error) {
	conn := s.connectors[channel]
	info := conn.Info()
	mkts := s.marketplacesOf(channel, marketplaceIDs)
	if len(mkts) == 0 || len(mkts) != len(dedupeStrings(marketplaceIDs)) {
		return Connection{}, fieldErr("marketplace_ids", "required", "Choose where to sell.")
	}
	sc := current(ctx)
	if err := st.validate(sc.Currency, mkts); err != nil {
		return Connection{}, err
	}
	selling, err := conn.Check(ctx, creds, st.Sandbox)
	if err != nil {
		var ce *ChannelError
		if errors.As(err, &ce) {
			return Connection{}, errs.Invalid("connection_failed", info.Name+" didn't accept these credentials: "+ce.Message)
		}
		return Connection{}, err
	}
	for _, m := range mkts {
		if !st.Sandbox && !slices.Contains(selling, m.ID) {
			return Connection{}, fieldErr("marketplace_ids", "not_selling", "This seller account doesn't sell on "+m.Name+" yet.")
		}
	}
	id := ids.New()
	raw, _ := json.Marshal(creds)
	enc, err := s.keyring.Encrypt(raw, credsAAD(sc.ID, id))
	if err != nil {
		return Connection{}, err
	}
	hints := map[string]string{}
	for _, f := range info.Fields {
		if f.Secret {
			hints[f.Key] = mask(creds[f.Key])
		} else {
			hints[f.Key] = creds[f.Key]
		}
	}
	if creds["app"] == "sooquna" {
		hints["seller_id"] = creds["seller_id"]
	}
	hint, _ := json.Marshal(hints)
	settings, _ := json.Marshal(st)
	var out connRow
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var open bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM channel_connections WHERE channel = $1 AND status <> 'disconnected')`, channel).Scan(&open); err != nil {
			return err
		}
		if open {
			return ErrAlreadyConnected
		}
		if _, err := tx.Exec(ctx, `INSERT INTO channel_connections (store_id, id, channel, name, credentials_encrypted, credentials_hint, marketplace_ids,
			settings, created_by, last_order_sync_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now() - interval '1 day')`,
			tx.StoreID(), id, channel, info.Name, enc, hint, dedupeStrings(marketplaceIDs), settings, audit.ActorFrom(ctx).Name); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "channel.connected", ResourceType: "channel_connection", ResourceID: id.String(),
			Metadata: map[string]any{"channel": channel, "marketplaces": marketplaceIDs}}); err != nil {
			return err
		}
		out, err = s.loadConn(ctx, tx, id, false)
		return err
	})
	return out.Connection, err
}

func dedupeStrings(list []string) []string {
	out := []string{}
	for _, v := range list {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

type UpdateInput struct {
	MarketplaceIDs []string `json:"marketplace_ids"`
	Settings       Settings `json:"settings"`
	Paused         bool     `json:"paused"`
	Version        int32    `json:"version"`
}

// UpdateConnection changes where it sells and its rules. A price or stock
// rule change pushes every listing again.
func (s *Service) UpdateConnection(ctx context.Context, id uuid.UUID, in UpdateInput) (Connection, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return Connection{}, err
	}
	var out connRow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.loadConn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrStale
		}
		mkts := s.marketplacesOf(cur.Channel, in.MarketplaceIDs)
		if IsCatalog(cur.Channel) {
			// The catalog's language, country and setup stay as connected.
			in.MarketplaceIDs = cur.MarketplaceIDs
			lang, country, remote := cur.Settings.Language, cur.Settings.Country, cur.Settings.Remote
			in.Settings = cur.Settings
			in.Settings.Language, in.Settings.Country, in.Settings.Remote = lang, country, remote
		} else {
			if len(mkts) == 0 {
				return fieldErr("marketplace_ids", "required", "Choose where to sell.")
			}
			if err := in.Settings.validate(current(ctx).Currency, mkts); err != nil {
				return err
			}
		}
		status := cur.Status
		switch {
		case in.Paused:
			status = "paused"
		case cur.Status == "paused":
			status = "connected"
		}
		settings, _ := json.Marshal(in.Settings)
		if _, err := tx.Exec(ctx, `UPDATE channel_connections SET marketplace_ids = $2, settings = $3, status = $4, version = version + 1 WHERE id = $1`,
			id, dedupeStrings(in.MarketplaceIDs), settings, status); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE channel_listings SET needs_push = true WHERE connection_id = $1 AND NOT needs_create`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "channel.updated", ResourceType: "channel_connection", ResourceID: id.String(),
			Metadata: map[string]any{"marketplaces": in.MarketplaceIDs, "paused": in.Paused}}); err != nil {
			return err
		}
		out, err = s.loadConn(ctx, tx, id, false)
		return err
	})
	return out.Connection, err
}

// Disconnect forgets the credentials. Listings stay on the marketplace
// (it's the merchant's account) but no longer sync; orders already
// imported stay.
func (s *Service) Disconnect(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.loadConn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE channel_connections SET status = 'disconnected', credentials_encrypted = NULL, version = version + 1 WHERE id = $1`,
			id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM publications WHERE channel = $1`, "marketplace_"+cur.Channel); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "channel.disconnected", ResourceType: "channel_connection", ResourceID: id.String(),
			Metadata: map[string]any{"channel": cur.Channel}})
	})
}

// ---------- OAuth (Sooquna's app) ----------

const oauthTTL = 15 * time.Minute

// AuthorizeURL starts "Authorize on Amazon" for a marketplace.
func (s *Service) AuthorizeURL(ctx context.Context, marketplaceID string) (string, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return "", err
	}
	if err := s.allowed(ctx); err != nil {
		return "", err
	}
	if s.oauth.AppID == "" || s.rc == nil {
		return "", errs.Conflict("oauth_unavailable", "Connect with your own SP-API credentials.")
	}
	m, ok := amazonMarketplace(marketplaceID)
	if !ok {
		return "", fieldErr("marketplace_id", "invalid", "Choose where to sell.")
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	state := hex.EncodeToString(b)
	val, _ := json.Marshal(map[string]string{"store": current(ctx).ID.String(), "marketplace": marketplaceID, "actor": audit.ActorFrom(ctx).Name})
	if err := s.rc.Set(ctx, cache.GlobalKey("amazon_oauth", state), val, oauthTTL).Err(); err != nil {
		return "", err
	}
	q := url.Values{"application_id": {s.oauth.AppID}, "state": {state}, "redirect_uri": {s.oauth.RedirectURL}}
	if s.oauth.Draft {
		q.Set("version", "beta")
	}
	return m.URL + "/apps/authorize/consent?" + q.Encode(), nil
}

// Callback finishes the authorization: the code becomes a refresh token
// and the connection is saved. It returns where to send the merchant.
func (s *Service) Callback(ctx context.Context, state, code, sellerID string) (string, error) {
	back := strings.TrimRight(s.adminURL, "/")
	if s.oauth.AppID == "" || s.rc == nil || state == "" || code == "" {
		return back, errs.Invalid("oauth_invalid", "This link has expired. Start again from Sales channels.")
	}
	key := cache.GlobalKey("amazon_oauth", state)
	raw, err := s.rc.GetDel(ctx, key).Bytes()
	if err != nil {
		return back, errs.Invalid("oauth_invalid", "This link has expired. Start again from Sales channels.")
	}
	var st map[string]string
	_ = json.Unmarshal(raw, &st)
	storeID, err := uuid.Parse(st["store"])
	if err != nil {
		return back, errs.Invalid("oauth_invalid", "This link has expired.")
	}
	ctx, err = s.forStore(ctx, storeID)
	if err != nil {
		return back, err
	}
	back += "/store/" + current(ctx).Handle + "/settings/channels"
	amazon, _ := s.connectors[ChannelAmazon].(*Amazon)
	if amazon == nil {
		return back, ErrNotAvailable
	}
	refresh, err := amazon.exchange(ctx, code, s.oauth)
	if err != nil {
		return back + "?error=authorize", err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "user", Name: st["actor"]})
	creds := Creds{"app": "sooquna", "seller_id": sellerID, "refresh_token": refresh, "client_id": s.oauth.ClientID, "client_secret": s.oauth.ClientSecret}
	if _, err := s.connect(ctx, ChannelAmazon, []string{st["marketplace"]}, creds, defaults()); err != nil {
		return back + "?error=connect", err
	}
	return back + "?connected=amazon", nil
}

// exchange turns an authorization code into a refresh token.
func (a *Amazon) exchange(ctx context.Context, code string, c OAuthConfig) (string, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.RedirectURL}, "client_id": {c.ClientID},
		"client_secret": {c.ClientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.TokenURL, strings.NewReader(form.Encode())) //nolint:gosec // G704: Amazon's fixed token URL
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := a.HTTP.Do(req) //nolint:gosec // G704: Amazon's fixed token URL
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || out.RefreshToken == "" {
		return "", &ChannelError{Channel: ChannelAmazon, Status: res.StatusCode, Code: "invalid_grant", Message: "Amazon didn't authorize the connection."}
	}
	return out.RefreshToken, nil
}

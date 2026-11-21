// Package wacommerce is selling inside WhatsApp (specs-v2/58 e): the
// store's products synced to its Meta catalog, so staff and customers can
// share them in chats, and carts customers send back turned into draft
// orders (13 §4) answered with their payment link.
//
// The merchant makes the catalog in Meta Commerce Manager and enters its
// id; we link it to the WhatsApp account and number, then keep it in sync
// (hourly, and on "Sync now") sending only what changed.
package wacommerce

import (
	"context"
	"embed"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrOff       = errs.Conflict("whatsapp_catalog_off", "Turn on the WhatsApp catalog in Store features first.")
	ErrNotReady  = errs.Conflict("whatsapp_not_connected", "Connect your WhatsApp Business number first.")
	ErrNoCatalog = errs.NotFound("whatsapp_catalog_not_found", "No catalog is connected.")
	ErrStale     = errs.Conflict("stale_catalog_settings", "Someone else changed these settings. Reload and try again.")
)

//go:embed locales
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

// WhatsApp is notify's connection to the store's number.
type WhatsApp interface {
	WhatsAppReady(ctx context.Context, tx db.TenantTx) (bool, string, error)
	WhatsAppGraph(ctx context.Context, storeID uuid.UUID, method, path string, body, into any) error
	SendWhatsApp(ctx context.Context, storeID uuid.UUID, to string, msg map[string]any) (string, error)
	Notify(ctx context.Context, tx db.TenantTx, n notify.AdminNotification) error
}

// Items are the store's products as catalog items (marketing's feeds, 27 §5).
type Items interface {
	CatalogItems(ctx context.Context, tx db.TenantTx, locale string) ([]marketing.FeedItem, error)
}

// Drafts makes draft orders from chat carts (orders, 13).
type Drafts interface {
	DraftFromChatIn(ctx context.Context, tx db.TenantTx, c orders.ChatCart) (orders.ChatDraft, error)
}

// Replier answers in the shared inbox when it's on (so staff see it).
type Replier interface {
	AutoReply(ctx context.Context, tx db.TenantTx, phone, text, tag string) (after func(context.Context), handled bool, err error)
}

// Features reads the store's switches (39).
type Features interface {
	Enabled(ctx context.Context, tx db.TenantTx) (features.Set, error)
}

// Stores looks a store up (webhooks and jobs have no store context).
type Stores interface {
	ByID(ctx context.Context, id uuid.UUID) (tenancy.StoreContext, error)
}

type Service struct {
	tdb       *db.TenantDB
	jobs      *jobs.Client
	wa        WhatsApp
	items     Items
	drafts    Drafts
	feat      Features
	stores    Stores
	replier   Replier
	customers Customers
	log       *slog.Logger
}

func NewService(tdb *db.TenantDB, jc *jobs.Client, wa WhatsApp, items Items, drafts Drafts, feat Features, stores Stores, log *slog.Logger) *Service {
	return &Service{tdb: tdb, jobs: jc, wa: wa, items: items, drafts: drafts, feat: feat, stores: stores, log: log}
}

// SetItems replaces where catalog items come from (tests).
func (s *Service) SetItems(i Items) { s.items = i }

// SetReplier wires the shared inbox.
func (s *Service) SetReplier(r Replier) { s.replier = r }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) on(ctx context.Context, tx db.TenantTx) (bool, error) {
	if s.feat == nil {
		return true, nil
	}
	set, err := s.feat.Enabled(ctx, tx)
	if err != nil {
		return false, err
	}
	return set.On(features.WhatsAppCatalog), nil
}

// ---------- settings ----------

// Settings is the store's catalog connection.
type Settings struct {
	CatalogID     string     `json:"catalog_id"`
	Locale        string     `json:"locale"`
	CartsToDrafts bool       `json:"carts_to_drafts"`
	SendLink      bool       `json:"send_link"`
	Status        string     `json:"status"` // pending | synced | error
	LastError     string     `json:"last_error"`
	Items         int        `json:"items"`
	LastSyncedAt  *time.Time `json:"last_synced_at"`
	Version       int        `json:"version"`
}

type SettingsInput struct {
	CatalogID     string `json:"catalog_id"`
	Locale        string `json:"locale"`
	CartsToDrafts bool   `json:"carts_to_drafts"`
	SendLink      bool   `json:"send_link"`
	Version       int    `json:"version"` // 0 when connecting
}

const settingsCols = `catalog_id, locale, carts_to_drafts, send_link, status, last_error, items, last_synced_at, version`

func scanSettings(row pgx.Row) (Settings, error) {
	var st Settings
	err := row.Scan(&st.CatalogID, &st.Locale, &st.CartsToDrafts, &st.SendLink, &st.Status, &st.LastError, &st.Items, &st.LastSyncedAt, &st.Version)
	return st, err
}

func loadSettings(ctx context.Context, tx db.TenantTx) (Settings, error) {
	st, err := scanSettings(tx.QueryRow(ctx, `SELECT `+settingsCols+` FROM whatsapp_catalogs`))
	if errors.Is(err, pgx.ErrNoRows) {
		return st, ErrNoCatalog
	}
	return st, err
}

// Get returns the catalog connection (ErrNoCatalog when there's none).
func (s *Service) Get(ctx context.Context) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return Settings{}, err
	}
	var out Settings
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		var err error
		out, err = loadSettings(ctx, tx)
		return err
	})
	return out, err
}

var catalogIDRe = regexp.MustCompile(`^[0-9]{1,32}$`)

// Save connects (or updates) the catalog: Meta must know it, it's linked
// to the store's WhatsApp account and number, and a sync starts.
func (s *Service) Save(ctx context.Context, in SettingsInput) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return Settings{}, err
	}
	in.CatalogID = strings.TrimSpace(in.CatalogID)
	if !catalogIDRe.MatchString(in.CatalogID) {
		return Settings{}, errs.Invalid("invalid_catalog_id", "Enter the catalog ID from Meta Commerce Manager (digits only).",
			errs.FieldError{Field: "catalog_id", Code: "invalid"})
	}
	if !i18n.Known(in.Locale) {
		in.Locale = i18n.Negotiate(current(ctx).PrimaryLocale, "")
	}
	storeID := current(ctx).ID
	var prev Settings
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		on, err := s.on(ctx, tx)
		if err != nil {
			return err
		}
		if !on {
			return ErrOff
		}
		if ok, _, err := s.wa.WhatsAppReady(ctx, tx); err != nil {
			return err
		} else if !ok {
			return ErrNotReady
		}
		prev, err = loadSettings(ctx, tx)
		if errors.Is(err, ErrNoCatalog) {
			return nil
		}
		return err
	})
	if err != nil {
		return Settings{}, err
	}
	if prev.Version != in.Version {
		return Settings{}, ErrStale
	}
	// Meta: the catalog exists for this token, belongs to the WhatsApp
	// account, and the number shows it (with the cart when drafts are on).
	var cat struct {
		ID string `json:"id"`
	}
	if err := s.wa.WhatsAppGraph(ctx, storeID, http.MethodGet, "/"+in.CatalogID+"?fields=id,name", nil, &cat); err != nil {
		return Settings{}, metaRefused(err, "Meta didn't find that catalog for your WhatsApp account. Check the ID and that your system user can manage it.")
	}
	if err := s.wa.WhatsAppGraph(ctx, storeID, http.MethodPost, "/{waba}/product_catalogs", map[string]string{"catalog_id": in.CatalogID}, nil); err != nil {
		return Settings{}, metaRefused(err, "Meta didn't let us connect the catalog to your WhatsApp account.")
	}
	q := url.Values{"is_catalog_visible": {"true"}, "is_cart_enabled": {boolStr(in.CartsToDrafts)}}
	if err := s.wa.WhatsAppGraph(ctx, storeID, http.MethodPost, "/{phone}/whatsapp_commerce_settings?"+q.Encode(), nil, nil); err != nil {
		return Settings{}, metaRefused(err, "Meta didn't let us show the catalog on your WhatsApp number.")
	}
	var out Settings
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		out, err = scanSettings(tx.QueryRow(ctx, `INSERT INTO whatsapp_catalogs (store_id, catalog_id, locale, carts_to_drafts, send_link)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (store_id) DO UPDATE SET catalog_id = $2, locale = $3, carts_to_drafts = $4, send_link = $5,
			  status = CASE WHEN whatsapp_catalogs.catalog_id = $2 AND whatsapp_catalogs.locale = $3 THEN whatsapp_catalogs.status ELSE 'pending' END,
			  version = whatsapp_catalogs.version + 1
			RETURNING `+settingsCols, storeID, in.CatalogID, in.Locale, in.CartsToDrafts, in.SendLink))
		if err != nil {
			return err
		}
		if prev.CatalogID != in.CatalogID || prev.Locale != in.Locale {
			// Another catalog has none of our items; another language
			// changes them all: the next sync sends everything.
			if _, err := tx.Exec(ctx, `DELETE FROM whatsapp_catalog_items`); err != nil {
				return err
			}
			if _, err := jobs.InsertForStore(ctx, s.jobs, tx, SyncArgs{Store: jobs.Store{ID: storeID}}, nil); err != nil {
				return err
			}
		}
		action := "whatsapp_catalog.updated"
		if prev.CatalogID == "" {
			action = "whatsapp_catalog.connected"
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "store", ResourceID: storeID.String(),
			Metadata: map[string]any{"catalog_id": in.CatalogID, "carts_to_drafts": in.CartsToDrafts, "send_link": in.SendLink}})
	})
	return out, err
}

// Disconnect stops syncing (the items stay in the merchant's catalog).
func (s *Service) Disconnect(ctx context.Context) error {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return err
	}
	storeID := current(ctx).ID
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		t, err := tx.Exec(ctx, `DELETE FROM whatsapp_catalogs`)
		if err != nil {
			return err
		}
		if t.RowsAffected() == 0 {
			return ErrNoCatalog
		}
		if _, err := tx.Exec(ctx, `DELETE FROM whatsapp_catalog_items`); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_catalog.disconnected", ResourceType: "store", ResourceID: storeID.String()})
	})
}

// SyncNow queues a sync.
func (s *Service) SyncNow(ctx context.Context) error {
	if err := authz.Require(ctx, authz.SettingsNotifications); err != nil {
		return err
	}
	storeID := current(ctx).ID
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := loadSettings(ctx, tx); err != nil {
			return err
		}
		if on, err := s.on(ctx, tx); err != nil || !on {
			return errors.Join(err, ErrOff)
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, SyncArgs{Store: jobs.Store{ID: storeID}}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "whatsapp_catalog.sync_requested", ResourceType: "store", ResourceID: storeID.String()})
	})
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// metaRefused turns Meta's refusal into a message for the merchant; other
// failures (Meta unreachable) stay errors.
func metaRefused(err error, msg string) error {
	if errors.Is(err, notify.ErrWhatsAppPermanent) {
		return errs.Invalid("meta_refused", msg+" ("+lastLine(err)+")")
	}
	return errs.Unavailable("meta_unavailable", "Meta didn't answer. Try again in a minute.", err)
}

func lastLine(err error) string {
	parts := strings.Split(err.Error(), "\n")
	return parts[len(parts)-1]
}

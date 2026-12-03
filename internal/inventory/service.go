package inventory

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/inventory/inventorydb"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Engine owns Apply; it has no request dependencies so orders, checkout and
// jobs can call it inside their own transactions.
type Engine struct {
	events outbox.Emitter
	// router narrows where online orders' lines may ship from (app
	// fulfillment constraints, specs-v2/43); nil: any location.
	router Router
}

type Config struct {
	GotenbergURL string // PDF rendering (purchase orders)
}

type Service struct {
	Engine
	cfg     Config
	tdb     *db.TenantDB
	pool    *pgxpool.Pool // sooquna_platform: platform-wide sweeps
	jobs    *jobs.Client
	rc      redis.Cmdable
	billing *billing.Service
	media   *media.Service
	log     *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, pool *pgxpool.Pool, jc *jobs.Client, rc redis.Cmdable, bill *billing.Service, ms *media.Service, log *slog.Logger) *Service {
	return &Service{Engine: Engine{events: outbox.Emitter{Jobs: jc}}, cfg: cfg, tdb: tdb, pool: pool, jobs: jc, rc: rc, billing: bill, media: ms, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx, q *inventorydb.Queries) error) error {
	return wrap(s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		return fn(tx, inventorydb.New(tx))
	}))
}

func wrap(err error) error {
	var ie *InsufficientError
	if errors.As(err, &ie) {
		return ie.AsProblem()
	}
	var e *errs.Error
	if err == nil || errors.As(err, &e) {
		return err
	}
	return errs.Internal(err)
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- catalog hooks (catalog.InventoryHooks) ----------

// VariantsCreated gives each new variant an inventory item and a zero level
// at every active location, in the product's transaction.
func (s *Service) VariantsCreated(ctx context.Context, tx db.TenantTx, vs []catalog.VariantRef) error {
	q := inventorydb.New(tx)
	for _, v := range vs {
		item, err := q.InsertItem(ctx, inventorydb.InsertItemParams{StoreID: tx.StoreID(), ID: ids.New(), VariantID: v.VariantID, Tracked: v.Tracked})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE variants SET inventory_item_id = $2 WHERE id = $1`, v.VariantID, item.ID); err != nil {
			return err
		}
		if err := q.EnsureLevelsForItem(ctx, inventorydb.EnsureLevelsForItemParams{StoreID: tx.StoreID(), ItemID: item.ID}); err != nil {
			return err
		}
		var changes []Change
		for _, iq := range v.Quantities {
			// Starting stock is an inventory change: same rules as /inventory/adjust.
			if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
				return err
			}
			if err := requireLocation(ctx, iq.LocationID); err != nil {
				return err
			}
			n := iq.Available
			changes = append(changes, Change{ItemID: item.ID, LocationID: iq.LocationID, State: Available, Set: &n, Reason: "correction", Note: "initial stock"})
		}
		if _, err := s.Apply(ctx, tx, changes); err != nil {
			return err
		}
	}
	return nil
}

// VariantsDeleted removes items of deleted variants. Stock they still hold
// is written off in the ledger first, so history explains where it went.
func (s *Service) VariantsDeleted(ctx context.Context, tx db.TenantTx, items []uuid.UUID) error {
	levels, err := inventorydb.New(tx).LevelsOfItems(ctx, items)
	if err != nil {
		return err
	}
	var changes []Change
	zero := 0
	for _, l := range levels {
		for _, st := range []State{Available, Damaged, SafetyStock, QualityControl} {
			v := map[State]int32{Available: l.Available, Damaged: l.Damaged, SafetyStock: l.SafetyStock, QualityControl: l.QualityControl}[st]
			if v != 0 {
				changes = append(changes, Change{ItemID: l.InventoryItemID, LocationID: l.LocationID, State: st, Set: &zero,
					Reason: "other", Note: "variant deleted"})
			}
		}
	}
	if _, err := s.Apply(ctx, tx, changes); err != nil {
		var ie *InsufficientError
		if !errors.As(err, &ie) {
			return err
		}
	}
	return inventorydb.New(tx).DeleteItems(ctx, items)
}

// SetInitialStock sets available at the store's first active location
// (product CSV "Variant Inventory Qty").
func (s *Service) SetInitialStock(ctx context.Context, tx db.TenantTx, variantID uuid.UUID, qty int) error {
	q := inventorydb.New(tx)
	item, err := q.ItemByVariant(ctx, variantID)
	if err != nil {
		return err
	}
	locs, err := q.ListLocations(ctx)
	if err != nil {
		return err
	}
	for _, l := range locs {
		if l.IsActive {
			_, err := s.Apply(ctx, tx, []Change{{ItemID: item.ID, LocationID: l.ID, State: Available, Set: &qty, Reason: "correction", RefType: "import"}})
			return err
		}
	}
	return nil
}

// ---------- settings ----------

type Settings struct {
	ReserveAt          string `json:"reserve_at"` // checkout | order
	ReservationMinutes int32  `json:"reservation_minutes"`
	LowStockThreshold  int32  `json:"low_stock_threshold"`
	LowStockDigest     bool   `json:"low_stock_digest"`
	Version            int32  `json:"version"`
}

func settingsView(r inventorydb.InventorySetting) Settings {
	return Settings{ReserveAt: r.ReserveAt, ReservationMinutes: r.ReservationMinutes, LowStockThreshold: r.LowStockThreshold,
		LowStockDigest: r.LowStockDigest, Version: r.Version}
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return Settings{}, err
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		r, err := q.GetSettings(ctx, tx.StoreID())
		out = settingsView(r)
		return err
	})
	return out, err
}

func (s *Service) UpdateSettings(ctx context.Context, in Settings) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Settings{}, err
	}
	if in.ReserveAt != "checkout" && in.ReserveAt != "order" {
		return Settings{}, fieldErr("reserve_at", "invalid", "Choose checkout or order.")
	}
	if in.ReservationMinutes < 1 || in.ReservationMinutes > 1440 || in.LowStockThreshold < 0 {
		return Settings{}, errs.Invalid("invalid_settings", "Check the values.")
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		cur, err := q.GetSettings(ctx, tx.StoreID())
		if err != nil {
			return err
		}
		r, err := q.UpdateSettings(ctx, inventorydb.UpdateSettingsParams{StoreID: tx.StoreID(), ReserveAt: in.ReserveAt,
			ReservationMinutes: in.ReservationMinutes, LowStockThreshold: in.LowStockThreshold, LowStockDigest: in.LowStockDigest, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "These settings were changed by someone else.")
		}
		if err != nil {
			return err
		}
		out = settingsView(r)
		return audit.Write(ctx, tx, audit.Entry{Action: "inventory.settings_updated", ResourceType: "inventory_settings",
			ResourceID: tx.StoreID().String(), Changes: audit.Diff(settingsView(cur), out)})
	})
	return out, err
}

// ---------- location scope ----------

// allowedLocation enforces location-scoped staff (specs 09 §8).
func allowedLocation(ctx context.Context, id uuid.UUID) bool {
	scope := authz.LocationScope(ctx)
	return scope == nil || slices.Contains(scope, id)
}

func requireLocation(ctx context.Context, id uuid.UUID) error {
	if !allowedLocation(ctx, id) {
		return errs.Forbidden("location_forbidden", "You don't have access to this location.")
	}
	return nil
}

// ---------- inventory list (the Inventory page) ----------

type ListFilter struct {
	LocationID  *uuid.UUID
	Query       string
	LowStock    bool
	OutOfStock  bool
	Vendor      string
	ProductType string
	ItemIDs     []uuid.UUID
	Limit       int
	After       string
}

type Row struct {
	ItemID       uuid.UUID `json:"inventory_item_id"`
	VariantID    uuid.UUID `json:"variant_id"`
	ProductID    uuid.UUID `json:"product_id"`
	ProductTitle string    `json:"product_title"`
	VariantTitle string    `json:"variant_title"`
	SKU          string    `json:"sku"`
	Barcode      string    `json:"barcode"`
	Image        string    `json:"image,omitempty"`
	Tracked      bool      `json:"tracked"`
	Policy       string    `json:"inventory_policy"`
	Threshold    int       `json:"low_stock_threshold"`
	Level
}

type PageInfo struct {
	HasNextPage bool   `json:"has_next_page"`
	EndCursor   string `json:"end_cursor,omitempty"`
}

func (s *Service) List(ctx context.Context, f ListFilter) ([]Row, PageInfo, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return nil, PageInfo{}, err
	}
	if f.LocationID != nil {
		if err := requireLocation(ctx, *f.LocationID); err != nil {
			return nil, PageInfo{}, err
		}
	}
	limit := f.Limit
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	args := []any{}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	levelWhere := "loc.is_active"
	if f.LocationID != nil {
		levelWhere += " AND lv.location_id = " + arg(*f.LocationID)
	} else if scope := authz.LocationScope(ctx); scope != nil {
		levelWhere += " AND lv.location_id = ANY(" + arg(scope) + ")"
	}
	where := []string{"p.deleted_at IS NULL"}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
		ph := arg(like)
		where = append(where, "(lower(p.title) LIKE "+ph+" OR lower(v.sku) LIKE "+ph+" OR v.barcode = "+arg(q)+")")
	}
	if f.Vendor != "" {
		where = append(where, "p.vendor = "+arg(f.Vendor))
	}
	if f.ProductType != "" {
		where = append(where, "p.product_type = "+arg(f.ProductType))
	}
	if len(f.ItemIDs) > 0 {
		where = append(where, "i.id = ANY("+arg(f.ItemIDs)+")")
	}
	having := []string{}
	if f.OutOfStock {
		having = append(having, "i.tracked AND coalesce(sum(lv.available), 0) <= 0")
	}
	if f.LowStock {
		having = append(having, "i.tracked AND coalesce(sum(lv.available), 0) <= coalesce(i.low_stock_threshold, st.low_stock_threshold, 5)")
	}
	if f.After != "" {
		raw, err := base64.RawURLEncoding.DecodeString(f.After)
		parts := strings.SplitN(string(raw), "|", 2)
		if err != nil || len(parts) != 2 {
			return nil, PageInfo{}, errs.Invalid("invalid_cursor", "The page cursor is invalid.")
		}
		vid, err := uuid.Parse(parts[1])
		if err != nil {
			return nil, PageInfo{}, errs.Invalid("invalid_cursor", "The page cursor is invalid.")
		}
		where = append(where, "(lower(p.title), v.position, v.id) > (lower("+arg(parts[0])+"), (SELECT position FROM variants WHERE id = "+arg(vid)+"), "+arg(vid)+")")
	}
	havingSQL := ""
	if len(having) > 0 {
		havingSQL = " HAVING " + strings.Join(having, " AND ")
	}
	sql := fmt.Sprintf(`SELECT i.id, v.id, p.id, p.title, v.title, v.sku, v.barcode, i.tracked, v.inventory_policy::text,
		coalesce(i.low_stock_threshold, st.low_stock_threshold, 5),
		coalesce(sum(lv.available), 0), coalesce(sum(lv.committed), 0), coalesce(sum(lv.reserved), 0), coalesce(sum(lv.incoming), 0),
		coalesce(sum(lv.damaged), 0), coalesce(sum(lv.safety_stock), 0), coalesce(sum(lv.quality_control), 0),
		(SELECT pm.asset_id FROM product_media pm WHERE pm.store_id = p.store_id AND pm.product_id = p.id AND pm.asset_id IS NOT NULL
		   AND (v.image_media_id IS NULL OR pm.id = v.image_media_id) ORDER BY (pm.id = v.image_media_id) DESC NULLS LAST, pm.position LIMIT 1)
		FROM inventory_items i
		JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
		JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		LEFT JOIN inventory_settings st ON st.store_id = i.store_id
		LEFT JOIN (inventory_levels lv JOIN locations loc ON loc.store_id = lv.store_id AND loc.id = lv.location_id AND %s)
		  ON lv.store_id = i.store_id AND lv.inventory_item_id = i.id
		WHERE %s
		GROUP BY i.store_id, i.id, v.store_id, v.id, p.store_id, p.id, st.low_stock_threshold%s
		ORDER BY lower(p.title), v.position, v.id LIMIT %d`, levelWhere, strings.Join(where, " AND "), havingSQL, limit+1)

	var out []Row
	var info PageInfo
	err := s.inStore(ctx, func(tx db.TenantTx, _ *inventorydb.Queries) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		assets := map[uuid.UUID][]int{}
		for rows.Next() {
			var r Row
			var asset *uuid.UUID
			if err := rows.Scan(&r.ItemID, &r.VariantID, &r.ProductID, &r.ProductTitle, &r.VariantTitle, &r.SKU, &r.Barcode, &r.Tracked,
				&r.Policy, &r.Threshold, &r.Available, &r.Committed, &r.Reserved, &r.Incoming, &r.Damaged, &r.Safety, &r.QC, &asset); err != nil {
				rows.Close()
				return err
			}
			if f.LocationID != nil {
				r.LocationID = *f.LocationID // otherwise totals across locations
			}
			r.Level.ItemID = r.ItemID
			r.computeOnHand()
			if asset != nil {
				assets[*asset] = append(assets[*asset], len(out))
			}
			out = append(out, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) > limit {
			out, info.HasNextPage = out[:limit], true
			last := out[limit-1]
			info.EndCursor = base64.RawURLEncoding.EncodeToString([]byte(last.ProductTitle + "|" + last.VariantID.String()))
		}
		if len(assets) > 0 && s.media != nil {
			idList := make([]uuid.UUID, 0, len(assets))
			for id := range assets {
				idList = append(idList, id)
			}
			views, err := s.media.Views(ctx, tx, idList)
			if err != nil {
				return err
			}
			for id, idxs := range assets {
				for _, i := range idxs {
					if i < len(out) {
						out[i].Image = thumb(views[id])
					}
				}
			}
		}
		return nil
	})
	if out == nil {
		out = []Row{}
	}
	return out, info, err
}

func thumb(a media.Asset) string {
	for _, v := range a.Variants {
		if v.Format == "webp" && v.Width >= 100 {
			return v.URL
		}
	}
	return a.URL
}

// ItemLevels returns per-location levels for the given items (product editor).
func (s *Service) ItemLevels(ctx context.Context, items []uuid.UUID) (map[uuid.UUID][]LocationLevel, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]LocationLevel{}
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		rows, err := q.LevelsOfItems(ctx, items)
		for _, r := range rows {
			if !allowedLocation(ctx, r.LocationID) {
				continue
			}
			l := LocationLevel{LocationName: r.LocationName, Level: Level{ItemID: r.InventoryItemID, LocationID: r.LocationID,
				Available: int(r.Available), Committed: int(r.Committed), Reserved: int(r.Reserved), Incoming: int(r.Incoming),
				Damaged: int(r.Damaged), Safety: int(r.SafetyStock), QC: int(r.QualityControl)}}
			l.computeOnHand()
			out[r.InventoryItemID] = append(out[r.InventoryItemID], l)
		}
		return err
	})
	return out, err
}

type LocationLevel struct {
	LocationName string `json:"location_name"`
	Level
}

type ItemUpdate struct {
	Tracked           bool   `json:"tracked"`
	LowStockThreshold *int32 `json:"low_stock_threshold"`
}

func (s *Service) UpdateItem(ctx context.Context, id uuid.UUID, in ItemUpdate) error {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		cur, err := q.GetItem(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("inventory_item_not_found", "Inventory item not found.")
		}
		if err != nil {
			return err
		}
		upd, err := q.SetItemTracking(ctx, inventorydb.SetItemTrackingParams{ID: id, Tracked: in.Tracked, LowStockThreshold: in.LowStockThreshold})
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "inventory_item.updated", ResourceType: "inventory_item", ResourceID: id.String(),
			Changes: audit.Diff(map[string]any{"tracked": cur.Tracked, "low_stock_threshold": cur.LowStockThreshold},
				map[string]any{"tracked": upd.Tracked, "low_stock_threshold": upd.LowStockThreshold})}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "inventory_item.updated", outbox.Resource{Type: "inventory_item", ID: id.String()}, nil)
	})
}

// ---------- adjust & move (merchant) ----------

type AdjustInput struct {
	ItemID     uuid.UUID `json:"inventory_item_id"`
	LocationID uuid.UUID `json:"location_id"`
	State      State     `json:"state"`
	Delta      int       `json:"delta"`
	Set        *int      `json:"set"`
	Reason     Reason    `json:"reason"`
	Note       string    `json:"note"`
}

// Adjust applies merchant changes atomically (all or nothing).
func (s *Service) Adjust(ctx context.Context, in []AdjustInput) (map[key]Level, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return nil, err
	}
	if len(in) == 0 || len(in) > 250 {
		return nil, errs.Invalid("invalid_changes", "Send 1 to 250 changes.")
	}
	changes := make([]Change, 0, len(in))
	for i, c := range in {
		f := func(n string) string { return fmt.Sprintf("changes[%d].%s", i, n) }
		if !AdjustableStates[c.State] {
			return nil, fieldErr(f("state"), "invalid", "Only available, damaged, safety stock and quality control can be adjusted.")
		}
		if c.Reason == "" {
			c.Reason = "correction"
		}
		if !slices.Contains(ManualReasons, c.Reason) {
			return nil, fieldErr(f("reason"), "invalid", "Unknown reason.")
		}
		if err := requireLocation(ctx, c.LocationID); err != nil {
			return nil, err
		}
		changes = append(changes, Change{ItemID: c.ItemID, LocationID: c.LocationID, State: c.State, Delta: c.Delta, Set: c.Set,
			Reason: c.Reason, Note: strings.TrimSpace(c.Note), RefType: "adjustment"})
	}
	var out map[key]Level
	err := s.inStore(ctx, func(tx db.TenantTx, _ *inventorydb.Queries) error {
		var err error
		if out, err = s.Apply(ctx, tx, changes); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "inventory.adjusted", ResourceType: "inventory", ResourceID: "adjustment",
			Metadata: map[string]any{"changes": len(changes)}})
	})
	return out, err
}

type MoveInput struct {
	ItemID     uuid.UUID `json:"inventory_item_id"`
	LocationID uuid.UUID `json:"location_id"`
	From       State     `json:"from_state"`
	To         State     `json:"to_state"`
	Qty        int       `json:"qty"`
	Note       string    `json:"note"`
}

// Move shifts units between merchant buckets (e.g. available -> damaged).
func (s *Service) Move(ctx context.Context, in MoveInput) (map[key]Level, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return nil, err
	}
	if !AdjustableStates[in.From] || !AdjustableStates[in.To] || in.From == in.To || in.Qty <= 0 {
		return nil, errs.Invalid("invalid_move", "Choose two different states and a positive quantity.")
	}
	if err := requireLocation(ctx, in.LocationID); err != nil {
		return nil, err
	}
	var out map[key]Level
	err := s.inStore(ctx, func(tx db.TenantTx, _ *inventorydb.Queries) error {
		var err error
		out, err = s.Apply(ctx, tx, []Change{
			{ItemID: in.ItemID, LocationID: in.LocationID, State: in.From, Delta: -in.Qty, Reason: "movement", Note: in.Note},
			{ItemID: in.ItemID, LocationID: in.LocationID, State: in.To, Delta: in.Qty, Reason: "movement", Note: in.Note},
		})
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "inventory.moved", ResourceType: "inventory_item", ResourceID: in.ItemID.String(),
			Metadata: map[string]any{"from": in.From, "to": in.To, "qty": in.Qty, "location_id": in.LocationID.String()}})
	})
	return out, err
}

// ---------- history ----------

type Entry struct {
	ID           uuid.UUID `json:"id"`
	LocationID   uuid.UUID `json:"location_id"`
	LocationName string    `json:"location_name"`
	State        string    `json:"state"`
	Delta        int32     `json:"delta"`
	After        int32     `json:"quantity_after"`
	Reason       string    `json:"reason"`
	RefType      string    `json:"reference_type"`
	RefID        string    `json:"reference_id"`
	Actor        string    `json:"actor"`
	Note         string    `json:"note"`
	CreatedAt    time.Time `json:"created_at"`
}

func (s *Service) History(ctx context.Context, itemID uuid.UUID, locationID *uuid.UUID, limit int, after string) ([]Entry, PageInfo, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return nil, PageInfo{}, err
	}
	if locationID != nil {
		if err := requireLocation(ctx, *locationID); err != nil {
			return nil, PageInfo{}, err
		}
	}
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	p := inventorydb.ItemHistoryParams{ItemID: itemID, LocationID: locationID, Lim: int32(limit + 1)} //nolint:gosec // clamped
	if after != "" {
		raw, err := base64.RawURLEncoding.DecodeString(after)
		var c struct {
			T  time.Time `json:"t"`
			ID uuid.UUID `json:"i"`
		}
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return nil, PageInfo{}, errs.Invalid("invalid_cursor", "The page cursor is invalid.")
		}
		p.Before, p.BeforeID = &c.T, &c.ID
	}
	out := []Entry{}
	var info PageInfo
	err := s.inStore(ctx, func(_ db.TenantTx, q *inventorydb.Queries) error {
		rows, err := q.ItemHistory(ctx, p)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			rows, info.HasNextPage = rows[:limit], true
			raw, _ := json.Marshal(map[string]any{"t": rows[limit-1].CreatedAt, "i": rows[limit-1].ID})
			info.EndCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		for _, r := range rows {
			if !allowedLocation(ctx, r.LocationID) {
				continue
			}
			actor := r.ActorName
			if actor == "" {
				actor = r.ActorType
			}
			name := ""
			if r.LocationName != nil {
				name = *r.LocationName
			}
			out = append(out, Entry{ID: r.ID, LocationID: r.LocationID, LocationName: name, State: string(r.State), Delta: r.Delta,
				After: r.QuantityAfter, Reason: string(r.Reason), RefType: r.ReferenceType, RefID: r.ReferenceID, Actor: actor,
				Note: r.Note, CreatedAt: r.CreatedAt})
		}
		return nil
	})
	return out, info, err
}

// nextNumber issues per-store document numbers (#1001, #1002, ...).
func nextNumber(ctx context.Context, tx db.TenantTx, kind string) (int64, error) {
	return inventorydb.New(tx).NextNumber(ctx, inventorydb.NextNumberParams{StoreID: tx.StoreID(), Kind: kind})
}

func formatMoney(minor int64, currency string) string {
	return money.Money{Amount: minor, Currency: money.Currency(currency)}.Decimal()
}

func toDate(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgtype.Date{Time: *t, Valid: true}
}

func fromDate(d pgtype.Date) *time.Time {
	if !d.Valid {
		return nil
	}
	t := d.Time
	return &t
}

package inventory

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/inventory/inventorydb"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// The sales flow, used by checkout (11) and orders (13), always inside the
// caller's transaction:
//
//	Reserve:  available -> reserved   (payment step, TTL; or skipped when reserve_at = order)
//	Commit:   reserved  -> committed  (order placed)       | CommitDirect: available -> committed
//	Release:  reserved  -> available  (checkout abandoned / expired)
//	Fulfil:   committed -> gone       (shipped; on_hand drops)
//	Cancel:   committed -> available  (order cancelled before fulfilment)
//	Restock:  +available               (return restocked)

// Line is one variant's quantity in a checkout or order.
type Line struct {
	ItemID     uuid.UUID
	LocationID uuid.UUID // zero: the engine allocates
	Qty        int
}

// ErrNoFulfilmentLocation: every location is off or doesn't fulfil online orders.
var ErrNoFulfilmentLocation = errs.Invalid("no_fulfilment_location",
	"No active location fulfils online orders: turn one on in Settings > Locations.")

// Destination is where an online order ships: Allocate consults the router
// only for those (not POS sales, edits or drafts).
type Destination struct {
	CountryCode, ProvinceCode, City, Zip string
}

type destinationKey struct{}

// WithDestination marks ctx as allocating for an online order shipping there.
func WithDestination(ctx context.Context, d Destination) context.Context {
	return context.WithValue(ctx, destinationKey{}, d)
}

// DestinationFrom is the destination WithDestination set.
func DestinationFrom(ctx context.Context) (Destination, bool) {
	d, ok := ctx.Value(destinationKey{}).(Destination)
	return d, ok
}

// Router gives, per line index, the locations a line may ship from (no
// entry: any). Set with SetRouter while wiring the app.
type Router func(ctx context.Context, tx db.TenantTx, lines []Line, dest Destination) (map[int][]uuid.UUID, error)

func (e *Engine) SetRouter(r Router) { e.router = r }

// Allocate picks a location for each line: the first active, online-fulfilling
// location (by position) with enough available; otherwise the first one (it
// only succeeds there for "continue selling" variants). Routing rules (09 §4)
// refine this with fulfillment orders (13); for online orders, apps'
// fulfillment constraints narrow the locations (a constraint that leaves
// no location is ignored).
func (e *Engine) Allocate(ctx context.Context, tx db.TenantTx, lines []Line) ([]Line, error) {
	var allowed map[int][]uuid.UUID
	if dest, ok := DestinationFrom(ctx); ok && e.router != nil {
		var err error
		if allowed, err = e.router(ctx, tx, lines, dest); err != nil {
			return nil, err
		}
	}
	out := make([]Line, len(lines))
	for i, l := range lines {
		out[i] = l
		if l.LocationID != uuid.Nil {
			continue
		}
		var loc uuid.UUID
		pick := func(only []uuid.UUID) error {
			return tx.QueryRow(ctx, `SELECT loc.id FROM locations loc
			LEFT JOIN inventory_levels lv ON lv.store_id = loc.store_id AND lv.location_id = loc.id AND lv.inventory_item_id = $1
			WHERE loc.is_active AND loc.fulfils_online_orders AND (cardinality($3::uuid[]) = 0 OR loc.id = ANY($3))
			ORDER BY (coalesce(lv.available, 0) >= $2) DESC, loc.position, loc.created_at LIMIT 1`, l.ItemID, l.Qty, only).Scan(&loc)
		}
		only := allowed[i]
		if only == nil {
			only = []uuid.UUID{}
		}
		err := pick(only)
		if errors.Is(err, pgx.ErrNoRows) && len(only) > 0 {
			err = pick([]uuid.UUID{})
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNoFulfilmentLocation
		}
		if err != nil {
			return nil, err
		}
		out[i].LocationID = loc
	}
	return out, nil
}

// Reserve holds stock for a checkout until expires. Calling it again for the
// same checkout adds to the hold and extends it.
func (e *Engine) Reserve(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID, lines []Line, ttl time.Duration) ([]Line, error) {
	lines, err := e.Allocate(ctx, tx, lines)
	if err != nil {
		return nil, err
	}
	ref := checkoutID.String()
	var changes []Change
	for _, l := range lines {
		changes = append(changes,
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Available, Delta: -l.Qty, Reason: "reservation", RefType: "checkout", RefID: ref},
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Reserved, Delta: l.Qty, Reason: "reservation", RefType: "checkout", RefID: ref})
	}
	if _, err := e.Apply(ctx, tx, changes); err != nil {
		return nil, err
	}
	tracked, err := trackedItems(ctx, tx, lines)
	if err != nil {
		return nil, err
	}
	q := inventorydb.New(tx)
	exp := time.Now().Add(ttl)
	for _, l := range lines {
		if !tracked[l.ItemID] {
			continue
		}
		if err := q.InsertReservation(ctx, inventorydb.InsertReservationParams{StoreID: tx.StoreID(), ID: ids.New(), CheckoutID: checkoutID,
			InventoryItemID: l.ItemID, LocationID: l.LocationID, Qty: int32(l.Qty), ExpiresAt: exp}); err != nil { //nolint:gosec // qty validated by checkout
			return nil, err
		}
	}
	if _, err := q.ExtendReservations(ctx, inventorydb.ExtendReservationsParams{CheckoutID: checkoutID, ExpiresAt: exp}); err != nil {
		return nil, err
	}
	return lines, nil
}

func trackedItems(ctx context.Context, tx db.TenantTx, lines []Line) (map[uuid.UUID]bool, error) {
	ids := make([]uuid.UUID, len(lines))
	for i, l := range lines {
		ids[i] = l.ItemID
	}
	rows, err := tx.Query(ctx, `SELECT id FROM inventory_items WHERE id = ANY($1) AND tracked`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// Commit turns a checkout's holds into committed stock for the order.
func (e *Engine) Commit(ctx context.Context, tx db.TenantTx, checkoutID, orderID uuid.UUID) error {
	return e.settle(ctx, tx, checkoutID, Committed, "sale", "order", orderID.String())
}

// Release returns a checkout's holds to available (abandoned or expired).
func (e *Engine) Release(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID) error {
	return e.settle(ctx, tx, checkoutID, Available, "reservation_release", "checkout", checkoutID.String())
}

func (e *Engine) settle(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID, to State, reason Reason, refType, refID string) error {
	q := inventorydb.New(tx)
	res, err := q.ReservationsOfCheckout(ctx, checkoutID)
	if err != nil || len(res) == 0 {
		return err
	}
	var changes []Change
	for _, r := range res {
		changes = append(changes,
			Change{ItemID: r.InventoryItemID, LocationID: r.LocationID, State: Reserved, Delta: -int(r.Qty), Reason: reason, RefType: refType, RefID: refID},
			Change{ItemID: r.InventoryItemID, LocationID: r.LocationID, State: to, Delta: int(r.Qty), Reason: reason, RefType: refType, RefID: refID})
	}
	if _, err := e.Apply(ctx, tx, changes); err != nil {
		return err
	}
	return q.DeleteReservationsOfCheckout(ctx, checkoutID)
}

// CommitDirect commits stock at order placement without a prior hold
// (stores that reserve "at order", POS, draft orders).
func (e *Engine) CommitDirect(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, lines []Line) ([]Line, error) {
	lines, err := e.Allocate(ctx, tx, lines)
	if err != nil {
		return nil, err
	}
	ref := orderID.String()
	var changes []Change
	for _, l := range lines {
		changes = append(changes,
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Available, Delta: -l.Qty, Reason: "sale", RefType: "order", RefID: ref},
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Committed, Delta: l.Qty, Reason: "sale", RefType: "order", RefID: ref})
	}
	_, err = e.Apply(ctx, tx, changes)
	return lines, err
}

// SellAt commits a till sale's units at the lines' locations (POS,
// specs-v2/39). oversell: the sale already happened (offline), so available
// may go below zero instead of refusing it.
func (e *Engine) SellAt(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, lines []Line, oversell bool) ([]Line, error) {
	lines, err := e.Allocate(ctx, tx, lines)
	if err != nil {
		return nil, err
	}
	ref := orderID.String()
	var changes []Change
	for _, l := range lines {
		changes = append(changes,
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Available, Delta: -l.Qty, Reason: "sale", RefType: "order", RefID: ref, Oversell: oversell},
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Committed, Delta: l.Qty, Reason: "sale", RefType: "order", RefID: ref})
	}
	_, err = e.Apply(ctx, tx, changes)
	return lines, err
}

// Fulfil removes shipped units (committed -> out of the building).
func (e *Engine) Fulfil(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, lines []Line) error {
	changes := make([]Change, 0, len(lines))
	for _, l := range lines {
		changes = append(changes, Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Committed, Delta: -l.Qty, Reason: "fulfillment",
			RefType: "order", RefID: orderID.String()})
	}
	_, err := e.Apply(ctx, tx, changes)
	return err
}

// CancelCommitted returns committed units to available (order cancelled).
func (e *Engine) CancelCommitted(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, lines []Line) error {
	changes := make([]Change, 0, 2*len(lines))
	for _, l := range lines {
		changes = append(changes,
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Committed, Delta: -l.Qty, Reason: "reservation_release", RefType: "order", RefID: orderID.String()},
			Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Available, Delta: l.Qty, Reason: "reservation_release", RefType: "order", RefID: orderID.String()})
	}
	_, err := e.Apply(ctx, tx, changes)
	return err
}

// Restock adds returned units back to available.
func (e *Engine) Restock(ctx context.Context, tx db.TenantTx, refType, refID string, lines []Line) error {
	changes := make([]Change, 0, len(lines))
	for _, l := range lines {
		changes = append(changes, Change{ItemID: l.ItemID, LocationID: l.LocationID, State: Available, Delta: l.Qty, Reason: "return_restock",
			RefType: refType, RefID: refID})
	}
	_, err := e.Apply(ctx, tx, changes)
	return err
}

// ---------- flash-sale guard (specs 09 §3) ----------

// HotGuard is a fast pre-check for hot items: an atomic Valkey counter
// decremented before the DB transaction, so a flash sale's losers are turned
// away without queueing on row locks. The DB stays the source of truth:
// a counter that's missing means "no opinion", and Give returns units when
// the DB transaction fails or a reservation is released.
type HotGuard struct{ RC redis.Cmdable }

var takeScript = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if not v then return -1 end
if tonumber(v) < tonumber(ARGV[1]) then return 0 end
redis.call('DECRBY', KEYS[1], ARGV[1])
return 1`)

func hotKey(storeID, itemID uuid.UUID) string {
	return cache.ForStore(storeID).Key("hot_stock", itemID.String())
}

// Seed sets the counter from the DB's available (when an item becomes hot).
func (g HotGuard) Seed(ctx context.Context, storeID, itemID uuid.UUID, available int, ttl time.Duration) error {
	return g.RC.Set(ctx, hotKey(storeID, itemID), available, ttl).Err()
}

// ErrSoldOut: the guard is sure there isn't enough stock.
var ErrSoldOut = errors.New("inventory: sold out")

// Take returns nil when the caller may proceed to the DB (taken, or the item
// isn't hot), ErrSoldOut when the counter can't cover qty.
func (g HotGuard) Take(ctx context.Context, storeID, itemID uuid.UUID, qty int) (taken bool, err error) {
	r, err := takeScript.Run(ctx, g.RC, []string{hotKey(storeID, itemID)}, qty).Int()
	switch {
	case err != nil:
		return false, nil //nolint:nilerr // guard unavailable: the DB decides
	case r == 0:
		return false, ErrSoldOut
	}
	return r == 1, nil
}

var giveScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then return redis.call('INCRBY', KEYS[1], ARGV[1]) end
return -1`)

// Give returns units to the counter (DB rejected, or a hold was released).
// It never creates a counter: an item that isn't hot stays that way.
func (g HotGuard) Give(ctx context.Context, storeID, itemID uuid.UUID, qty int) {
	_ = giveScript.Run(ctx, g.RC, []string{hotKey(storeID, itemID)}, qty).Err()
}

// Package inventory is locations, stock levels per state, the adjustment
// ledger, reservations, transfers, purchase orders and stock counts (specs 09).
package inventory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

type State string

const (
	Available      State = "available"
	Committed      State = "committed"
	Reserved       State = "reserved"
	Incoming       State = "incoming"
	Damaged        State = "damaged"
	SafetyStock    State = "safety_stock"
	QualityControl State = "quality_control"
)

var States = []State{Available, Committed, Reserved, Incoming, Damaged, SafetyStock, QualityControl}

// Merchant-adjustable buckets (committed/reserved/incoming move only through
// orders, checkouts, transfers and purchase orders).
var AdjustableStates = map[State]bool{Available: true, Damaged: true, SafetyStock: true, QualityControl: true}

type Reason string

var reasons = map[Reason]bool{"received": true, "correction": true, "sale": true, "return_restock": true, "damaged": true,
	"shrinkage": true, "transfer_out": true, "transfer_in": true, "reservation": true, "reservation_release": true,
	"fulfillment": true, "cycle_count": true, "promotion": true, "movement": true, "other": true}

// Reasons a merchant may pick when adjusting by hand.
var ManualReasons = []Reason{"correction", "received", "damaged", "shrinkage", "return_restock", "promotion", "cycle_count", "other"}

// Selling reasons may take available below zero for "continue selling" variants.
var sellingReasons = map[Reason]bool{"sale": true, "reservation": true}

// Change is one quantity mutation. Exactly one of Delta or Set is used.
type Change struct {
	ItemID     uuid.UUID
	LocationID uuid.UUID
	State      State
	Delta      int
	Set        *int // absolute quantity (counts, corrections)
	Reason     Reason
	RefType    string
	RefID      string
	Note       string
	// Oversell lets a sale take available below zero even when the variant
	// doesn't continue selling: a POS sale already made offline (specs-v2/39).
	Oversell bool
}

// Level is one (item, location) row.
type Level struct {
	ItemID     uuid.UUID `json:"inventory_item_id"`
	LocationID uuid.UUID `json:"location_id"`
	Available  int       `json:"available"`
	Committed  int       `json:"committed"`
	Reserved   int       `json:"reserved"`
	Incoming   int       `json:"incoming"`
	Damaged    int       `json:"damaged"`
	Safety     int       `json:"safety_stock"`
	QC         int       `json:"quality_control"`
	OnHand     int       `json:"on_hand"`
}

func (l *Level) col(s State) *int {
	switch s {
	case Available:
		return &l.Available
	case Committed:
		return &l.Committed
	case Reserved:
		return &l.Reserved
	case Incoming:
		return &l.Incoming
	case Damaged:
		return &l.Damaged
	case SafetyStock:
		return &l.Safety
	case QualityControl:
		return &l.QC
	}
	return nil
}

// on_hand = available + committed + reserved + damaged + safety_stock + quality_control (specs 09 §1).
func (l *Level) computeOnHand() {
	l.OnHand = l.Available + l.Committed + l.Reserved + l.Damaged + l.Safety + l.QC
}

// InsufficientError names the items that would oversell.
type InsufficientError struct {
	Items []uuid.UUID
}

func (e *InsufficientError) Error() string {
	return fmt.Sprintf("inventory: insufficient stock for %d item(s)", len(e.Items))
}

// AsProblem converts to the API error.
func (e *InsufficientError) AsProblem() error {
	ids := make([]string, len(e.Items))
	for i, id := range e.Items {
		ids[i] = id.String()
	}
	return errs.Conflict("insufficient_inventory", "Not enough stock: "+strings.Join(ids, ", "))
}

var (
	ErrNotTracked = errs.Invalid("not_tracked", "Inventory isn't tracked for this variant.")
	ErrBadChange  = errs.Invalid("invalid_change", "Invalid inventory change.")
)

type key struct{ item, loc uuid.UUID }

func keyLess(a, b key) int {
	if c := bytes.Compare(a.item[:], b.item[:]); c != 0 {
		return c
	}
	return bytes.Compare(a.loc[:], b.loc[:])
}

type itemInfo struct {
	tracked       bool
	allowNegative bool
}

// Apply is the only way quantities change (specs 09 §3). In tx it:
//
//	a) merges and sorts changes by (item, location) so concurrent
//	   transactions lock rows in the same order (no deadlocks),
//	b) locks the level rows FOR UPDATE (creating missing rows first),
//	c) validates: no state below zero, available below zero only when
//	   selling a "continue selling" variant,
//	d) writes levels and ledger rows, and emits stock events.
//
// Untracked items are skipped for sales flows (Reserve/Commit/Fulfil) and
// rejected for manual adjustments.
func (e *Engine) Apply(ctx context.Context, tx db.TenantTx, changes []Change) (map[key]Level, error) {
	if len(changes) == 0 {
		return map[key]Level{}, nil
	}
	validState := func(st State) bool { return slices.Contains(States, st) }
	for _, c := range changes {
		switch {
		case c.Set == nil && c.Delta == 0:
			continue // no-op
		case c.Set != nil && c.Delta != 0, c.ItemID == uuid.Nil, c.LocationID == uuid.Nil, !validState(c.State), !reasons[c.Reason]:
			return nil, ErrBadChange
		case c.Set != nil && *c.Set < 0:
			return nil, errs.Invalid("invalid_quantity", "Quantities can't be negative.")
		}
	}
	keys := map[key]bool{}
	var itemIDs []uuid.UUID
	for _, c := range changes {
		k := key{c.ItemID, c.LocationID}
		keys[k] = true
		if !slices.Contains(itemIDs, c.ItemID) {
			itemIDs = append(itemIDs, c.ItemID)
		}
	}
	sorted := make([]key, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	slices.SortFunc(sorted, keyLess)
	slices.SortFunc(itemIDs, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })

	// Item facts (tracking, oversell policy).
	info := map[uuid.UUID]itemInfo{}
	rows, err := tx.Query(ctx, `SELECT i.id, i.tracked, v.inventory_policy = 'continue' FROM inventory_items i
		JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id WHERE i.id = ANY($1)`, itemIDs)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var ii itemInfo
		if err := rows.Scan(&id, &ii.tracked, &ii.allowNegative); err != nil {
			rows.Close()
			return nil, err
		}
		info[id] = ii
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range itemIDs {
		if _, ok := info[id]; !ok {
			return nil, errs.NotFound("inventory_item_not_found", "Inventory item not found.")
		}
	}

	// Create missing level rows (sorted), then lock them in the same order.
	itemArr, locArr := make([]uuid.UUID, len(sorted)), make([]uuid.UUID, len(sorted))
	for i, k := range sorted {
		itemArr[i], locArr[i] = k.item, k.loc
	}
	if _, err := tx.Exec(ctx, `INSERT INTO inventory_levels (store_id, inventory_item_id, location_id)
		SELECT $1, i, l FROM unnest($2::uuid[], $3::uuid[]) AS t(i, l) ORDER BY i, l ON CONFLICT DO NOTHING`, tx.StoreID(), itemArr, locArr); err != nil {
		var pg interface{ SQLState() string }
		if errors.As(err, &pg) && pg.SQLState() == "23503" {
			return nil, errs.NotFound("location_not_found", "Location not found.")
		}
		return nil, err
	}
	levels := map[key]*Level{}
	lrows, err := tx.Query(ctx, `SELECT inventory_item_id, location_id, available, committed, reserved, incoming, damaged, safety_stock, quality_control
		FROM inventory_levels WHERE (inventory_item_id, location_id) IN (SELECT * FROM unnest($1::uuid[], $2::uuid[]))
		ORDER BY inventory_item_id, location_id FOR UPDATE`, itemArr, locArr)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		l := &Level{}
		if err := lrows.Scan(&l.ItemID, &l.LocationID, &l.Available, &l.Committed, &l.Reserved, &l.Incoming, &l.Damaged, &l.Safety, &l.QC); err != nil {
			lrows.Close()
			return nil, err
		}
		levels[key{l.ItemID, l.LocationID}] = l
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}
	totalsBefore, err := availableTotals(ctx, tx, itemIDs)
	if err != nil {
		return nil, err
	}

	// Apply in memory, collecting ledger rows.
	actor := audit.ActorFrom(ctx)
	now := time.Now().UTC()
	var ledger []ledgerRow
	var short []uuid.UUID
	for _, c := range changes {
		if c.Set == nil && c.Delta == 0 {
			continue
		}
		ii := info[c.ItemID]
		if !ii.tracked {
			if c.Reason == "correction" || c.Reason == "cycle_count" || c.Reason == "received" || c.Reason == "damaged" || c.Reason == "shrinkage" || c.Reason == "movement" {
				return nil, ErrNotTracked
			}
			continue
		}
		l := levels[key{c.ItemID, c.LocationID}]
		col := l.col(c.State)
		if col == nil {
			return nil, ErrBadChange
		}
		delta := c.Delta
		if c.Set != nil {
			delta = *c.Set - *col
		}
		if delta == 0 {
			continue
		}
		*col += delta
		mayGoNegative := c.State == Available && (ii.allowNegative || c.Oversell) && sellingReasons[c.Reason]
		// Only taking stock away can run short: a return or delivery into a
		// level that's already below zero (oversold) just brings it closer.
		if *col < 0 && delta < 0 && !mayGoNegative {
			if !slices.Contains(short, c.ItemID) {
				short = append(short, c.ItemID)
			}
			continue
		}
		ledger = append(ledger, ledgerRow{id: ids.New(), item: c.ItemID, loc: c.LocationID, state: c.State, delta: delta, after: *col,
			reason: c.Reason, refType: c.RefType, refID: c.RefID, note: c.Note, at: now})
	}
	if len(short) > 0 {
		return nil, &InsufficientError{Items: short}
	}
	if len(ledger) == 0 {
		return snapshot(levels), nil
	}

	// Write levels (only rows that changed) and the ledger in one batch.
	changed := map[key]bool{}
	for _, r := range ledger {
		changed[key{r.item, r.loc}] = true
	}
	batch := &pgx.Batch{}
	for _, k := range sorted {
		if !changed[k] {
			continue
		}
		l := levels[k]
		batch.Queue(`UPDATE inventory_levels SET available = $3, committed = $4, reserved = $5, incoming = $6, damaged = $7,
			safety_stock = $8, quality_control = $9 WHERE inventory_item_id = $1 AND location_id = $2`,
			l.ItemID, l.LocationID, l.Available, l.Committed, l.Reserved, l.Incoming, l.Damaged, l.Safety, l.QC)
	}
	var sb strings.Builder
	args := []any{tx.StoreID(), actor.Type, actor.ID, actor.Name}
	sb.WriteString(`INSERT INTO inventory_adjustments (store_id, id, inventory_item_id, location_id, state, delta, quantity_after, reason,
		reference_type, reference_id, actor_type, actor_id, actor_name, note, created_at) VALUES `)
	for i, r := range ledger {
		if i > 0 {
			sb.WriteString(", ")
		}
		n := len(args)
		fmt.Fprintf(&sb, "($1, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $2, $3, $4, $%d, $%d)",
			n+1, n+2, n+3, n+4, n+5, n+6, n+7, n+8, n+9, n+10, n+11)
		args = append(args, r.id, r.item, r.loc, string(r.state), r.delta, r.after, string(r.reason), r.refType, r.refID, r.note, r.at)
	}
	batch.Queue(sb.String(), args...)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}

	// Stock events per touched item (thresholds compare total available).
	totalsAfter, err := availableTotals(ctx, tx, itemIDs)
	if err != nil {
		return nil, err
	}
	if err := e.emitStockEvents(ctx, tx, itemIDs, totalsBefore, totalsAfter); err != nil {
		return nil, err
	}
	return snapshot(levels), nil
}

type ledgerRow struct {
	id, item, loc  uuid.UUID
	state          State
	delta, after   int
	reason         Reason
	refType, refID string
	note           string
	at             time.Time
}

func snapshot(levels map[key]*Level) map[key]Level {
	out := make(map[key]Level, len(levels))
	for k, l := range levels {
		c := *l
		c.computeOnHand()
		out[k] = c
	}
	return out
}

func availableTotals(ctx context.Context, tx db.TenantTx, items []uuid.UUID) (map[uuid.UUID]int, error) {
	rows, err := tx.Query(ctx, `SELECT l.inventory_item_id, sum(l.available)::int FROM inventory_levels l
		JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id
		WHERE l.inventory_item_id = ANY($1) AND loc.is_active GROUP BY l.inventory_item_id`, items)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]int{}
	for rows.Next() {
		var id uuid.UUID
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// emitStockEvents: inventory_level.updated (debounced 2s per item) and the
// threshold crossings that feed notifications and back-in-stock alerts.
func (e *Engine) emitStockEvents(ctx context.Context, tx db.TenantTx, items []uuid.UUID, before, after map[uuid.UUID]int) error {
	threshold, err := e.thresholds(ctx, tx, items)
	if err != nil {
		return err
	}
	for _, id := range items {
		res := outbox.Resource{Type: "inventory_item", ID: id.String()}
		if err := e.events.EmitDebounced(ctx, tx, "inventory_level.updated", res, 2*time.Second); err != nil {
			return err
		}
		b, a, t := before[id], after[id], threshold[id]
		data := map[string]string{"available": strconv.Itoa(a)}
		var typ string
		switch {
		case b > 0 && a <= 0:
			typ = "inventory.out_of_stock"
		case b <= 0 && a > 0:
			typ = "inventory.back_in_stock"
		case b > t && a <= t:
			typ = "inventory.low_stock"
		}
		if typ != "" {
			if err := e.events.Emit(ctx, tx, typ, res, data); err != nil {
				return err
			}
		}
	}
	return nil
}

// thresholds: per-item override or the store default.
func (e *Engine) thresholds(ctx context.Context, tx db.TenantTx, items []uuid.UUID) (map[uuid.UUID]int, error) {
	rows, err := tx.Query(ctx, `SELECT i.id, coalesce(i.low_stock_threshold, s.low_stock_threshold, 5) FROM inventory_items i
		LEFT JOIN inventory_settings s ON s.store_id = i.store_id WHERE i.id = ANY($1)`, items)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]int{}
	for rows.Next() {
		var id uuid.UUID
		var t int
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

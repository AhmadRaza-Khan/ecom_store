package launchpad

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// The pre-flight check. Every change is tried for real in a savepoint that
// is rolled back (a dry run): whatever would make the start fail shows up
// here first, against the store as it is now. Then the other events in the
// same time window are compared with this one (two events changing the same
// price, theme, menu or discount at once would put back each other's
// changes), and the products it sells are checked for stock.

// Check runs the pre-flight check and keeps its result on the event.
func (s *Service) Check(ctx context.Context, id uuid.UUID) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	var e Event
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := loadEvent(ctx, tx, id, true); err != nil {
			return err
		}
		if _, err := s.check(ctx, tx, id); err != nil {
			return err
		}
		var err error
		e, err = loadEvent(ctx, tx, id, false)
		return err
	})
	return e, err
}

func (s *Service) check(ctx context.Context, tx db.TenantTx, id uuid.UUID) (Preflight, error) {
	e, err := loadEvent(ctx, tx, id, false)
	if err != nil {
		return Preflight{}, err
	}
	now := s.now()
	pf := Preflight{CheckedAt: &now, Errors: []Issue{}, Warnings: []Issue{}}
	if len(e.Actions) == 0 {
		pf.Errors = append(pf.Errors, Issue{Code: "no_changes", Message: "Add at least one change."})
	}
	// The dry run.
	snaps := map[uuid.UUID]json.RawMessage{}
	if err := s.dryRun(ctx, tx, e, func(a Action, snap json.RawMessage, err error) {
		if err != nil {
			id := a.ID
			msg := "This change can't be applied."
			var fe *errs.Error
			if errors.As(err, &fe) {
				msg = fe.Message
			}
			pf.Errors = append(pf.Errors, Issue{Code: "step_fails", Message: msg, ActionID: &id})
			return
		}
		snaps[a.ID] = snap
	}); err != nil {
		return pf, err
	}
	// Conflicts with other events in the same window.
	mine, err := keysOf(ctx, tx, e.Actions)
	if err != nil {
		return pf, err
	}
	rows, err := tx.Query(ctx, `SELECT id, name FROM launch_events WHERE id <> $1
		AND (status IN ('scheduled', 'running', 'live', 'reverting') OR (status = 'failed' AND failed_phase = 'end'))
		AND ($3::timestamptz IS NULL OR starts_at < $3) AND (ends_at IS NULL OR ends_at > $2)`, id, e.StartsAt, e.EndsAt)
	if err != nil {
		return pf, err
	}
	type other struct {
		id   uuid.UUID
		name string
	}
	others, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (other, error) {
		var o other
		err := r.Scan(&o.id, &o.name)
		return o, err
	})
	if err != nil {
		return pf, err
	}
	for _, o := range others {
		acts, err := loadActions(ctx, tx, o.id)
		if err != nil {
			return pf, err
		}
		theirs, err := keysOf(ctx, tx, acts)
		if err != nil {
			return pf, err
		}
		var shared []string
		for k := range mine {
			if theirs[k] {
				shared = append(shared, k)
			}
		}
		if len(shared) > 0 {
			oid := o.id
			pf.Errors = append(pf.Errors, Issue{Code: "conflict", EventID: &oid,
				Message: `"` + o.name + `" changes the same ` + describe(shared) + ` at the same time. Change the times or the changes so they don't overlap.`})
		}
	}
	// Stock.
	products, err := soldProducts(ctx, tx, e.Actions)
	if err != nil {
		return pf, err
	}
	if len(products) > 0 {
		rows, err := tx.Query(ctx, `SELECT p.title FROM products p WHERE p.id = ANY($1) AND p.deleted_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM variants v LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.variant_id = v.id
			WHERE v.product_id = p.id AND (i.id IS NULL OR NOT i.tracked OR
				(SELECT coalesce(sum(l.available), 0) FROM inventory_levels l WHERE l.inventory_item_id = i.id) > 0))
			ORDER BY p.title`, products)
		if err != nil {
			return pf, err
		}
		titles, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return pf, err
		}
		if len(titles) > 0 {
			pf.Warnings = append(pf.Warnings, Issue{Code: "out_of_stock", Message: count(len(titles), "product", "products") +
				" in this event " + map[bool]string{true: "is", false: "are"}[len(titles) == 1] + " out of stock: " + sample(titles) + "."})
		}
	}
	for _, a := range e.Actions {
		if a.Kind == KindPassword {
			var p passwordParams
			_ = json.Unmarshal(a.Params, &p)
			if p.Enabled {
				pf.Warnings = append(pf.Warnings, Issue{Code: "store_closes", Message: "Visitors will need the password to see your store during the event."})
			}
		}
	}
	if e.EndsAt == nil && len(e.Actions) > 0 {
		pf.Warnings = append(pf.Warnings, Issue{Code: "no_end", Message: "There's no end time: the changes stay after the start."})
	}
	raw, _ := json.Marshal(pf)
	_, err = tx.Exec(ctx, `UPDATE launch_events SET preflight = $2 WHERE id = $1`, id, raw)
	return pf, err
}

// dryRun applies the pending changes in a savepoint, each in its own, and
// rolls everything back.
func (s *Service) dryRun(ctx context.Context, tx db.TenantTx, e Event, each func(a Action, snap json.RawMessage, err error)) error {
	outer, err := tx.PgxTx().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = outer.Rollback(ctx) }()
	for _, a := range e.Actions {
		if a.StartStatus == "done" || a.StartStatus == "skipped" {
			continue
		}
		sp, err := outer.Begin(ctx)
		if err != nil {
			return err
		}
		snap, aerr := s.apply(ctx, tx, actionRow{ID: a.ID, Kind: a.Kind, Params: a.Params})
		if aerr != nil {
			if err := sp.Rollback(ctx); err != nil {
				return err
			}
			each(a, nil, aerr)
			continue
		}
		if err := sp.Commit(ctx); err != nil {
			return err
		}
		raw, _ := json.Marshal(snap)
		each(a, raw, nil)
	}
	return outer.Rollback(ctx)
}

// keysOf names what each change touches, for the overlap check.
func keysOf(ctx context.Context, tx db.TenantTx, acts []Action) (map[string]bool, error) {
	out := map[string]bool{}
	for _, a := range acts {
		switch a.Kind {
		case KindThemePublish:
			out["theme"] = true
		case KindThemeFile:
			out["file:"+pathOf(a.Params)] = true
		case KindProductsPublish, KindCollectionsPublish, KindDiscounts:
			var p struct {
				IDs []uuid.UUID `json:"ids"`
			}
			_ = json.Unmarshal(a.Params, &p)
			for _, id := range p.IDs {
				out[a.Kind+":"+id.String()] = true
			}
		case KindPrices:
			var p priceParams
			_ = json.Unmarshal(a.Params, &p)
			list, err := targetIDs(ctx, tx, p)
			if err != nil {
				return nil, err
			}
			for _, id := range list {
				out["variant:"+id.String()] = true
			}
		case KindMenu:
			var p menuParams
			_ = json.Unmarshal(a.Params, &p)
			out["menu:"+p.MenuID.String()] = true
		case KindPassword:
			out["password"] = true
		}
	}
	return out, nil
}

func describe(keys []string) string {
	kinds := map[string]bool{}
	for _, k := range keys {
		kind, _, _ := strings.Cut(k, ":")
		kinds[kind] = true
	}
	names := map[string]string{"theme": "theme", "file": "theme files", "variant": "prices", KindProductsPublish: "products",
		KindCollectionsPublish: "collections", KindDiscounts: "discounts", "menu": "menu", "password": "password page"}
	var out []string
	for _, k := range []string{"theme", "file", "variant", KindProductsPublish, KindCollectionsPublish, KindDiscounts, "menu", "password"} {
		if kinds[k] {
			out = append(out, names[k])
		}
	}
	return strings.Join(out, ", ")
}

// targetIDs is the variants a price change touches now.
func targetIDs(ctx context.Context, tx db.TenantTx, p priceParams) ([]uuid.UUID, error) {
	switch {
	case p.Mode == "variants":
		out := make([]uuid.UUID, 0, len(p.Changes))
		for _, c := range p.Changes {
			out = append(out, c.VariantID)
		}
		return out, nil
	case p.CollectionID != nil:
		rows, err := tx.Query(ctx, `SELECT v.id FROM variants v JOIN collection_products cp ON cp.store_id = v.store_id AND cp.product_id = v.product_id
			WHERE cp.collection_id = $1`, *p.CollectionID)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	default:
		rows, err := tx.Query(ctx, `SELECT id FROM variants WHERE product_id = ANY($1)`, p.ProductIDs)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	}
}

// soldProducts: what the event puts on sale or on show.
func soldProducts(ctx context.Context, tx db.TenantTx, acts []Action) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, a := range acts {
		switch a.Kind {
		case KindProductsPublish:
			var p publishParams
			_ = json.Unmarshal(a.Params, &p)
			if p.Publish {
				out = append(out, p.IDs...)
			}
		case KindPrices:
			var p priceParams
			_ = json.Unmarshal(a.Params, &p)
			list, err := targetIDs(ctx, tx, p)
			if err != nil {
				return nil, err
			}
			if len(list) == 0 {
				continue
			}
			rows, err := tx.Query(ctx, `SELECT DISTINCT product_id FROM variants WHERE id = ANY($1)`, list)
			if err != nil {
				return nil, err
			}
			ps, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return nil, err
			}
			out = append(out, ps...)
		}
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(out), nil
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func sample(list []string) string {
	if len(list) <= 3 {
		return strings.Join(list, ", ")
	}
	return strings.Join(list[:3], ", ") + " and " + strconv.Itoa(len(list)-3) + " more"
}

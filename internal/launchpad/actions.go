package launchpad

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// The changes an event makes. Each kind validates its settings when the
// event is saved, applies them at the start (returning a snapshot of what
// it replaced) and reverts from that snapshot at the end.

const (
	KindThemePublish       = "theme_publish"
	KindThemeFile          = "theme_file"
	KindProductsPublish    = "products_publish"
	KindCollectionsPublish = "collections_publish"
	KindPrices             = "prices"
	KindDiscounts          = "discounts"
	KindMenu               = "menu"
	KindPassword           = "password"
)

var Kinds = []string{KindThemePublish, KindThemeFile, KindProductsPublish, KindCollectionsPublish, KindPrices, KindDiscounts, KindMenu, KindPassword}

type themePublishParams struct {
	ThemeID uuid.UUID `json:"theme_id"`
}

// themeFileParams: a JSON template, section group or the theme settings.
// ThemeID nil means the theme live at that point of the start (after an
// earlier theme_publish, the new one).
type themeFileParams struct {
	ThemeID *uuid.UUID `json:"theme_id"`
	Path    string     `json:"path"`
	Content string     `json:"content"`
}

type publishParams struct {
	IDs     []uuid.UUID `json:"ids"`
	Publish bool        `json:"publish"`
}

// priceParams: explicit prices per variant, or a percentage off every
// variant of a collection or of chosen products.
type priceParams struct {
	Mode         string        `json:"mode"` // variants | percent
	Changes      []priceChange `json:"changes,omitempty"`
	CollectionID *uuid.UUID    `json:"collection_id,omitempty"`
	ProductIDs   []uuid.UUID   `json:"product_ids,omitempty"`
	Percent      string        `json:"percent,omitempty"`    // "20", "12.5"
	CompareAt    string        `json:"compare_at,omitempty"` // percent: original (show the old price struck through) | keep | clear
}

// priceChange: CompareAtPrice nil keeps it, "" clears it.
type priceChange struct {
	VariantID      uuid.UUID `json:"variant_id"`
	Price          string    `json:"price"`
	CompareAtPrice *string   `json:"compare_at_price,omitempty"`
}

type discountParams struct {
	IDs    []uuid.UUID `json:"ids"`
	Active bool        `json:"active"`
}

type menuParams struct {
	MenuID uuid.UUID          `json:"menu_id"`
	Items  []content.MenuItem `json:"items"`
}

type passwordParams struct {
	Enabled bool `json:"enabled"`
}

func bad(field, msg string) error { return fieldErr(field, "invalid", msg) }

// normalize validates one change's settings and returns them cleaned.
func normalize(ctx context.Context, tx db.TenantTx, currency, kind string, raw json.RawMessage, field string) ([]byte, error) {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	f := field + ".params"
	exists := func(table string, list []uuid.UUID, what string) error {
		var n int
		// nosemgrep: sql-string-concat -- table is one of ours
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE id = ANY($1)`, list).Scan(&n); err != nil {
			return err
		}
		if n != len(dedupe(list)) {
			return bad(f, "Some "+what+" no longer exist.")
		}
		return nil
	}
	var out any
	switch kind {
	case KindThemePublish:
		var p themePublishParams
		if json.Unmarshal(raw, &p) != nil || p.ThemeID == uuid.Nil {
			return nil, bad(f+".theme_id", "Choose a theme.")
		}
		var role string
		err := tx.QueryRow(ctx, `SELECT role::text FROM themes WHERE id = $1`, p.ThemeID).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, bad(f+".theme_id", "That theme no longer exists.")
		}
		if err != nil {
			return nil, err
		}
		if role == "development" {
			return nil, bad(f+".theme_id", "A development theme can't be published.")
		}
		out = p
	case KindThemeFile:
		var p themeFileParams
		if json.Unmarshal(raw, &p) != nil {
			return nil, bad(f, "Choose a theme file.")
		}
		p.Path = strings.TrimSpace(p.Path)
		okPath := strings.HasSuffix(p.Path, ".json") && (strings.HasPrefix(p.Path, "templates/") || strings.HasPrefix(p.Path, "sections/") ||
			p.Path == "config/settings_data.json")
		if !okPath {
			return nil, bad(f+".path", "Choose a JSON template, a section group or config/settings_data.json.")
		}
		if !json.Valid([]byte(p.Content)) {
			return nil, bad(f+".content", "This isn't valid JSON.")
		}
		if len(p.Content) > 512<<10 {
			return nil, bad(f+".content", "This file is too large.")
		}
		if p.ThemeID != nil {
			if err := exists("themes", []uuid.UUID{*p.ThemeID}, "themes"); err != nil {
				return nil, err
			}
		}
		out = p
	case KindProductsPublish, KindCollectionsPublish:
		var p publishParams
		if json.Unmarshal(raw, &p) != nil || len(p.IDs) == 0 {
			return nil, bad(f+".ids", "Choose at least one.")
		}
		p.IDs = dedupe(p.IDs)
		if len(p.IDs) > MaxPriceChanges {
			return nil, bad(f+".ids", "Choose up to 10,000.")
		}
		table, what := "products", "products"
		if kind == KindCollectionsPublish {
			table, what = "collections", "collections"
		}
		if err := exists(table, p.IDs, what); err != nil {
			return nil, err
		}
		out = p
	case KindPrices:
		var p priceParams
		if json.Unmarshal(raw, &p) != nil {
			return nil, bad(f, "Set the new prices.")
		}
		switch p.Mode {
		case "variants":
			if len(p.Changes) == 0 {
				return nil, bad(f+".changes", "Add at least one price.")
			}
			if len(p.Changes) > MaxPriceChanges {
				return nil, bad(f+".changes", "An event can change up to 10,000 prices.")
			}
			seen := map[uuid.UUID]bool{}
			list := make([]uuid.UUID, 0, len(p.Changes))
			for i, c := range p.Changes {
				cf := f + ".changes[" + itoa(i) + "]"
				if seen[c.VariantID] {
					return nil, bad(cf+".variant_id", "This variant is listed twice.")
				}
				seen[c.VariantID] = true
				list = append(list, c.VariantID)
				m, err := money.Parse(c.Price, currency)
				if err != nil || m.Amount < 0 {
					return nil, bad(cf+".price", "Enter a price.")
				}
				p.Changes[i].Price = m.Decimal()
				if c.CompareAtPrice != nil && *c.CompareAtPrice != "" {
					cm, err := money.Parse(*c.CompareAtPrice, currency)
					if err != nil || cm.Amount < 0 {
						return nil, bad(cf+".compare_at_price", "Enter a compare-at price, or leave it empty.")
					}
					d := cm.Decimal()
					p.Changes[i].CompareAtPrice = &d
				}
			}
			if err := exists("variants", list, "variants"); err != nil {
				return nil, err
			}
			p.CollectionID, p.ProductIDs, p.Percent, p.CompareAt = nil, nil, "", ""
		case "percent":
			bps, err := percentBps(p.Percent)
			if err != nil || bps <= 0 || bps >= 10000 {
				return nil, bad(f+".percent", "Enter a percentage between 0 and 100.")
			}
			_ = bps
			if (p.CollectionID == nil) == (len(p.ProductIDs) == 0) {
				return nil, bad(f+".collection_id", "Choose a collection or products.")
			}
			if p.CollectionID != nil {
				if err := exists("collections", []uuid.UUID{*p.CollectionID}, "collections"); err != nil {
					return nil, err
				}
			} else {
				p.ProductIDs = dedupe(p.ProductIDs)
				if err := exists("products", p.ProductIDs, "products"); err != nil {
					return nil, err
				}
			}
			if p.CompareAt == "" {
				p.CompareAt = "original"
			}
			if !slices.Contains([]string{"original", "keep", "clear"}, p.CompareAt) {
				return nil, bad(f+".compare_at", "Choose what happens to compare-at prices.")
			}
			p.Changes = nil
		default:
			return nil, bad(f+".mode", "Choose how prices change.")
		}
		out = p
	case KindDiscounts:
		var p discountParams
		if json.Unmarshal(raw, &p) != nil || len(p.IDs) == 0 {
			return nil, bad(f+".ids", "Choose at least one discount.")
		}
		p.IDs = dedupe(p.IDs)
		if err := exists("discounts", p.IDs, "discounts"); err != nil {
			return nil, err
		}
		out = p
	case KindMenu:
		var p menuParams
		if json.Unmarshal(raw, &p) != nil || p.MenuID == uuid.Nil {
			return nil, bad(f+".menu_id", "Choose a menu.")
		}
		if err := exists("menus", []uuid.UUID{p.MenuID}, "menus"); err != nil {
			return nil, err
		}
		items, err := content.ValidateMenuItems(p.Items)
		if err != nil {
			return nil, err
		}
		p.Items = items
		out = p
	case KindPassword:
		var p passwordParams
		if json.Unmarshal(raw, &p) != nil {
			return nil, bad(f, "Choose whether the password page is on.")
		}
		out = p
	default:
		return nil, bad(field+".kind", "Choose a kind of change.")
	}
	return json.Marshal(out)
}

func dedupe(list []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(list))
	for _, id := range list {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// percentBps reads "12.5" as 1250 hundredths of a percent.
func percentBps(s string) (int64, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return 0, errors.New("not a number")
	}
	r.Mul(r, big.NewRat(100, 1))
	if !r.IsInt() {
		return 0, errors.New("too many decimals")
	}
	return r.Num().Int64(), nil
}

// countOf is how many things a change touches (for the list).
func countOf(kind string, raw json.RawMessage) int {
	switch kind {
	case KindProductsPublish, KindCollectionsPublish, KindDiscounts:
		var p struct {
			IDs []uuid.UUID `json:"ids"`
		}
		_ = json.Unmarshal(raw, &p)
		return len(p.IDs)
	case KindPrices:
		var p priceParams
		_ = json.Unmarshal(raw, &p)
		if p.Mode == "variants" {
			return len(p.Changes)
		}
		return len(p.ProductIDs)
	}
	return 1
}

// ---------- apply and revert ----------

type actionRow struct {
	ID          uuid.UUID
	Kind        string
	Params      json.RawMessage
	Snapshot    json.RawMessage
	StartStatus string
	EndStatus   string
}

type themeSnap struct {
	PreviousThemeID *uuid.UUID `json:"previous_theme_id"`
}

type fileSnap struct {
	ThemeID uuid.UUID `json:"theme_id"`
	Existed bool      `json:"existed"`
	Content string    `json:"content,omitempty"`
}

type publishSnap struct {
	WasPublished []uuid.UUID `json:"was_published"`
}

type priceSnapRow struct {
	ID        uuid.UUID `json:"id"`
	Price     int64     `json:"price"`
	CompareAt *int64    `json:"compare_at"`
}

type priceSnap struct {
	Variants []priceSnapRow `json:"variants"`
}

type discountSnapRow struct {
	ID       uuid.UUID  `json:"id"`
	StartsAt time.Time  `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at"`
}

type discountSnap struct {
	Discounts []discountSnapRow `json:"discounts"`
}

type menuSnap struct {
	Items json.RawMessage `json:"items"`
}

type passwordSnap struct {
	Enabled bool `json:"enabled"`
}

// stepError is a change that couldn't be applied, in the merchant's words.
type stepError struct {
	action uuid.UUID
	msg    string
	err    error
}

func (e *stepError) Error() string { return e.msg }
func (e *stepError) Unwrap() error { return e.err }

func failStep(a actionRow, err error) error {
	msg := "This change couldn't be applied."
	var fe *errs.Error
	if errors.As(err, &fe) {
		msg = fe.Message
	}
	return &stepError{action: a.ID, msg: msg, err: err}
}

// apply makes one change and returns what it replaced.
func (s *Service) apply(ctx context.Context, tx db.TenantTx, a actionRow) (any, error) {
	currency := current(ctx).Currency
	switch a.Kind {
	case KindThemePublish:
		var p themePublishParams
		_ = json.Unmarshal(a.Params, &p)
		prev, err := s.themes.MainIn(ctx, tx)
		if err != nil {
			return nil, err
		}
		if _, err := s.themes.PublishIn(ctx, tx, p.ThemeID); err != nil {
			return nil, err
		}
		snap := themeSnap{}
		if prev != uuid.Nil && prev != p.ThemeID {
			snap.PreviousThemeID = &prev
		}
		return snap, nil
	case KindThemeFile:
		var p themeFileParams
		_ = json.Unmarshal(a.Params, &p)
		var themeID uuid.UUID
		if p.ThemeID != nil {
			themeID = *p.ThemeID
		} else {
			var err error
			if themeID, err = s.themes.MainIn(ctx, tx); err != nil {
				return nil, err
			}
		}
		old, existed, err := s.themes.FileIn(ctx, tx, themeID, p.Path)
		if err != nil {
			return nil, err
		}
		if err := s.themes.WriteFileIn(ctx, tx, themeID, p.Path, []byte(p.Content)); err != nil {
			return nil, err
		}
		return fileSnap{ThemeID: themeID, Existed: existed, Content: string(old)}, nil
	case KindProductsPublish, KindCollectionsPublish:
		var p publishParams
		_ = json.Unmarshal(a.Params, &p)
		resource := resourceOf(a.Kind)
		was, err := s.catalog.OnlineIn(ctx, tx, resource, p.IDs)
		if err != nil {
			return nil, err
		}
		if err := s.catalog.SetOnlineIn(ctx, tx, resource, p.IDs, p.Publish); err != nil {
			return nil, err
		}
		return publishSnap{WasPublished: nonNilIDs(was)}, nil
	case KindPrices:
		var p priceParams
		_ = json.Unmarshal(a.Params, &p)
		return s.applyPrices(ctx, tx, currency, p)
	case KindDiscounts:
		var p discountParams
		_ = json.Unmarshal(a.Params, &p)
		rows, err := tx.Query(ctx, `SELECT id, starts_at, ends_at FROM discounts WHERE id = ANY($1) FOR UPDATE`, p.IDs)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (discountSnapRow, error) {
			var d discountSnapRow
			err := r.Scan(&d.ID, &d.StartsAt, &d.EndsAt)
			return d, err
		})
		if err != nil {
			return nil, err
		}
		if len(list) != len(p.IDs) {
			return nil, errs.Invalid("discount_missing", "Some discounts no longer exist.")
		}
		if p.Active {
			_, err = tx.Exec(ctx, `UPDATE discounts SET starts_at = least(starts_at, now()), ends_at = NULL, version = version + 1 WHERE id = ANY($1)`, p.IDs)
		} else {
			_, err = tx.Exec(ctx, `UPDATE discounts SET ends_at = now(), version = version + 1
				WHERE id = ANY($1) AND starts_at < now() AND (ends_at IS NULL OR ends_at > now())`, p.IDs)
		}
		if err != nil {
			return nil, err
		}
		if err := s.emitAll(ctx, tx, "discount.updated", "discount", p.IDs); err != nil {
			return nil, err
		}
		if list == nil {
			list = []discountSnapRow{}
		}
		return discountSnap{Discounts: list}, nil
	case KindMenu:
		var p menuParams
		_ = json.Unmarshal(a.Params, &p)
		var old json.RawMessage
		err := tx.QueryRow(ctx, `SELECT items FROM menus WHERE id = $1 FOR UPDATE`, p.MenuID).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errs.Invalid("menu_missing", "The menu no longer exists.")
		}
		if err != nil {
			return nil, err
		}
		items, _ := json.Marshal(p.Items)
		if _, err := tx.Exec(ctx, `UPDATE menus SET items = $2, version = version + 1 WHERE id = $1`, p.MenuID, items); err != nil {
			return nil, err
		}
		return menuSnap{Items: old}, nil
	case KindPassword:
		var p passwordParams
		_ = json.Unmarshal(a.Params, &p)
		var was, hasPassword bool
		if err := tx.QueryRow(ctx, `SELECT password_protected, storefront_password_hash IS NOT NULL FROM store_settings`).Scan(&was, &hasPassword); err != nil {
			return nil, err
		}
		if p.Enabled && !hasPassword {
			return nil, errs.Invalid("no_password", "Set a storefront password first (Online store › Preferences).")
		}
		if _, err := tx.Exec(ctx, `UPDATE store_settings SET password_protected = $1`, p.Enabled); err != nil {
			return nil, err
		}
		return passwordSnap{Enabled: was}, nil
	}
	return nil, errs.Invalid("unknown_change", "Unknown change.")
}

// revert puts back what apply replaced.
func (s *Service) revert(ctx context.Context, tx db.TenantTx, a actionRow) error {
	if len(a.Snapshot) == 0 {
		return nil
	}
	switch a.Kind {
	case KindThemePublish:
		var snap themeSnap
		_ = json.Unmarshal(a.Snapshot, &snap)
		if snap.PreviousThemeID == nil {
			return nil
		}
		if _, err := s.themes.ThemeIn(ctx, tx, *snap.PreviousThemeID); err != nil {
			return errs.Invalid("theme_missing", "The theme to switch back to was deleted. Publish a theme yourself, then skip this step.")
		}
		_, err := s.themes.PublishIn(ctx, tx, *snap.PreviousThemeID)
		return err
	case KindThemeFile:
		var snap fileSnap
		_ = json.Unmarshal(a.Snapshot, &snap)
		if _, err := s.themes.ThemeIn(ctx, tx, snap.ThemeID); err != nil {
			return nil //nolint:nilerr // the theme was deleted: nothing to put back
		}
		if !snap.Existed {
			return s.themes.WriteFileIn(ctx, tx, snap.ThemeID, pathOf(a.Params), nil)
		}
		return s.themes.WriteFileIn(ctx, tx, snap.ThemeID, pathOf(a.Params), []byte(snap.Content))
	case KindProductsPublish, KindCollectionsPublish:
		var p publishParams
		_ = json.Unmarshal(a.Params, &p)
		var snap publishSnap
		_ = json.Unmarshal(a.Snapshot, &snap)
		var on, off []uuid.UUID
		for _, id := range p.IDs {
			if slices.Contains(snap.WasPublished, id) {
				on = append(on, id)
			} else {
				off = append(off, id)
			}
		}
		resource := resourceOf(a.Kind)
		if err := s.catalog.SetOnlineIn(ctx, tx, resource, existing(ctx, tx, resource, on), true); err != nil {
			return err
		}
		return s.catalog.SetOnlineIn(ctx, tx, resource, existing(ctx, tx, resource, off), false)
	case KindPrices:
		var snap priceSnap
		_ = json.Unmarshal(a.Snapshot, &snap)
		return s.setPrices(ctx, tx, snap.Variants)
	case KindDiscounts:
		var snap discountSnap
		_ = json.Unmarshal(a.Snapshot, &snap)
		for _, d := range snap.Discounts {
			if _, err := tx.Exec(ctx, `UPDATE discounts SET starts_at = $2, ends_at = $3, version = version + 1 WHERE id = $1`, d.ID, d.StartsAt, d.EndsAt); err != nil {
				return err
			}
		}
		list := make([]uuid.UUID, 0, len(snap.Discounts))
		for _, d := range snap.Discounts {
			list = append(list, d.ID)
		}
		return s.emitAll(ctx, tx, "discount.updated", "discount", list)
	case KindMenu:
		var p menuParams
		_ = json.Unmarshal(a.Params, &p)
		var snap menuSnap
		_ = json.Unmarshal(a.Snapshot, &snap)
		_, err := tx.Exec(ctx, `UPDATE menus SET items = $2, version = version + 1 WHERE id = $1`, p.MenuID, snap.Items)
		return err
	case KindPassword:
		var snap passwordSnap
		_ = json.Unmarshal(a.Snapshot, &snap)
		_, err := tx.Exec(ctx, `UPDATE store_settings SET password_protected = $1`, snap.Enabled)
		return err
	}
	return nil
}

func resourceOf(kind string) string {
	if kind == KindCollectionsPublish {
		return "collection"
	}
	return "product"
}

func pathOf(raw json.RawMessage) string {
	var p themeFileParams
	_ = json.Unmarshal(raw, &p)
	return p.Path
}

func nonNilIDs(list []uuid.UUID) []uuid.UUID {
	if list == nil {
		return []uuid.UUID{}
	}
	return list
}

// existing drops what was deleted during the event.
func existing(ctx context.Context, tx db.TenantTx, resource string, list []uuid.UUID) []uuid.UUID {
	if len(list) == 0 {
		return nil
	}
	q := `SELECT id FROM products WHERE id = ANY($1) AND deleted_at IS NULL`
	if resource == "collection" {
		q = `SELECT id FROM collections WHERE id = ANY($1)`
	}
	rows, err := tx.Query(ctx, q, list)
	if err != nil {
		return nil
	}
	out, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	return out
}

func (s *Service) emitAll(ctx context.Context, tx db.TenantTx, topic, typ string, list []uuid.UUID) error {
	for _, id := range list {
		if err := s.events.Emit(ctx, tx, topic, outbox.Resource{Type: typ, ID: id.String()}, nil); err != nil {
			return err
		}
	}
	return nil
}

// ---------- prices ----------

// priceTargets is the variants a price change touches, with their prices
// now (locked).
func priceTargets(ctx context.Context, tx db.TenantTx, p priceParams) ([]priceSnapRow, error) {
	var rows pgx.Rows
	var err error
	switch {
	case p.Mode == "variants":
		list := make([]uuid.UUID, 0, len(p.Changes))
		for _, c := range p.Changes {
			list = append(list, c.VariantID)
		}
		rows, err = tx.Query(ctx, `SELECT id, price, compare_at_price FROM variants WHERE id = ANY($1) ORDER BY id FOR UPDATE`, list)
	case p.CollectionID != nil:
		rows, err = tx.Query(ctx, `SELECT v.id, v.price, v.compare_at_price FROM variants v
			JOIN collection_products cp ON cp.store_id = v.store_id AND cp.product_id = v.product_id
			JOIN products pr ON pr.store_id = v.store_id AND pr.id = v.product_id
			WHERE cp.collection_id = $1 AND pr.deleted_at IS NULL ORDER BY v.id FOR UPDATE OF v`, *p.CollectionID)
	default:
		rows, err = tx.Query(ctx, `SELECT v.id, v.price, v.compare_at_price FROM variants v
			JOIN products pr ON pr.store_id = v.store_id AND pr.id = v.product_id
			WHERE v.product_id = ANY($1) AND pr.deleted_at IS NULL ORDER BY v.id FOR UPDATE OF v`, p.ProductIDs)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (priceSnapRow, error) {
		var v priceSnapRow
		err := r.Scan(&v.ID, &v.Price, &v.CompareAt)
		return v, err
	})
}

// applyPrices stages every new price and writes them in one statement.
func (s *Service) applyPrices(ctx context.Context, tx db.TenantTx, currency string, p priceParams) (any, error) {
	cur, err := priceTargets(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	if len(cur) > MaxPriceChanges {
		return nil, errs.Invalid("too_many_prices", "This changes more than 10,000 prices. Split it into smaller changes.")
	}
	next := make([]priceSnapRow, 0, len(cur))
	switch p.Mode {
	case "variants":
		byID := map[uuid.UUID]priceChange{}
		for _, c := range p.Changes {
			byID[c.VariantID] = c
		}
		for _, v := range cur {
			c := byID[v.ID]
			m, err := money.Parse(c.Price, currency)
			if err != nil {
				return nil, errs.Invalid("bad_price", "A price couldn't be read.")
			}
			n := priceSnapRow{ID: v.ID, Price: m.Amount, CompareAt: v.CompareAt}
			if c.CompareAtPrice != nil {
				n.CompareAt = nil
				if *c.CompareAtPrice != "" {
					cm, err := money.Parse(*c.CompareAtPrice, currency)
					if err != nil {
						return nil, errs.Invalid("bad_price", "A compare-at price couldn't be read.")
					}
					n.CompareAt = &cm.Amount
				}
			}
			next = append(next, n)
		}
	case "percent":
		bps, _ := percentBps(p.Percent)
		for _, v := range cur {
			// Rounded half up to the currency's minor unit.
			price := (v.Price*(10000-bps) + 5000) / 10000
			n := priceSnapRow{ID: v.ID, Price: price, CompareAt: v.CompareAt}
			switch p.CompareAt {
			case "original":
				orig := v.Price
				if v.CompareAt != nil && *v.CompareAt > orig {
					orig = *v.CompareAt
				}
				n.CompareAt = &orig
			case "clear":
				n.CompareAt = nil
			}
			next = append(next, n)
		}
	}
	if err := s.setPrices(ctx, tx, next); err != nil {
		return nil, err
	}
	if cur == nil {
		cur = []priceSnapRow{}
	}
	return priceSnap{Variants: cur}, nil
}

// setPrices writes variants' prices in one statement, and tells the rest
// of the store (search, feeds, smart collections) once per product.
func (s *Service) setPrices(ctx context.Context, tx db.TenantTx, list []priceSnapRow) error {
	if len(list) == 0 {
		return nil
	}
	idsList := make([]uuid.UUID, len(list))
	prices := make([]int64, len(list))
	compares := make([]*int64, len(list))
	for i, v := range list {
		idsList[i], prices[i], compares[i] = v.ID, v.Price, v.CompareAt
	}
	rows, err := tx.Query(ctx, `UPDATE variants v SET price = c.price, compare_at_price = c.compare_at, version = v.version + 1
		FROM unnest($1::uuid[], $2::bigint[], $3::bigint[]) AS c(id, price, compare_at)
		WHERE v.id = c.id RETURNING v.product_id`, idsList, prices, compares)
	if err != nil {
		return err
	}
	products, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	return s.emitAll(ctx, tx, "product.updated", "product", dedupe(products))
}

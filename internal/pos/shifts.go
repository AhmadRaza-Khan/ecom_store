package pos

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// ---------- shifts and cash ----------

func openShift(ctx context.Context, tx db.TenantTx, deviceID uuid.UUID) (*uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM pos_shifts WHERE device_id = $1 AND closed_at IS NULL`, deviceID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func cashMove(ctx context.Context, tx db.TenantTx, shiftID uuid.UUID, kind string, amount int64, reason string, orderID *uuid.UUID, st Staff) error {
	_, err := tx.Exec(ctx, `INSERT INTO pos_cash_movements (store_id, id, shift_id, kind, amount, reason, order_id, actor_id, actor_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tx.StoreID(), ids.New(), shiftID, kind, amount, clip(reason, 200), orderID, st.UserID, st.Name)
	return err
}

type CashMovement struct {
	Kind      string     `json:"kind"` // float | in | out | sale | refund
	Amount    string     `json:"amount"`
	Reason    string     `json:"reason"`
	OrderID   *uuid.UUID `json:"order_id"`
	ActorName string     `json:"actor_name"`
	At        time.Time  `json:"at"`
}

// ShiftReport is a shift with its Z-report: sales by tender, refunds, cash
// movements, and the drawer's expected against counted cash.
type ShiftReport struct {
	ID           uuid.UUID  `json:"id"`
	Number       int64      `json:"number"`
	DeviceID     uuid.UUID  `json:"device_id"`
	DeviceName   string     `json:"device_name"`
	LocationID   uuid.UUID  `json:"location_id"`
	LocationName string     `json:"location_name"`
	Currency     string     `json:"currency"`
	OpenedBy     string     `json:"opened_by"`
	OpenedAt     time.Time  `json:"opened_at"`
	ClosedBy     string     `json:"closed_by"`
	ClosedAt     *time.Time `json:"closed_at"`
	Notes        string     `json:"notes"`
	// Orders: the sales made in the shift and their totals.
	Orders        int64             `json:"orders"`
	GrossSales    string            `json:"gross_sales"`
	Discounts     string            `json:"discounts"`
	Tax           string            `json:"tax"`
	Tips          string            `json:"tips"`
	Total         string            `json:"total"`
	ByTender      map[string]string `json:"by_tender"` // cash, card_present, gift_card, other
	Unpaid        string            `json:"unpaid"`
	Refunds       string            `json:"refunds"`
	OpeningFloat  string            `json:"opening_float"`
	CashSales     string            `json:"cash_sales"`
	CashRefunds   string            `json:"cash_refunds"`
	CashIn        string            `json:"cash_in"`
	CashOut       string            `json:"cash_out"`
	ExpectedCash  string            `json:"expected_cash"`
	CountedCash   *string           `json:"counted_cash"`
	Variance      *string           `json:"variance"`
	CashMovements []CashMovement    `json:"cash_movements"`
}

// CurrentShift is the device's open shift (nil when none).
func (s *Service) CurrentShift(ctx context.Context) (*ShiftReport, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return nil, err
	}
	d, _ := DeviceFrom(ctx)
	var out *ShiftReport
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		id, err := openShift(ctx, tx, d.ID)
		if err != nil || id == nil {
			return err
		}
		r, err := s.report(ctx, tx, *id)
		out = &r
		return err
	})
	return out, err
}

// OpenShift starts a shift on the device with the cash in the drawer.
func (s *Service) OpenShift(ctx context.Context, openingFloat string) (ShiftReport, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return ShiftReport{}, err
	}
	d, _ := DeviceFrom(ctx)
	st, _ := StaffFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	float, err := parseMoney("opening_float", openingFloat, sc.Currency)
	if err != nil {
		return ShiftReport{}, err
	}
	var out ShiftReport
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if id, err := openShift(ctx, tx, d.ID); err != nil {
			return err
		} else if id != nil {
			return ErrShiftOpen
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO pos_shifts (store_id, id, number, device_id, location_id, currency, opened_by, opened_by_name, opening_float)
			VALUES ($1, $2, coalesce((SELECT max(number) FROM pos_shifts), 0) + 1, $3, $4, $5, $6, $7, $8)`,
			tx.StoreID(), id, d.ID, d.LocationID, sc.Currency, st.UserID, st.Name, float); err != nil {
			return err
		}
		if float > 0 {
			if err := cashMove(ctx, tx, id, "float", float, "Opening float", nil, st); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "pos.shift_opened", ResourceType: "pos_shift", ResourceID: id.String(),
			Metadata: map[string]any{"opening_float": decimal(float, sc.Currency)}}); err != nil {
			return err
		}
		out, err = s.report(ctx, tx, id)
		return err
	})
	return out, err
}

// MoveCash puts cash into the drawer or takes it out (pos.cash_manage).
func (s *Service) MoveCash(ctx context.Context, kind, amount, reason string) (ShiftReport, error) {
	if err := authz.Require(ctx, authz.PosCashManage); err != nil {
		return ShiftReport{}, err
	}
	if kind != "in" && kind != "out" {
		return ShiftReport{}, fieldErr("kind", "invalid", "Choose cash in or cash out.")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ShiftReport{}, fieldErr("reason", "required", "Say why the cash moved.")
	}
	d, _ := DeviceFrom(ctx)
	st, _ := StaffFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	amt, err := parseMoney("amount", amount, sc.Currency)
	if err != nil {
		return ShiftReport{}, err
	}
	if amt <= 0 {
		return ShiftReport{}, fieldErr("amount", "invalid", "Enter an amount.")
	}
	var out ShiftReport
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		id, err := openShift(ctx, tx, d.ID)
		if err != nil {
			return err
		}
		if id == nil {
			return ErrNoShift
		}
		if err := cashMove(ctx, tx, *id, kind, amt, reason, nil, st); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "pos.cash_" + kind, ResourceType: "pos_shift", ResourceID: id.String(),
			Metadata: map[string]any{"amount": decimal(amt, sc.Currency), "reason": reason}}); err != nil {
			return err
		}
		out, err = s.report(ctx, tx, *id)
		return err
	})
	return out, err
}

// CloseShift counts the drawer and closes the shift (the Z-report).
func (s *Service) CloseShift(ctx context.Context, counted, notes string) (ShiftReport, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return ShiftReport{}, err
	}
	d, _ := DeviceFrom(ctx)
	st, _ := StaffFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	cnt, err := parseMoney("counted_cash", counted, sc.Currency)
	if err != nil {
		return ShiftReport{}, err
	}
	var out ShiftReport
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		id, err := openShift(ctx, tx, d.ID)
		if err != nil {
			return err
		}
		if id == nil {
			return ErrNoShift
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM pos_shifts WHERE id = $1 FOR UPDATE`, *id); err != nil {
			return err
		}
		expected, err := expectedCash(ctx, tx, *id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pos_shifts SET closed_at = now(), closed_by = $2, closed_by_name = $3, expected_cash = $4::bigint, counted_cash = $5::bigint,
			variance = $5::bigint - $4::bigint, notes = $6 WHERE id = $1`, *id, st.UserID, st.Name, expected, cnt, clip(notes, 1000)); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "pos.shift_closed", ResourceType: "pos_shift", ResourceID: id.String(),
			Metadata: map[string]any{"expected": decimal(expected, sc.Currency), "counted": decimal(cnt, sc.Currency),
				"variance": decimal(cnt-expected, sc.Currency)}}); err != nil {
			return err
		}
		out, err = s.report(ctx, tx, *id)
		return err
	})
	return out, err
}

// expectedCash: float + cash sales + cash in − cash out − cash refunds.
func expectedCash(ctx context.Context, tx db.TenantTx, shiftID uuid.UUID) (int64, error) {
	var v int64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(CASE WHEN kind IN ('float', 'in', 'sale') THEN amount ELSE -amount END), 0)
		FROM pos_cash_movements WHERE shift_id = $1`, shiftID).Scan(&v)
	return v, err
}

func (s *Service) report(ctx context.Context, tx db.TenantTx, id uuid.UUID) (ShiftReport, error) {
	var r ShiftReport
	var float int64
	var expected, counted, variance *int64
	err := tx.QueryRow(ctx, `SELECT sh.id, sh.number, sh.device_id, d.name, sh.location_id, l.name, sh.currency, sh.opened_by_name, sh.opened_at,
		sh.closed_by_name, sh.closed_at, sh.notes, sh.opening_float, sh.expected_cash, sh.counted_cash, sh.variance
		FROM pos_shifts sh JOIN pos_devices d ON d.store_id = sh.store_id AND d.id = sh.device_id
		JOIN locations l ON l.store_id = sh.store_id AND l.id = sh.location_id WHERE sh.id = $1`, id).
		Scan(&r.ID, &r.Number, &r.DeviceID, &r.DeviceName, &r.LocationID, &r.LocationName, &r.Currency, &r.OpenedBy, &r.OpenedAt,
			&r.ClosedBy, &r.ClosedAt, &r.Notes, &float, &expected, &counted, &variance)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	cur := r.Currency
	r.OpeningFloat = decimal(float, cur)
	var gross, disc, tax, tips, total, unpaid int64
	if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(subtotal + total_discounts), 0), coalesce(sum(total_discounts), 0), coalesce(sum(total_tax), 0),
		coalesce(sum(tip), 0), coalesce(sum(total), 0), coalesce(sum(total) FILTER (WHERE financial_status = 'pending'), 0)
		FROM orders WHERE pos_shift_id = $1 AND cancelled_at IS NULL`, id).Scan(&r.Orders, &gross, &disc, &tax, &tips, &total, &unpaid); err != nil {
		return r, err
	}
	r.GrossSales, r.Discounts, r.Tax, r.Tips, r.Total, r.Unpaid = decimal(gross, cur), decimal(disc, cur), decimal(tax, cur), decimal(tips, cur),
		decimal(total, cur), decimal(unpaid, cur)
	r.ByTender = map[string]string{}
	rows, err := tx.Query(ctx, `SELECT t.method, sum(t.amount) FROM payment_transactions t JOIN orders o ON o.store_id = t.store_id AND o.id = t.order_id
		WHERE o.pos_shift_id = $1 AND t.kind = 'sale' AND t.status = 'success' GROUP BY t.method ORDER BY t.method`, id)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var m string
		var v int64
		if err := rows.Scan(&m, &v); err != nil {
			rows.Close()
			return r, err
		}
		r.ByTender[m] = decimal(v, cur)
	}
	rows.Close()
	var refunds int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(t.amount), 0) FROM payment_transactions t JOIN orders o ON o.store_id = t.store_id AND o.id = t.order_id
		WHERE o.pos_shift_id = $1 AND t.kind = 'refund' AND t.status = 'success'`, id).Scan(&refunds); err != nil {
		return r, err
	}
	r.Refunds = decimal(refunds, cur)
	sums := map[string]int64{}
	mrows, err := tx.Query(ctx, `SELECT kind, amount, reason, order_id, actor_name, created_at FROM pos_cash_movements WHERE shift_id = $1 ORDER BY created_at`, id)
	if err != nil {
		return r, err
	}
	r.CashMovements = []CashMovement{}
	for mrows.Next() {
		var m CashMovement
		var amt int64
		if err := mrows.Scan(&m.Kind, &amt, &m.Reason, &m.OrderID, &m.ActorName, &m.At); err != nil {
			mrows.Close()
			return r, err
		}
		sums[m.Kind] += amt
		m.Amount = decimal(amt, cur)
		r.CashMovements = append(r.CashMovements, m)
	}
	mrows.Close()
	r.CashSales, r.CashRefunds, r.CashIn, r.CashOut = decimal(sums["sale"], cur), decimal(sums["refund"], cur), decimal(sums["in"], cur), decimal(sums["out"], cur)
	exp := sums["float"] + sums["sale"] + sums["in"] - sums["out"] - sums["refund"]
	if expected != nil {
		exp = *expected
	}
	r.ExpectedCash = decimal(exp, cur)
	if counted != nil {
		c := decimal(*counted, cur)
		r.CountedCash = &c
	}
	if variance != nil {
		v := decimal(*variance, cur)
		r.Variance = &v
	}
	return r, nil
}

// Shift returns one shift's report (the till's own, or pos.view_shift_reports).
func (s *Service) Shift(ctx context.Context, id uuid.UUID) (ShiftReport, error) {
	var out ShiftReport
	d, onDevice := DeviceFrom(ctx)
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.report(ctx, tx, id)
		if err != nil {
			return err
		}
		if onDevice && out.DeviceID == d.ID && out.ClosedAt == nil {
			return authz.Require(ctx, authz.PosAccess)
		}
		return authz.Require(ctx, authz.PosViewShiftReports)
	})
	return out, err
}

// Shifts lists shifts, newest first (pos.view_shift_reports).
func (s *Service) Shifts(ctx context.Context, locationID *uuid.UUID, limit int) ([]ShiftReport, error) {
	if err := authz.Require(ctx, authz.PosViewShiftReports); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var out []ShiftReport
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM pos_shifts WHERE ($1::uuid IS NULL OR location_id = $1) ORDER BY opened_at DESC LIMIT $2`, locationID, limit)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range list {
			r, err := s.report(ctx, tx, id)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return nil
	})
	if out == nil {
		out = []ShiftReport{}
	}
	return out, err
}

// ---------- receipt templates ----------

type ReceiptTemplate struct {
	LocationID  uuid.UUID  `json:"location_id"`
	HeaderText  string     `json:"header_text"`
	FooterText  string     `json:"footer_text"`
	LogoAssetID *uuid.UUID `json:"logo_asset_id"`
	ShowQR      bool       `json:"show_qr"`
}

func templateIn(ctx context.Context, tx db.TenantTx, locationID uuid.UUID) (ReceiptTemplate, error) {
	t := ReceiptTemplate{LocationID: locationID, ShowQR: true}
	err := tx.QueryRow(ctx, `SELECT header_text, footer_text, logo_asset_id, show_qr FROM pos_receipt_templates WHERE location_id = $1`, locationID).
		Scan(&t.HeaderText, &t.FooterText, &t.LogoAssetID, &t.ShowQR)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, nil
	}
	return t, err
}

// ReceiptTemplateFor is a location's receipt (admin).
func (s *Service) ReceiptTemplateFor(ctx context.Context, locationID uuid.UUID) (ReceiptTemplate, error) {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return ReceiptTemplate{}, err
	}
	var out ReceiptTemplate
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = templateIn(ctx, tx, locationID)
		return err
	})
	return out, err
}

// SaveReceiptTemplate sets a location's receipt header, footer and logo.
func (s *Service) SaveReceiptTemplate(ctx context.Context, in ReceiptTemplate) (ReceiptTemplate, error) {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return ReceiptTemplate{}, err
	}
	in.HeaderText, in.FooterText = strings.TrimSpace(in.HeaderText), strings.TrimSpace(in.FooterText)
	if len(in.HeaderText) > 500 || len(in.FooterText) > 500 {
		return ReceiptTemplate{}, fieldErr("footer_text", "too_long", "Keep the header and footer under 500 characters.")
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO pos_receipt_templates (store_id, location_id, header_text, footer_text, logo_asset_id, show_qr)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (store_id, location_id) DO UPDATE SET header_text = $3, footer_text = $4, logo_asset_id = $5,
			show_qr = $6, updated_at = now()`, tx.StoreID(), in.LocationID, in.HeaderText, in.FooterText, in.LogoAssetID, in.ShowQR); err != nil {
			return fieldErr("location_id", "invalid", "Choose a location.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.receipt_template_saved", ResourceType: "location", ResourceID: in.LocationID.String()})
	})
	return in, err
}

// thumbnail: a small rendition for the till's product tiles.
func thumbnail(original string, a media.Asset) string {
	best, bestW := "", 0
	for _, v := range a.Variants {
		if v.Format == "webp" && v.Width >= 200 && (bestW == 0 || v.Width < bestW) {
			best, bestW = v.URL, v.Width
		}
	}
	if best == "" {
		return original
	}
	return best
}

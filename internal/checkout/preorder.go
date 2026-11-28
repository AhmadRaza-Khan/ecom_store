package checkout

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Pre-orders (specs-v2/52): a sold-out variant on pre-order sells on its
// selling plan. The "preorders" stage (after "lines") marks those lines;
// the "deposits" stage (after "totals") splits each into what's paid now
// and the balance asked for later. Complete holds the pre-order quantity
// (not stock: there is none yet) under the variant's row lock, so the
// maximum holds under concurrency.

// PreOrderLine is a line sold on a pre-order plan.
type PreOrderLine struct {
	PlanID           uuid.UUID  `json:"plan_id"`
	PlanName         string     `json:"plan_name"`
	ExpectedShipDate string     `json:"expected_ship_date,omitempty"` // YYYY-MM-DD
	DepositType      string     `json:"deposit_type"`                 // full | percentage | fixed | later
	DepositValue     int64      `json:"deposit_value"`
	BalanceDue       string     `json:"balance_due"` // fulfillment | date
	BalanceDueAt     *time.Time `json:"balance_due_at,omitempty"`
	Deposit          int64      `json:"deposit"` // paid now
	Balance          int64      `json:"balance"` // asked for later
}

// PreorderRules: the store sells pre-orders, and whether they check out on
// their own (store feature "preorders").
type PreorderRules func(ctx context.Context, tx db.TenantTx) (on, separate bool)

// SetPreorderRules wires the store feature.
func (s *Service) SetPreorderRules(fn PreorderRules) { s.preorders = fn }

func (s *Service) stagePreorders(ctx context.Context, r *PricingRun) error {
	out := &r.Out
	var ids []uuid.UUID
	for _, l := range out.Lines {
		if a, ok := r.stock[l.VariantID]; ok && a.PreOrder {
			ids = append(ids, l.VariantID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	on, separate := true, false
	if s.preorders != nil {
		on, separate = s.preorders(ctx, r.Tx)
	}
	rows, err := r.Tx.Query(ctx, `SELECT s.variant_id, p.id, p.name, coalesce(to_char(s.expected_ship_date, 'YYYY-MM-DD'), ''), p.deposit_type, p.deposit_value,
		p.balance_due, p.balance_due_at FROM preorder_settings s JOIN selling_plans p ON p.store_id = s.store_id AND p.id = s.plan_id
		WHERE s.variant_id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	plans := map[uuid.UUID]PreOrderLine{}
	for rows.Next() {
		var v uuid.UUID
		var p PreOrderLine
		if err := rows.Scan(&v, &p.PlanID, &p.PlanName, &p.ExpectedShipDate, &p.DepositType, &p.DepositValue, &p.BalanceDue, &p.BalanceDueAt); err != nil {
			rows.Close()
			return err
		}
		plans[v] = p
	}
	rows.Close()
	mixed := len(plans) > 0 && len(plans) < len(out.Lines)
	for i := range out.Lines {
		l := &out.Lines[i]
		p, ok := plans[l.VariantID]
		if !ok {
			continue
		}
		if !on {
			out.Problems = append(out.Problems, Problem{Code: "unavailable", VariantID: l.VariantID, Key: l.Key, Title: l.ProductTitle})
			continue
		}
		if separate && mixed {
			out.Problems = append(out.Problems, Problem{Code: "preorder_separate", VariantID: l.VariantID, Key: l.Key, Title: l.ProductTitle})
		}
		if len(l.Components) > 0 {
			continue // a bundle isn't pre-ordered
		}
		pp := p
		l.PreOrder = &pp
	}
	return nil
}

// stageDeposits: what's paid now for each pre-order line, and the balance.
func (s *Service) stageDeposits(_ context.Context, r *PricingRun) error {
	out := &r.Out
	out.BalanceLater = 0
	for i := range out.Lines {
		l := &out.Lines[i]
		if l.PreOrder == nil {
			continue
		}
		total := l.FinalLinePrice
		if !out.PricesIncludeTax {
			total += l.Tax
		}
		var deposit int64
		switch l.PreOrder.DepositType {
		case "percentage":
			deposit = total * min(l.PreOrder.DepositValue, 100) / 100
		case "fixed":
			deposit = min(l.PreOrder.DepositValue*l.Quantity, total)
		case "later":
			deposit = 0
		default:
			deposit = total
		}
		l.PreOrder.Deposit, l.PreOrder.Balance = deposit, total-deposit
		out.BalanceLater += total - deposit
	}
	return nil
}

// ErrPreorderSoldOut: the pre-order quantity ran out while paying.
var ErrPreorderSoldOut = errs.Conflict("preorder_sold_out", "The pre-order limit was just reached. Review your order.")

// holdPreorders keeps the checkout's pre-order quantities while it pays.
// The variant's row is locked, so two checkouts can't both take the last
// pre-order units.
func holdPreorders(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID, lines []PricedLine, until time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM preorder_holds WHERE checkout_id = $1`, checkoutID); err != nil {
		return err
	}
	want := map[uuid.UUID]int64{}
	for _, l := range lines {
		if l.PreOrder != nil {
			want[l.VariantID] += l.Quantity
		}
	}
	for v, q := range want {
		var max *int
		var sold int
		if err := tx.QueryRow(ctx, `SELECT max_qty, sold_qty FROM preorder_settings WHERE variant_id = $1 FOR UPDATE`, v).Scan(&max, &sold); err != nil {
			return err
		}
		if max != nil {
			var held int
			if err := tx.QueryRow(ctx, `SELECT coalesce(sum(quantity), 0) FROM preorder_holds WHERE variant_id = $1 AND expires_at > now()`, v).Scan(&held); err != nil {
				return err
			}
			if int64(*max-sold-held) < q {
				return ErrPreorderSoldOut
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO preorder_holds (store_id, checkout_id, variant_id, quantity, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			tx.StoreID(), checkoutID, v, q, until); err != nil {
			return err
		}
	}
	return nil
}

// sellPreorders turns the checkout's holds into sold pre-order quantity.
func sellPreorders(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID) error {
	_, err := tx.Exec(ctx, `WITH h AS (DELETE FROM preorder_holds WHERE checkout_id = $1 RETURNING variant_id, quantity)
		UPDATE preorder_settings s SET sold_qty = s.sold_qty + h.quantity, updated_at = now() FROM h WHERE s.variant_id = h.variant_id`, checkoutID)
	return err
}

// releasePreorders lets go of a checkout's holds (its payment failed).
func releasePreorders(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM preorder_holds WHERE checkout_id = $1`, checkoutID)
	return err
}

var _ = errors.New

package orders

import (
	"context"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// OrderCreateInput creates an order in one call: orders from another sales
// channel, a marketplace or an import. It takes what a draft order takes
// (lines from the catalog or custom, customer, addresses, discount,
// shipping) and places it at once, priced and taxed as a draft would be.
type OrderCreateInput struct {
	DraftInput
	// FinancialStatus: pending (the default: the buyer still pays) or paid
	// (the payment is recorded with the order).
	FinancialStatus string `json:"financial_status"`
	// SendReceipt emails the buyer the order confirmation. Off by default,
	// so importing past orders doesn't write to their customers.
	SendReceipt bool `json:"send_receipt"`
}

// CreateOrder places an order directly (source "api"). Stock is committed
// like any order; the buyer is matched to a customer or one is created.
func (s *Service) CreateOrder(ctx context.Context, in OrderCreateInput) (Order, error) {
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return Order{}, err
	}
	pending := true
	switch in.FinancialStatus {
	case "", "pending":
	case "paid":
		pending = false
	default:
		return Order{}, fieldErr("financial_status", "invalid", "Use pending or paid.")
	}
	var orderID uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.normalizeDraft(ctx, tx, &in.DraftInput); err != nil {
			return err
		}
		var err error
		orderID, err = s.place(ctx, tx, placement{in: in.DraftInput, currency: current(ctx).Currency, customerID: in.CustomerID,
			source: "api", method: "manual", provider: "manual", pending: pending, noReceipt: !in.SendReceipt,
			idempotency: "api:" + ids.New().String()})
		return err
	})
	if err != nil {
		return Order{}, err
	}
	return s.Get(ctx, orderID)
}

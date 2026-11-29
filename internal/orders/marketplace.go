package orders

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Marketplace orders (specs-v2/62): an order placed on a marketplace
// (Amazon, noon) comes in as a store order, priced as the marketplace sold
// it, paid (the marketplace collected the money), without emailing the
// buyer (the marketplace does), and committing stock from the same pool as
// the storefront.

// MarketplaceLine is one item: a listed variant, or (when the SKU isn't
// ours any more) a custom line with the marketplace's title.
type MarketplaceLine struct {
	VariantID *uuid.UUID
	Title     string
	SKU       string
	Quantity  int64
	UnitPrice int64 // store currency, minor units
}

type MarketplaceOrderInput struct {
	Source       string // marketplace_amazon, marketplace_noon
	ChannelName  string // "Amazon" (timeline)
	ExternalID   string // the marketplace's order id
	Lines        []MarketplaceLine
	Shipping     int64
	Discount     int64
	Email, Phone string
	Address      *address.Address
	// FulfilledByMarketplace: shipped from the marketplace's warehouse
	// (FBA/FBN): no stock is taken here and the order is fulfilled.
	FulfilledByMarketplace bool
	PlacedAt               time.Time
}

// CreateMarketplaceOrder places the order in tx. The idempotency key is the
// marketplace's order id: importing it again never makes a second order.
func (s *Service) CreateMarketplaceOrder(ctx context.Context, tx db.TenantTx, in MarketplaceOrderInput) (uuid.UUID, error) {
	if len(in.Lines) == 0 {
		return uuid.Nil, errors.New("orders: marketplace order without lines")
	}
	currency := current(ctx).Currency
	d := DraftInput{Email: strings.TrimSpace(in.Email), Phone: strings.TrimSpace(in.Phone), ShippingAddress: in.Address,
		Tags: []string{strings.ToLower(in.ChannelName)}, Note: in.ChannelName + " order " + in.ExternalID}
	for _, l := range in.Lines {
		price := l.UnitPrice
		if l.VariantID != nil {
			d.Lines = append(d.Lines, DraftLineInput{VariantID: l.VariantID, Quantity: l.Quantity, UnitPrice: &price})
			continue
		}
		d.Lines = append(d.Lines, DraftLineInput{Quantity: l.Quantity, Custom: &CustomItem{Title: firstNonEmpty(l.Title, l.SKU, "Item"),
			Price: decimal(price, currency), Taxable: true, RequiresShipping: true}})
	}
	if in.Shipping > 0 {
		d.Shipping = &ShippingInput{Title: in.ChannelName + " shipping", Price: decimal(in.Shipping, currency)}
	}
	if in.Discount > 0 {
		d.Discount = &DiscountInput{Type: "fixed_amount", Value: decimal(in.Discount, currency), Title: in.ChannelName + " promotion"}
	}
	short := false
	id, err := s.place(ctx, tx, placement{in: d, currency: currency, source: in.Source, method: "marketplace", provider: in.Source,
		noReceipt: true, idempotency: in.Source + ":" + in.ExternalID, paidEvent: "Paid on " + in.ChannelName + ".",
		noStock: in.FulfilledByMarketplace, shortOK: true, shortNote: &short})
	if err != nil {
		return uuid.Nil, err
	}
	if !in.PlacedAt.IsZero() {
		if _, err := tx.Exec(ctx, `UPDATE orders SET processed_at = $2 WHERE id = $1`, id, in.PlacedAt); err != nil {
			return uuid.Nil, err
		}
	}
	if short {
		if err := event(ctx, tx, id, "note", "Some items were out of stock here when this "+in.ChannelName+
			" order came in, so no stock was taken for them. Check your stock levels.", nil); err != nil {
			return uuid.Nil, err
		}
	}
	if in.FulfilledByMarketplace {
		if _, err := tx.Exec(ctx, `UPDATE order_lines SET fulfilled_quantity = quantity WHERE order_id = $1 AND requires_shipping`, id); err != nil {
			return uuid.Nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = 'closed' WHERE order_id = $1`, id); err != nil {
			return uuid.Nil, err
		}
		if err := event(ctx, tx, id, "fulfilled", "Fulfilled by "+in.ChannelName+" from its own warehouse.", nil); err != nil {
			return uuid.Nil, err
		}
		if err := refreshStatuses(ctx, tx, id); err != nil {
			return uuid.Nil, err
		}
	}
	return id, nil
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// CancelMarketplaceOrder cancels an unfulfilled order the marketplace
// cancelled: its stock goes back; the money was never ours to refund.
func (s *Service) CancelMarketplaceOrder(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, channel string) error {
	ctx = authz.WithEffective(ctx, authz.Effective{StoreID: tx.StoreID(), Kind: "system", ActorName: channel})
	o, err := s.load(ctx, tx, orderID, true)
	if err != nil {
		return err
	}
	if o.State == "cancelled" {
		return nil
	}
	return s.cancelOrder(ctx, tx, &o, CancelInput{Reason: "customer", Restock: true, StaffNote: "Cancelled on " + channel + "."})
}

// OrderChannel is the marketplace an order came from (nil: the store's own).
type OrderChannel struct {
	Channel         string `json:"channel"`        // amazon | noon
	MarketplaceID   string `json:"marketplace_id"` // A2VIGQ35RCS4UG…
	ExternalOrderID string `json:"external_order_id"`
	FulfilledBy     string `json:"fulfilled_by"` // merchant | marketplace
	Status          string `json:"status"`
}

func loadChannel(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) (*OrderChannel, error) {
	var c OrderChannel
	err := tx.QueryRow(ctx, `SELECT cc.channel, co.marketplace_id, co.external_order_id, co.fulfilled_by, co.status FROM channel_orders co
		JOIN channel_connections cc ON cc.store_id = co.store_id AND cc.id = co.connection_id WHERE co.order_id = $1`, orderID).
		Scan(&c.Channel, &c.MarketplaceID, &c.ExternalOrderID, &c.FulfilledBy, &c.Status)
	if noRows(err) {
		return nil, nil
	}
	return &c, err
}

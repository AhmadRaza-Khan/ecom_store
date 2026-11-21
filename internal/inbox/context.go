package inbox

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// ContextView is the sidebar beside a conversation: who the customer is,
// their recent orders and any checkout they left. Order details need
// orders.view; contact details need customers.view.
type ContextView struct {
	Customer *CustomerInfo `json:"customer"`
	Orders   []OrderInfo   `json:"orders"`
	Checkout *CheckoutInfo `json:"checkout"`
}

type CustomerInfo struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Email       string    `json:"email"`
	Phone       string    `json:"phone"`
	OrdersCount int       `json:"orders_count"`
	TotalSpent  string    `json:"total_spent"`
	Currency    string    `json:"currency"`
	Tags        []string  `json:"tags"`
	Note        string    `json:"note"`
}

type OrderInfo struct {
	ID                uuid.UUID `json:"id"`
	Name              string    `json:"name"`
	CreatedAt         time.Time `json:"created_at"`
	Total             string    `json:"total"`
	Currency          string    `json:"currency"`
	FinancialStatus   string    `json:"financial_status"`
	FulfillmentStatus string    `json:"fulfillment_status"`
	Cancelled         bool      `json:"cancelled"`
	Items             int       `json:"items"`
	FromChat          bool      `json:"from_chat"` // attributed to this conversation
}

type CheckoutInfo struct {
	ID          uuid.UUID `json:"id"`
	Total       string    `json:"total"`
	Currency    string    `json:"currency"`
	Items       int       `json:"items"`
	AbandonedAt time.Time `json:"abandoned_at"`
}

// Context returns the conversation's sidebar.
func (s *Service) Context(ctx context.Context, id uuid.UUID) (ContextView, error) {
	if err := authz.Require(ctx, authz.InboxView); err != nil {
		return ContextView{}, err
	}
	seeCustomer := authz.Require(ctx, authz.CustomersView) == nil
	seeOrders := authz.Require(ctx, authz.OrdersView) == nil
	out := ContextView{Orders: []OrderInfo{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := s.getConv(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if seeCustomer && c.CustomerID != nil {
			var ci CustomerInfo
			var spent int64
			err := tx.QueryRow(ctx, `SELECT id, trim(first_name || ' ' || last_name), coalesce(email::text, ''), coalesce(phone, ''),
				orders_count, total_spent, $2::text, note,
				coalesce((SELECT array_agg(tag ORDER BY tag) FROM customer_tags t WHERE t.customer_id = customers.id), '{}')
				FROM customers WHERE id = $1`, *c.CustomerID, current(ctx).Currency).
				Scan(&ci.ID, &ci.Name, &ci.Email, &ci.Phone, &ci.OrdersCount, &spent, &ci.Currency, &ci.Note, &ci.Tags)
			ci.TotalSpent = decimal(spent, ci.Currency)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				out.Customer = &ci
			}
		}
		if !seeOrders {
			return nil
		}
		// Orders by the linked customer, or placed with this phone number.
		rows, err := tx.Query(ctx, `SELECT o.id, o.name, o.created_at, o.total, o.currency, o.financial_status::text, o.fulfillment_status::text,
			o.cancelled_at IS NOT NULL, coalesce((SELECT sum(quantity) FROM order_lines l WHERE l.order_id = o.id), 0), o.conversation_id IS NOT DISTINCT FROM $3
			FROM orders o WHERE (o.customer_id = $1 OR o.phone = $2 OR o.conversation_id = $3) ORDER BY o.created_at DESC LIMIT 5`, c.CustomerID, c.ContactPhone, c.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var o OrderInfo
			var total int64
			if err := rows.Scan(&o.ID, &o.Name, &o.CreatedAt, &total, &o.Currency, &o.FinancialStatus, &o.FulfillmentStatus, &o.Cancelled, &o.Items, &o.FromChat); err != nil {
				rows.Close()
				return err
			}
			o.Total = decimal(total, o.Currency)
			out.Orders = append(out.Orders, o)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		var co CheckoutInfo
		var coTotal int64
		err = tx.QueryRow(ctx, `SELECT k.id, k.total, k.currency, k.abandoned_at,
			coalesce((SELECT sum((li->>'quantity')::int) FROM jsonb_array_elements(k.line_items) li), 0)
			FROM checkouts k WHERE k.status = 'open' AND k.abandoned_at IS NOT NULL AND (k.customer_id = $1 OR k.phone = $2)
			ORDER BY k.abandoned_at DESC LIMIT 1`, c.CustomerID, c.ContactPhone).Scan(&co.ID, &coTotal, &co.Currency, &co.AbandonedAt, &co.Items)
		if err == nil {
			co.Total = decimal(coTotal, co.Currency)
			out.Checkout = &co
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return out, err
}

// decimal is an amount in minor units as the admin API shows money ("12.50").
func decimal(minor int64, currency string) string {
	return money.Money{Amount: minor, Currency: money.Currency(currency)}.Decimal()
}

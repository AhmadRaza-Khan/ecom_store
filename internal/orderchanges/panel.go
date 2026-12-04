package orderchanges

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// The "Change or cancel" card on the order page (account.OrderPanel).

type option struct {
	VariantID uuid.UUID
	Title     string
	Available bool
	Current   bool
}

type editLine struct {
	ID       uuid.UUID
	Title    string
	Variant  string
	Image    string
	Quantity int64
	Max      int64 // highest quantity the buyer may pick
	Options  []option
}

type panelData struct {
	Token        string
	Changes      orders.CustomerChanges
	Verified     bool
	CodeSent     bool
	SentTo       string
	CancelUntil  string
	EditUntil    string
	Reasons      []string
	Lines        []editLine
	Can          map[string]bool
	Address      address.Address
	Email, Phone string
	Payment      string // paid | failed | pending: back from paying for an edit
	Paid         bool   // the order has money to refund if cancelled
	OnlinePaid   bool   // card or pay later: the refund goes back there
}

// maxRaise: how many more of an item a buyer may add when stock isn't tracked.
const maxRaise = 20

func (s *Service) panel(ctx context.Context, tx db.TenantTx, _ features.Set, o orders.Order, v *account.Viewer) *account.Panel {
	c, err := s.orders.CustomerChangesFor(ctx, tx, o)
	if err != nil {
		s.log.WarnContext(ctx, "order changes panel", "order_id", o.ID, "error", err)
		return nil
	}
	d := panelData{Token: o.Token, Changes: c, Reasons: orders.CustomerCancelReasons, Email: o.Email, Phone: o.Phone,
		Can: map[string]bool{}, Paid: o.TotalReceived != "" && o.TotalReceived != "0" && o.TotalReceived != o.TotalRefunded}
	d.OnlinePaid = d.Paid && slices.Contains([]string{"skipcash", "qnb", "sadad", "myfatoorah", "tap", "tabby", "tamara", "paylater"}, o.PaymentMethod)
	if v.Request != nil {
		switch p := v.Request.URL.Query().Get("payment"); p {
		case "paid", "failed", "pending":
			d.Payment = p
		}
	}
	if c.Closed != "" {
		if d.Payment == "" || c.Closed == "off" {
			return nil
		}
		return &account.Panel{Key: "order_changes", Title: t(v.Lang, "changes.title"), Body: renderHTML("panel.html", view{Lang: v.Lang, Data: d}), Order: 5}
	}
	d.Verified = v.CustomerID != nil || (v.Request != nil && s.granted(ctx, tx, v.Request, o.ID))
	if !d.Verified {
		var sent bool
		_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_action_challenges WHERE order_id = $1 AND consumed_at IS NULL AND expires_at > now())`,
			o.ID).Scan(&sent)
		d.CodeSent, d.SentTo = sent, mask(o.Email, o.Phone)
	}
	loc := storeLocation(ctx)
	if c.CancelUntil != nil {
		d.CancelUntil = when(*c.CancelUntil, loc)
	}
	if c.EditUntil != nil {
		d.EditUntil = when(*c.EditUntil, loc)
	}
	for _, e := range c.Edits {
		d.Can[e] = true
	}
	_ = json.Unmarshal(o.ShippingAddress, &d.Address)
	if d.Can["quantity"] || d.Can["remove"] || d.Can["variant"] {
		d.Lines = s.editableLines(ctx, tx, o, d.Can)
	}
	return &account.Panel{Key: "order_changes", Title: t(v.Lang, "changes.title"), Body: renderHTML("panel.html", view{Lang: v.Lang, Data: d}), Order: 5}
}

// editableLines: the order's items with their other options and how far
// each quantity can go up (stock left, or maxRaise when not tracked).
func (s *Service) editableLines(ctx context.Context, tx db.TenantTx, o orders.Order, can map[string]bool) []editLine {
	var out []editLine
	for _, l := range o.Lines {
		if l.GiftCard || l.VariantID == nil || l.ProductID == nil || l.Quantity <= 0 {
			continue
		}
		el := editLine{ID: l.ID, Title: l.Title, Variant: l.VariantTitle, Image: l.Image, Quantity: l.Quantity, Max: l.Quantity}
		rows, err := tx.Query(ctx, `SELECT v.id, v.title, v.inventory_policy::text,
			coalesce(i.tracked, false), coalesce((SELECT sum(available) FROM inventory_levels lv WHERE lv.inventory_item_id = i.id), 0)
			FROM variants v LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.variant_id = v.id
			WHERE v.product_id = $1 ORDER BY v.position`, *l.ProductID)
		if err != nil {
			continue
		}
		type vrow struct {
			id      uuid.UUID
			title   string
			policy  string
			tracked bool
			avail   int64
		}
		vs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (vrow, error) {
			var x vrow
			err := r.Scan(&x.id, &x.title, &x.policy, &x.tracked, &x.avail)
			return x, err
		})
		if err != nil {
			continue
		}
		for _, x := range vs {
			cur := x.id == *l.VariantID
			free := !x.tracked || x.policy == "continue"
			if cur && can["quantity"] {
				if free {
					el.Max = l.Quantity + maxRaise
				} else {
					el.Max = l.Quantity + max(x.avail, 0)
				}
			}
			if can["variant"] && len(vs) > 1 {
				title := x.title
				if title == "Default Title" {
					title = l.Title
				}
				el.Options = append(el.Options, option{VariantID: x.id, Title: title, Current: cur, Available: cur || free || x.avail >= l.Quantity})
			}
		}
		out = append(out, el)
	}
	return out
}

func storeLocation(ctx context.Context) *time.Location {
	if loc, err := time.LoadLocation(current(ctx).Timezone); err == nil {
		return loc
	}
	return time.UTC
}

// when formats a deadline: the time today, or the date and time.
func when(t time.Time, loc *time.Location) string {
	t = t.In(loc)
	now := time.Now().In(loc)
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("2006-01-02 15:04")
}

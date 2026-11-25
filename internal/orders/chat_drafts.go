package orders

// Carts sent in a WhatsApp chat become draft orders (specs-v2/58 e, specs
// 13 §4). The buyer picked items from the store's catalog in WhatsApp; the
// draft takes the store's own prices, the customer found by phone (and
// their default address), and is tagged "whatsapp" for staff to review, or
// gets its payment link at once when the store chose that.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// ChatCart is a cart a buyer sent in a chat.
type ChatCart struct {
	Phone   string // E.164
	Name    string // their WhatsApp profile name
	Note    string // their message with the cart
	Channel string // "whatsapp"
	// MessageID is the chat message (WhatsApp's wamid): the same message
	// again returns its draft, Duplicate set.
	MessageID string
	Items     []ChatCartItem
	// Link: make the payment link now (it's sent back in the chat).
	Link bool
}

type ChatCartItem struct {
	VariantID uuid.UUID
	Quantity  int64
}

// ChatDraft is the draft a chat cart became.
type ChatDraft struct {
	ID        uuid.UUID
	Name      string // #D12
	Total     string // "QAR 115.00"
	Link      string // the payment link, when made
	Skipped   int    // items no longer for sale
	Customer  *uuid.UUID
	Duplicate bool // made before from this message
}

// DraftFromChatIn makes a draft order from a chat cart (inside the
// webhook's transaction; the store context is set). Nothing for sale in
// it: ID is uuid.Nil.
func (s *Service) DraftFromChatIn(ctx context.Context, tx db.TenantTx, c ChatCart) (ChatDraft, error) {
	var out ChatDraft
	if c.MessageID != "" {
		var number int64
		err := tx.QueryRow(ctx, `SELECT id, number FROM draft_orders WHERE source_message_id = $1`, c.MessageID).Scan(&out.ID, &number)
		if err == nil {
			out.Name, out.Duplicate = fmt.Sprintf("#D%d", number), true
			return out, nil
		}
		if !noRows(err) {
			return out, err
		}
	}
	want := make([]uuid.UUID, 0, len(c.Items))
	for _, it := range c.Items {
		want = append(want, it.VariantID)
	}
	rows, err := tx.Query(ctx, `SELECT v.id FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1) AND p.deleted_at IS NULL AND p.status = 'active' AND NOT p.gift_card`, want)
	if err != nil {
		return out, err
	}
	ok, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return out, err
	}
	sale := map[uuid.UUID]bool{}
	for _, id := range ok {
		sale[id] = true
	}
	in := DraftInput{Phone: c.Phone, Tags: []string{cmpStr(c.Channel, "whatsapp")}}
	qty := map[uuid.UUID]int{}
	for _, it := range c.Items {
		if !sale[it.VariantID] || it.Quantity <= 0 {
			out.Skipped++
			continue
		}
		if i, seen := qty[it.VariantID]; seen { // the same item twice: one line
			in.Lines[i].Quantity = min(in.Lines[i].Quantity+it.Quantity, 999)
			continue
		}
		id := it.VariantID
		qty[id] = len(in.Lines)
		in.Lines = append(in.Lines, DraftLineInput{VariantID: &id, Quantity: min(it.Quantity, 999)})
	}
	if len(in.Lines) == 0 {
		return out, nil
	}
	note := "Sent on WhatsApp"
	if c.Name != "" {
		note += " by " + c.Name
	}
	note += "."
	if t := strings.TrimSpace(c.Note); t != "" {
		note += "\n" + t
	}
	if out.Skipped > 0 {
		note += fmt.Sprintf("\n%d item(s) in the cart are no longer for sale and were left out.", out.Skipped)
	}
	in.Note = note
	var cid uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM customers WHERE phone = $1 AND deleted_at IS NULL`, c.Phone).Scan(&cid); err == nil {
		in.CustomerID, out.Customer = &cid, &cid
		var a address.Address
		err := tx.QueryRow(ctx, `SELECT first_name, last_name, company, address1, address2, city, province_code, zip, country_code, phone
			FROM customer_addresses WHERE customer_id = $1 AND is_default`, cid).
			Scan(&a.FirstName, &a.LastName, &a.Company, &a.Address1, &a.Address2, &a.City, &a.ProvinceCode, &a.Zip, &a.CountryCode, &a.Phone)
		if err == nil {
			in.ShippingAddress = &a
		} else if !noRows(err) {
			return out, err
		}
	} else if !noRows(err) {
		return out, err
	}
	if in.ShippingAddress == nil && c.Name != "" {
		first, last, _ := strings.Cut(strings.TrimSpace(c.Name), " ")
		in.BillingAddress = &address.Address{FirstName: first, LastName: strings.TrimSpace(last), CountryCode: current(ctx).Country, Phone: c.Phone}
	}
	if err := s.normalizeDraft(ctx, tx, &in); err != nil {
		in.ShippingAddress, in.BillingAddress = nil, nil // an incomplete saved address: staff add it
		if err := s.normalizeDraft(ctx, tx, &in); err != nil {
			return out, err
		}
	}
	cur := current(ctx).Currency
	p, err := s.priceDraft(ctx, tx, cur, in)
	if err != nil {
		return out, err
	}
	did, err := insertDraft(ctx, tx, cur, in)
	if err != nil {
		return out, err
	}
	if c.MessageID != "" {
		if _, err := tx.Exec(ctx, `UPDATE draft_orders SET source_message_id = $2 WHERE id = $1`, did, c.MessageID); err != nil {
			return out, err
		}
	}
	actx := audit.WithActor(ctx, audit.Actor{Type: "system", Name: "WhatsApp"})
	if err := audit.Write(actx, tx, audit.Entry{Action: "draft_order.created", ResourceType: "draft_order", ResourceID: did.String(),
		Metadata: map[string]any{"source": in.Tags[0], "items": len(in.Lines)}}); err != nil {
		return out, err
	}
	d, err := loadDraft(ctx, tx, did, true)
	if err != nil {
		return out, err
	}
	out.ID, out.Name, out.Total = did, fmt.Sprintf("#D%d", d.number), display(p.total, cur)
	if c.Link && p.total > 0 {
		tok, err := s.paymentLink(ctx, tx, d)
		if err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, `UPDATE draft_orders SET status = 'invoice_sent', invoice_sent_at = $2 WHERE id = $1`, did, time.Now()); err != nil {
			return out, err
		}
		out.Link = s.invoiceURL(ctx, tok)
	}
	return out, nil
}

func cmpStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

const (
	MaxLines    = 500
	MaxQuantity = 9999
	cartTTL     = 14 * 24 * time.Hour
)

type Cart struct {
	ID            uuid.UUID
	Token         string
	CustomerID    *uuid.UUID
	Currency      string
	Locale        string
	Note          string
	Attributes    map[string]string
	DiscountCodes []string
	Lines         []CartLine
	UpdatedAt     time.Time
}

type CartLine struct {
	ID         uuid.UUID
	Key        string
	VariantID  uuid.UUID
	Quantity   int64
	Properties map[string]string
}

// CartError is Shopify's AJAX error shape: {"status", "message", "description"}.
type CartError struct {
	Status      int    `json:"status"`
	Message     string `json:"message"`
	Description string `json:"description"`
}

func (e *CartError) Error() string { return e.Description }

func cartErr(status int, desc string) error {
	return &CartError{Status: status, Message: "Cart Error", Description: desc}
}

// lineKey merges the same variant with the same properties into one line
// (Shopify's "key": variant id, plus a hash of the properties).
func lineKey(variant uuid.UUID, props map[string]string) string {
	if len(props) == 0 {
		return variant.String()
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(k + "\x00" + props[k] + "\x00")
	}
	return variant.String() + ":" + hashString(sb.String())[:16]
}

func cleanProperties(in map[string]string) (map[string]string, error) {
	if len(in) > 20 {
		return nil, cartErr(422, "A line can have at most 20 properties.")
	}
	out := map[string]string{}
	for k, v := range in {
		k = strings.TrimSpace(k)
		if k == "" || v == "" {
			continue // Shopify drops empty properties
		}
		if utf8.RuneCountInString(k) > 255 || utf8.RuneCountInString(v) > 1000 {
			return nil, cartErr(422, "Line properties are too long.")
		}
		out[k] = v
	}
	return out, nil
}

// ---------- storage ----------

func loadCart(ctx context.Context, tx db.TenantTx, token string, forUpdate bool) (*Cart, error) {
	if token == "" {
		return nil, nil
	}
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE"
	}
	var c Cart
	var attrs []byte
	err := tx.QueryRow(ctx, `SELECT id, token, customer_id, currency, locale, note, attributes, discount_codes, updated_at
		FROM carts WHERE token = $1 AND expires_at > now()`+lock, token).
		Scan(&c.ID, &c.Token, &c.CustomerID, &c.Currency, &c.Locale, &c.Note, &attrs, &c.DiscountCodes, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(attrs, &c.Attributes)
	if c.Attributes == nil {
		c.Attributes = map[string]string{}
	}
	if c.Lines, err = loadLines(ctx, tx, c.ID); err != nil {
		return nil, err
	}
	return &c, nil
}

func loadLines(ctx context.Context, tx db.TenantTx, cartID uuid.UUID) ([]CartLine, error) {
	rows, err := tx.Query(ctx, `SELECT id, line_key, variant_id, quantity, properties FROM cart_lines WHERE cart_id = $1 ORDER BY position, added_at, id`, cartID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (CartLine, error) {
		var l CartLine
		var props []byte
		err := r.Scan(&l.ID, &l.Key, &l.VariantID, &l.Quantity, &props)
		_ = json.Unmarshal(props, &l.Properties)
		if l.Properties == nil {
			l.Properties = map[string]string{}
		}
		return l, err
	})
}

func (s *Service) newCart(ctx context.Context, tx db.TenantTx, locale string) (*Cart, error) {
	sc := current(ctx)
	c := &Cart{ID: ids.New(), Token: newToken(), Currency: sc.Currency, Locale: cmpLocale(locale, sc.PrimaryLocale),
		Attributes: map[string]string{}, DiscountCodes: []string{}}
	_, err := tx.Exec(ctx, `INSERT INTO carts (store_id, id, token, currency, locale, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		tx.StoreID(), c.ID, c.Token, c.Currency, c.Locale, time.Now().Add(cartTTL))
	return c, err
}

func cmpLocale(l, def string) string {
	if i18n.Known(l) {
		return l
	}
	if def == "" {
		return "en"
	}
	return def
}

// saveCart writes the cart's fields and lines (the line set is small).
func saveCart(ctx context.Context, tx db.TenantTx, c *Cart) error {
	attrs, _ := json.Marshal(c.Attributes)
	if c.DiscountCodes == nil {
		c.DiscountCodes = []string{}
	}
	if _, err := tx.Exec(ctx, `UPDATE carts SET customer_id = $2, note = $3, attributes = $4, discount_codes = $5, expires_at = $6 WHERE id = $1`,
		c.ID, c.CustomerID, c.Note, attrs, c.DiscountCodes, time.Now().Add(cartTTL)); err != nil {
		return err
	}
	keep := make([]uuid.UUID, 0, len(c.Lines))
	for i, l := range c.Lines {
		props, _ := json.Marshal(l.Properties)
		if l.ID == uuid.Nil {
			c.Lines[i].ID = ids.New()
		}
		if _, err := tx.Exec(ctx, `INSERT INTO cart_lines (store_id, id, cart_id, line_key, variant_id, quantity, properties, position)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (store_id, id) DO UPDATE SET quantity = EXCLUDED.quantity, position = EXCLUDED.position`,
			tx.StoreID(), c.Lines[i].ID, c.ID, l.Key, l.VariantID, l.Quantity, props, i); err != nil {
			return err
		}
		keep = append(keep, c.Lines[i].ID)
	}
	_, err := tx.Exec(ctx, `DELETE FROM cart_lines WHERE cart_id = $1 AND NOT (id = ANY($2::uuid[]))`, c.ID, keep)
	return err
}

// ---------- operations ----------

// CartRequest identifies the cart (cookie) and buyer of a storefront request.
type CartRequest struct {
	Token        string
	Locale       string
	LocaleChosen bool       // from the URL or the language form: follows the shopper as they switch
	CustomerID   *uuid.UUID // signed-in buyer (customer session), if any
}

// withCart runs fn on the request's cart, creating one when create is set.
// A signed-in buyer's carts are merged (Shopify: the anonymous cart joins
// the customer's saved cart on login).
func (s *Service) withCart(ctx context.Context, req CartRequest, create bool, fn func(tx db.TenantTx, c *Cart) error) (*Cart, error) {
	var out *Cart
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCart(ctx, tx, req.Token, true)
		if err != nil {
			return err
		}
		if req.CustomerID != nil {
			if c, err = s.adoptCustomerCart(ctx, tx, c, *req.CustomerID); err != nil {
				return err
			}
		}
		if c == nil {
			if !create {
				return nil
			}
			if c, err = s.newCart(ctx, tx, req.Locale); err != nil {
				return err
			}
			c.CustomerID = req.CustomerID
		}
		if l := cmpLocale(req.Locale, current(ctx).PrimaryLocale); req.LocaleChosen && l != c.Locale {
			if _, err := tx.Exec(ctx, `UPDATE carts SET locale = $2 WHERE id = $1`, c.ID, l); err != nil {
				return err
			}
			c.Locale = l
		}
		if fn != nil {
			if err := fn(tx, c); err != nil {
				return err
			}
		}
		if err := saveCart(ctx, tx, c); err != nil {
			return err
		}
		if fn != nil {
			if err := s.emit(ctx, tx, "cart.updated", "cart", c.ID, 10*time.Second); err != nil {
				return err
			}
		}
		out = c
		return nil
	})
	return out, err
}

// adoptCustomerCart attaches the buyer to the cart; their other saved cart
// (from another device) is merged into it and removed.
func (s *Service) adoptCustomerCart(ctx context.Context, tx db.TenantTx, c *Cart, customerID uuid.UUID) (*Cart, error) {
	var savedToken string
	err := tx.QueryRow(ctx, `SELECT token FROM carts WHERE customer_id = $1 AND expires_at > now() AND ($2::uuid IS NULL OR id <> $2)
		ORDER BY updated_at DESC LIMIT 1`, customerID, idOf(c)).Scan(&savedToken)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	saved, err := loadCart(ctx, tx, savedToken, true)
	if err != nil {
		return nil, err
	}
	switch {
	case c == nil:
		return saved, nil // the buyer's cart from earlier (or nil)
	case saved != nil:
		for _, l := range saved.Lines {
			c.addLine(l.VariantID, l.Quantity, l.Properties)
		}
		for _, code := range saved.DiscountCodes {
			if !slices.ContainsFunc(c.DiscountCodes, func(x string) bool { return strings.EqualFold(x, code) }) {
				c.DiscountCodes = append(c.DiscountCodes, code)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM carts WHERE id = $1`, saved.ID); err != nil {
			return nil, err
		}
	}
	c.CustomerID = &customerID
	return c, nil
}

func idOf(c *Cart) *uuid.UUID {
	if c == nil {
		return nil
	}
	return &c.ID
}

// addLine adds to an existing line with the same key, or appends one.
func (c *Cart) addLine(variant uuid.UUID, qty int64, props map[string]string) *CartLine {
	key := lineKey(variant, props)
	for i := range c.Lines {
		if c.Lines[i].Key == key {
			c.Lines[i].Quantity = min(c.Lines[i].Quantity+qty, MaxQuantity)
			return &c.Lines[i]
		}
	}
	c.Lines = append(c.Lines, CartLine{Key: key, VariantID: variant, Quantity: min(qty, MaxQuantity), Properties: props})
	return &c.Lines[len(c.Lines)-1]
}

type AddItem struct {
	VariantID  uuid.UUID
	Quantity   int64
	Properties map[string]string
}

// AddToCart puts items in the cart (/cart/add.js). An item that can't be sold, or
// not in that quantity, fails the whole request with Shopify's 422.
func (s *Service) AddToCart(ctx context.Context, req CartRequest, items []AddItem) (*Cart, []string, error) {
	if len(items) == 0 {
		return nil, nil, cartErr(422, "Choose a product to add.")
	}
	var keys []string
	c, err := s.withCart(ctx, req, true, func(tx db.TenantTx, c *Cart) error {
		ids := make([]uuid.UUID, len(items))
		for i, it := range items {
			ids[i] = it.VariantID
		}
		variants, err := s.catalog.CartVariants(ctx, tx, ids)
		if err != nil {
			return err
		}
		stock, err := s.inventory.AvailabilityOf(ctx, tx, ids)
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.Quantity < 1 {
				it.Quantity = 1
			}
			v, ok := variants[it.VariantID]
			if !ok || !v.Sellable {
				return cartErr(422, "This product isn't available.")
			}
			props, err := cleanProperties(it.Properties)
			if err != nil {
				return err
			}
			key := lineKey(it.VariantID, props)
			if len(c.Lines) >= MaxLines && !slices.ContainsFunc(c.Lines, func(l CartLine) bool { return l.Key == key }) {
				return cartErr(422, fmt.Sprintf("A cart can have at most %d items.", MaxLines))
			}
			if a, ok := stock[it.VariantID]; ok && a.Limited {
				inCart := int64(0)
				for _, l := range c.Lines {
					if l.VariantID == it.VariantID {
						inCart += l.Quantity
					}
				}
				if inCart+it.Quantity > int64(a.Available) {
					title := lineTitle(v)
					if a.Available <= 0 {
						return cartErr(422, fmt.Sprintf("%s is sold out.", title))
					}
					return cartErr(422, fmt.Sprintf("You can't add more %s to the cart: %d available.", title, a.Available))
				}
			}
			keys = append(keys, c.addLine(it.VariantID, it.Quantity, props).Key)
		}
		return nil
	})
	return c, keys, err
}

type ChangeInput struct {
	ID         string            `json:"id"`   // line key or variant id
	Line       int               `json:"line"` // 1-based, instead of id
	Quantity   *int64            `json:"quantity"`
	Properties map[string]string `json:"properties"`
}

// ChangeCart sets one line's quantity or properties (/cart/change.js); 0 removes it.
func (s *Service) ChangeCart(ctx context.Context, req CartRequest, in ChangeInput) (*Cart, error) {
	return s.withCart(ctx, req, true, func(tx db.TenantTx, c *Cart) error {
		i := -1
		switch {
		case in.Line > 0 && in.Line <= len(c.Lines):
			i = in.Line - 1
		case in.ID != "":
			for j, l := range c.Lines {
				if l.Key == in.ID || l.VariantID.String() == in.ID {
					i = j
					break
				}
			}
		}
		if i < 0 {
			return cartErr(400, "That item isn't in the cart.")
		}
		if in.Properties != nil {
			props, err := cleanProperties(in.Properties)
			if err != nil {
				return err
			}
			line := c.Lines[i]
			c.Lines = slices.Delete(c.Lines, i, i+1)
			added := c.addLine(line.VariantID, line.Quantity, props)
			i = slices.IndexFunc(c.Lines, func(l CartLine) bool { return l.Key == added.Key })
		}
		if in.Quantity != nil {
			c.Lines[i].Quantity = *in.Quantity
		}
		return s.capToStock(ctx, tx, c)
	})
}

type UpdateInput struct {
	Updates    map[string]int64  // key or variant id -> quantity
	Ordered    []int64           // updates as an array: quantities by line position
	Note       *string           `json:"note"`
	Attributes map[string]string `json:"attributes"`
	Discount   *string           `json:"discount"` // comma-separated codes; "" removes all
}

// UpdateCart sets several quantities, the note, attributes and discount codes (/cart/update.js).
func (s *Service) UpdateCart(ctx context.Context, req CartRequest, in UpdateInput) (*Cart, error) {
	return s.withCart(ctx, req, true, func(tx db.TenantTx, c *Cart) error {
		for k, q := range in.Updates {
			for i := range c.Lines {
				if c.Lines[i].Key == k || c.Lines[i].VariantID.String() == k {
					c.Lines[i].Quantity = q
				}
			}
		}
		for i, q := range in.Ordered {
			if i < len(c.Lines) {
				c.Lines[i].Quantity = q
			}
		}
		if in.Note != nil {
			if utf8.RuneCountInString(*in.Note) > 5000 {
				return cartErr(422, "The note is too long.")
			}
			c.Note = *in.Note
		}
		for k, v := range in.Attributes {
			if v == "" {
				delete(c.Attributes, k)
			} else {
				c.Attributes[k] = v
			}
		}
		if len(c.Attributes) > 50 {
			return cartErr(422, "A cart can have at most 50 attributes.")
		}
		if in.Discount != nil {
			c.DiscountCodes = parseCodes(*in.Discount)
		}
		return s.capToStock(ctx, tx, c)
	})
}

func parseCodes(raw string) []string {
	out := []string{}
	for _, c := range strings.Split(raw, ",") {
		c = strings.TrimSpace(c)
		if c != "" && len(c) <= 255 && !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, c) }) && len(out) < 5 {
			out = append(out, c)
		}
	}
	return out
}

// ClearCart empties the cart (/cart/clear.js); note and attributes stay, as in Shopify.
func (s *Service) ClearCart(ctx context.Context, req CartRequest) (*Cart, error) {
	return s.withCart(ctx, req, true, func(_ db.TenantTx, c *Cart) error {
		c.Lines = nil
		return nil
	})
}

// capToStock drops lines at 0 and caps quantities to what's available for
// "don't sell when out of stock" variants (soft check, specs 11 §1).
func (s *Service) capToStock(ctx context.Context, tx db.TenantTx, c *Cart) error {
	kept := c.Lines[:0]
	for _, l := range c.Lines {
		if l.Quantity > 0 {
			l.Quantity = min(l.Quantity, MaxQuantity)
			kept = append(kept, l)
		}
	}
	c.Lines = kept
	if len(c.Lines) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(c.Lines))
	for i, l := range c.Lines {
		ids[i] = l.VariantID
	}
	stock, err := s.inventory.AvailabilityOf(ctx, tx, ids)
	if err != nil {
		return err
	}
	left := map[uuid.UUID]int64{}
	for v, a := range stock {
		if a.Limited {
			left[v] = int64(max(a.Available, 0))
		}
	}
	kept = c.Lines[:0]
	for _, l := range c.Lines {
		if avail, ok := left[l.VariantID]; ok {
			l.Quantity = min(l.Quantity, avail)
			left[l.VariantID] = avail - l.Quantity
		}
		if l.Quantity > 0 {
			kept = append(kept, l)
		}
	}
	c.Lines = kept
	return nil
}

// GetCart returns the request's cart without creating one.
func (s *Service) GetCart(ctx context.Context, req CartRequest) (*Cart, error) {
	return s.withCart(ctx, req, false, nil)
}

// PriceCart prices a cart with the checkout pipeline (no shipping yet;
// taxes estimated for the store's country).
func (s *Service) PriceCart(ctx context.Context, c *Cart) (Breakdown, error) {
	var out Breakdown
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.price(ctx, tx, c.Currency, PriceInput{Lines: cartLines(c), Codes: c.DiscountCodes,
			Customer: discounts.CustomerRef{ID: c.CustomerID}, Country: current(ctx).Country})
		return err
	})
	return out, err
}

func cartLines(c *Cart) []LineInput {
	out := make([]LineInput, len(c.Lines))
	for i, l := range c.Lines {
		out[i] = LineInput{Key: l.Key, VariantID: l.VariantID, Quantity: l.Quantity, Properties: l.Properties}
	}
	return out
}

var _ = errs.Invalid

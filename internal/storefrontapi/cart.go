package storefrontapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

var errNoCart = errs.NotFound("cart_not_found", "This cart doesn't exist or has expired.")

type CartLine struct {
	Key            string            `json:"key"`
	VariantID      uuid.UUID         `json:"variant_id"`
	ProductID      uuid.UUID         `json:"product_id"`
	Handle         string            `json:"handle"`
	ProductTitle   string            `json:"product_title"`
	VariantTitle   string            `json:"variant_title"`
	SKU            string            `json:"sku"`
	Image          string            `json:"image"`
	Quantity       int64             `json:"quantity"`
	Properties     map[string]string `json:"properties"`
	UnitPrice      Money             `json:"unit_price"`
	CompareAtPrice *Money            `json:"compare_at_price"`
	OriginalTotal  Money             `json:"original_total"`
	Discount       Money             `json:"discount"`
	Total          Money             `json:"total"`
	RequiresShip   bool              `json:"requires_shipping"`
}

type CartDiscount struct {
	Title  string `json:"title"`
	Code   string `json:"code"`
	Amount Money  `json:"amount"`
}

type CartProblem struct {
	Code      string    `json:"code"`
	Key       string    `json:"key"`
	VariantID uuid.UUID `json:"variant_id"`
	Title     string    `json:"title"`
	Available int       `json:"available"`
}

type Cart struct {
	Token            string            `json:"token"`
	Currency         string            `json:"currency"`
	Locale           string            `json:"locale"`
	Note             string            `json:"note"`
	Attributes       map[string]string `json:"attributes"`
	DiscountCodes    []string          `json:"discount_codes"`
	RejectedCodes    []string          `json:"rejected_discount_codes"`
	Lines            []CartLine        `json:"lines"`
	Discounts        []CartDiscount    `json:"discounts"`
	ItemCount        int64             `json:"item_count"`
	OriginalSubtotal Money             `json:"original_subtotal"`
	Subtotal         Money             `json:"subtotal"`
	DiscountTotal    Money             `json:"discount_total"`
	EstimatedTax     Money             `json:"estimated_tax"`
	PricesIncludeTax bool              `json:"prices_include_tax"`
	Total            Money             `json:"estimated_total"`
	RequiresShipping bool              `json:"requires_shipping"`
	Problems         []CartProblem     `json:"problems"`
	CheckoutURL      string            `json:"checkout_url"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// request builds the cart request: the token from the path and the buyer
// from X-Sooquna-Customer-Access-Token (Shopify's buyerIdentity).
func (s *Service) request(r *http.Request, token string) (checkout.CartRequest, error) {
	ctx := r.Context()
	req := checkout.CartRequest{Token: token, Locale: s.locale(ctx, r)}
	req.LocaleChosen = req.Locale != ""
	if req.Locale == "" {
		req.Locale = current(ctx).PrimaryLocale
	}
	if ct := strings.TrimSpace(r.Header.Get("X-Sooquna-Customer-Access-Token")); ct != "" {
		sess, err := s.customers.SessionFor(ctx, ct)
		if err != nil {
			return req, errCustomerToken
		}
		req.CustomerID = &sess.CustomerID
	}
	return req, nil
}

func (s *Service) cartView(ctx context.Context, c *checkout.Cart) (Cart, error) {
	b, err := s.checkout.PriceCart(ctx, c)
	if err != nil {
		return Cart{}, err
	}
	m := func(n int64) Money { return Money{Amount: n, Currency: c.Currency} }
	out := Cart{Token: c.Token, Currency: c.Currency, Locale: c.Locale, Note: c.Note, Attributes: c.Attributes, DiscountCodes: c.DiscountCodes,
		RejectedCodes: []string{}, Lines: []CartLine{}, Discounts: []CartDiscount{}, Problems: []CartProblem{},
		ItemCount: b.ItemCount, OriginalSubtotal: m(b.OriginalSubtotal), Subtotal: m(b.Subtotal), DiscountTotal: m(b.DiscountTotal),
		EstimatedTax: m(b.Tax), PricesIncludeTax: b.PricesIncludeTax, Total: m(b.Total), RequiresShipping: b.RequiresShipping,
		CheckoutURL: s.shopURL(ctx) + "/cart/c/" + c.Token, UpdatedAt: c.UpdatedAt}
	if out.Attributes == nil {
		out.Attributes = map[string]string{}
	}
	if out.DiscountCodes == nil {
		out.DiscountCodes = []string{}
	}
	for _, l := range b.Lines {
		line := CartLine{Key: l.Key, VariantID: l.VariantID, ProductID: l.ProductID, Handle: l.Handle, ProductTitle: l.ProductTitle,
			VariantTitle: l.VariantTitle, SKU: l.SKU, Image: l.Image, Quantity: l.Quantity, Properties: l.Properties,
			UnitPrice: m(l.UnitPrice), OriginalTotal: m(l.OriginalLinePrice), Discount: m(l.LineDiscount + l.OrderDiscount),
			Total: m(l.FinalLinePrice - l.OrderDiscount), RequiresShip: l.RequiresShipping}
		if l.CompareAtPrice > l.UnitPrice {
			cp := m(l.CompareAtPrice)
			line.CompareAtPrice = &cp
		}
		if line.Properties == nil {
			line.Properties = map[string]string{}
		}
		out.Lines = append(out.Lines, line)
	}
	for _, d := range b.Discounts {
		out.Discounts = append(out.Discounts, CartDiscount{Title: d.Title, Code: d.Code, Amount: m(d.Amount)})
	}
	for _, rj := range b.Rejected {
		if rj.Code != "" {
			out.RejectedCodes = append(out.RejectedCodes, rj.Code)
		}
	}
	for _, p := range b.Problems {
		out.Problems = append(out.Problems, CartProblem{Code: p.Code, Key: p.Key, VariantID: p.VariantID, Title: p.Title, Available: p.Available})
	}
	return out, nil
}

// replyCart prices and returns the cart; checkout's Shopify-style cart
// errors become problem responses.
func (s *Service) replyCart(w http.ResponseWriter, r *http.Request, status int, c *checkout.Cart, err error) {
	if err == nil && c == nil {
		err = errNoCart
	}
	var view Cart
	if err == nil {
		view, err = s.cartView(r.Context(), c)
	}
	var ce *checkout.CartError
	if errors.As(err, &ce) {
		switch ce.Status {
		case http.StatusNotFound:
			err = errs.NotFound("not_found", ce.Description)
		default:
			err = errs.Invalid("cart_error", ce.Description)
		}
	}
	reply(w, r, status, view, err)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return errs.Invalid("invalid_json", "The request body isn't valid JSON: "+err.Error())
	}
	return nil
}

type lineInput struct {
	VariantID  uuid.UUID         `json:"variant_id"`
	Quantity   int64             `json:"quantity"`
	Properties map[string]string `json:"properties"`
}

type cartInput struct {
	Lines         []lineInput       `json:"lines"`
	Note          *string           `json:"note"`
	Attributes    map[string]string `json:"attributes"`
	DiscountCodes *[]string         `json:"discount_codes"`
}

func addItems(lines []lineInput) ([]checkout.AddItem, error) {
	if len(lines) > 100 {
		return nil, errs.Invalid("too_many_lines", "Add at most 100 lines at a time.")
	}
	out := make([]checkout.AddItem, 0, len(lines))
	for _, l := range lines {
		if l.VariantID == uuid.Nil {
			return nil, errs.Invalid("variant_required", "Each line needs a variant_id.")
		}
		if l.Quantity == 0 {
			l.Quantity = 1
		}
		if l.Quantity < 0 || l.Quantity > checkout.MaxQuantity {
			return nil, errs.Invalid("invalid_quantity", "Quantity must be between 1 and 9999.")
		}
		out = append(out, checkout.AddItem{VariantID: l.VariantID, Quantity: l.Quantity, Properties: l.Properties})
	}
	return out, nil
}

func (in cartInput) update() checkout.UpdateInput {
	u := checkout.UpdateInput{Note: in.Note, Attributes: in.Attributes}
	if in.DiscountCodes != nil {
		codes := strings.Join(*in.DiscountCodes, ",")
		u.Discount = &codes
	}
	return u
}

func (in cartInput) hasUpdate() bool {
	return in.Note != nil || in.Attributes != nil || in.DiscountCodes != nil
}

// POST /carts {lines, note, attributes, discount_codes}
func (s *Service) httpCreateCart(w http.ResponseWriter, r *http.Request) {
	var in cartInput
	if err := decode(r, &in); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	req, err := s.request(r, "")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	ctx := r.Context()
	items, err := addItems(in.Lines)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	var c *checkout.Cart
	if len(items) > 0 {
		c, _, err = s.checkout.AddToCart(ctx, req, items)
	}
	if err == nil && (c == nil || in.hasUpdate()) {
		if c != nil {
			req.Token = c.Token
		}
		c, err = s.checkout.UpdateCart(ctx, req, in.update()) // creates the cart when it's empty
	}
	s.replyCart(w, r, http.StatusCreated, c, err)
}

// existing loads the cart in the path, or fails with 404 (writes never
// create a different cart behind the caller's back).
func (s *Service) existing(r *http.Request) (checkout.CartRequest, error) {
	token := chi.URLParam(r, "token")
	if token == "" || len(token) > 100 {
		return checkout.CartRequest{}, errNoCart
	}
	c, err := s.checkout.GetCart(r.Context(), checkout.CartRequest{Token: token})
	if err != nil {
		return checkout.CartRequest{}, err
	}
	if c == nil || c.Token != token {
		return checkout.CartRequest{}, errNoCart
	}
	return s.request(r, token)
}

func (s *Service) httpCart(w http.ResponseWriter, r *http.Request) {
	req, err := s.existing(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	c, err := s.checkout.GetCart(r.Context(), req)
	s.replyCart(w, r, http.StatusOK, c, err)
}

// PUT /carts/{token} {note, attributes, discount_codes}
func (s *Service) httpUpdateCart(w http.ResponseWriter, r *http.Request) {
	var in cartInput
	if err := decode(r, &in); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	if len(in.Lines) > 0 {
		reply(w, r, 0, nil, errs.Invalid("use_lines_endpoint", "Change lines with /carts/{token}/lines."))
		return
	}
	req, err := s.existing(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	c, err := s.checkout.UpdateCart(r.Context(), req, in.update())
	s.replyCart(w, r, http.StatusOK, c, err)
}

// POST /carts/{token}/lines {lines: [{variant_id, quantity, properties}]}
func (s *Service) httpAddLines(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Lines []lineInput `json:"lines"`
	}
	if err := decode(r, &in); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	items, err := addItems(in.Lines)
	if err == nil && len(items) == 0 {
		err = errs.Invalid("lines_required", "Send at least one line.")
	}
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	req, err := s.existing(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	c, _, err := s.checkout.AddToCart(r.Context(), req, items)
	s.replyCart(w, r, http.StatusOK, c, err)
}

// PUT /carts/{token}/lines {lines: [{key, quantity, properties}]}; quantity 0 removes.
func (s *Service) httpUpdateLines(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Lines []struct {
			Key        string            `json:"key"`
			Quantity   *int64            `json:"quantity"`
			Properties map[string]string `json:"properties"`
		} `json:"lines"`
	}
	if err := decode(r, &in); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	if len(in.Lines) == 0 || len(in.Lines) > 100 {
		reply(w, r, 0, nil, errs.Invalid("lines_required", "Send 1 to 100 lines."))
		return
	}
	req, err := s.existing(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	ctx := r.Context()
	var c *checkout.Cart
	// Quantities only: one atomic update. Property changes re-key a line, so
	// they go one at a time.
	updates := map[string]int64{}
	for _, l := range in.Lines {
		if l.Key == "" {
			reply(w, r, 0, nil, errs.Invalid("key_required", "Each line needs its key."))
			return
		}
		if l.Quantity != nil && (*l.Quantity < 0 || *l.Quantity > checkout.MaxQuantity) {
			reply(w, r, 0, nil, errs.Invalid("invalid_quantity", "Quantity must be between 0 and 9999."))
			return
		}
		if l.Properties != nil {
			if c, err = s.checkout.ChangeCart(ctx, req, checkout.ChangeInput{ID: l.Key, Quantity: l.Quantity, Properties: l.Properties}); err != nil {
				break
			}
			continue
		}
		if l.Quantity != nil {
			updates[l.Key] = *l.Quantity
		}
	}
	if err == nil && len(updates) > 0 {
		c, err = s.checkout.UpdateCart(ctx, req, checkout.UpdateInput{Updates: updates})
	}
	if err == nil && c == nil {
		c, err = s.checkout.GetCart(ctx, req)
	}
	s.replyCart(w, r, http.StatusOK, c, err)
}

func (s *Service) httpRemoveLine(w http.ResponseWriter, r *http.Request) {
	req, err := s.existing(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	zero := int64(0)
	c, err := s.checkout.ChangeCart(r.Context(), req, checkout.ChangeInput{ID: chi.URLParam(r, "key"), Quantity: &zero})
	s.replyCart(w, r, http.StatusOK, c, err)
}

package discounts

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/discounts/discountsdb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/pricing"
)

// CustomerRef identifies the buyer for eligibility and once-per-customer.
type CustomerRef struct {
	ID    *uuid.UUID `json:"id"`
	Email string     `json:"email"`
	Phone string     `json:"phone"`
}

type EvalInput struct {
	Cart     pricing.Cart
	Codes    []string
	Customer CustomerRef
	At       time.Time
	// Extra: candidates from elsewhere (apps' discount functions,
	// specs-v2/43); they compete and combine like stored discounts.
	Extra []pricing.Discount
}

// toPricing turns a stored discount into an engine candidate.
func toPricing(d discountsdb.Discount, code string) (pricing.Discount, error) {
	p := pricing.Discount{ID: d.ID, Title: d.Title, Code: code, Type: string(d.Type), Value: pricing.Value{Type: d.ValueType, Value: d.Value},
		CreatedAt: d.CreatedAt}
	for _, x := range []struct {
		raw []byte
		dst any
	}{{d.AppliesTo, &p.AppliesTo}, {d.Shipping, &p.Shipping}, {d.MinRequirement, &p.Requirement}, {d.CombinesWith, &p.CombinesWith}} {
		if err := json.Unmarshal(x.raw, x.dst); err != nil {
			return p, err
		}
	}
	if d.Type == discountsdb.DiscountTypeBxgy {
		var b pricing.BXGY
		if err := json.Unmarshal(d.Prerequisites, &b); err != nil {
			return p, err
		}
		p.BXGY = &b
	}
	return p, nil
}

// precheck applies the rules that need the database; "" means OK.
func (s *Service) precheck(ctx context.Context, tx db.TenantTx, q *discountsdb.Queries, d discountsdb.Discount, cust CustomerRef, at time.Time) (string, error) {
	switch {
	case d.StartsAt.After(at):
		return pricing.ReasonNotStarted, nil
	case d.EndsAt != nil && !d.EndsAt.After(at):
		return pricing.ReasonExpired, nil
	case d.UsageLimit != nil && d.UsageCount >= *d.UsageLimit:
		return pricing.ReasonUsageLimitReached, nil
	}
	if d.OncePerCustomer && (cust.ID != nil || cust.Email != "" || cust.Phone != "") {
		var email, ph *string
		if cust.Email != "" {
			email = &cust.Email
		}
		if cust.Phone != "" {
			ph = &cust.Phone
		}
		used, err := q.CustomerRedeemed(ctx, discountsdb.CustomerRedeemedParams{DiscountID: d.ID, CustomerID: cust.ID, Email: email, Phone: ph})
		if err != nil {
			return "", err
		}
		if used {
			return pricing.ReasonUsageLimitReached, nil
		}
	}
	var elig struct {
		All         bool        `json:"all"`
		SegmentIDs  []uuid.UUID `json:"segment_ids"`
		CustomerIDs []uuid.UUID `json:"customer_ids"`
	}
	if err := json.Unmarshal(d.CustomerEligibility, &elig); err != nil {
		return "", err
	}
	if elig.All {
		return "", nil
	}
	if cust.ID == nil {
		return pricing.ReasonNotEligibleCustomer, nil
	}
	if slices.Contains(elig.CustomerIDs, *cust.ID) {
		return "", nil
	}
	if len(elig.SegmentIDs) > 0 && s.customers != nil {
		in, err := s.customers.InSegments(ctx, tx, *cust.ID, elig.SegmentIDs)
		if err != nil {
			return "", err
		}
		if len(in) > 0 {
			return "", nil
		}
	}
	return pricing.ReasonNotEligibleCustomer, nil
}

// Evaluate finds the best discounts for a cart inside tx: active automatic
// discounts plus the codes entered (checkout, module 11, calls this).
func (s *Service) Evaluate(ctx context.Context, tx db.TenantTx, in EvalInput) (pricing.Result, error) {
	q := discountsdb.New(tx)
	if in.At.IsZero() {
		in.At = time.Now()
	}
	var candidates []pricing.Discount
	var rejected []pricing.Rejection
	seen := map[uuid.UUID]bool{}
	auto, err := q.ActiveAutomatic(ctx, in.At)
	if err != nil {
		return pricing.Result{}, err
	}
	for _, d := range auto {
		reason, err := s.precheck(ctx, tx, q, d, in.Customer, in.At)
		if err != nil {
			return pricing.Result{}, err
		}
		if reason != "" {
			continue // automatic discounts that don't apply are silent
		}
		p, err := toPricing(d, "")
		if err != nil {
			return pricing.Result{}, err
		}
		candidates = append(candidates, p)
		seen[d.ID] = true
	}
	for _, raw := range in.Codes {
		code := strings.TrimSpace(raw)
		if code == "" {
			continue
		}
		c, err := q.GetCode(ctx, code)
		if errors.Is(err, pgx.ErrNoRows) {
			rejected = append(rejected, pricing.Rejection{Code: code, Reason: pricing.ReasonNotFound})
			continue
		}
		if err != nil {
			return pricing.Result{}, err
		}
		if seen[c.DiscountID] {
			continue
		}
		// One-off codes (recovery reminders, campaigns) expire and are used once.
		var expires *time.Time
		var maxUses *int32
		var owner *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT expires_at, max_uses, customer_id FROM discount_codes WHERE id = $1`, c.ID).Scan(&expires, &maxUses, &owner); err != nil {
			return pricing.Result{}, err
		}
		// A reward code (specs-v2/50) is its customer's alone: signed in, or
		// checking out with their email.
		if owner != nil && (in.Customer.ID == nil || *in.Customer.ID != *owner) {
			var mine bool
			if in.Customer.Email != "" {
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1 AND email = $2::citext)`, *owner,
					in.Customer.Email).Scan(&mine); err != nil {
					return pricing.Result{}, err
				}
			}
			if !mine {
				rejected = append(rejected, pricing.Rejection{DiscountID: c.DiscountID, Code: c.Code, Reason: pricing.ReasonNotEligibleCustomer})
				continue
			}
		}
		at := in.At
		if at.IsZero() {
			at = time.Now()
		}
		if expires != nil && at.After(*expires) {
			rejected = append(rejected, pricing.Rejection{DiscountID: c.DiscountID, Code: c.Code, Reason: pricing.ReasonExpired})
			continue
		}
		if maxUses != nil && c.UsageCount >= *maxUses {
			rejected = append(rejected, pricing.Rejection{DiscountID: c.DiscountID, Code: c.Code, Reason: pricing.ReasonUsageLimitReached})
			continue
		}
		d, err := q.GetDiscount(ctx, c.DiscountID)
		if err != nil {
			return pricing.Result{}, err
		}
		reason, err := s.precheck(ctx, tx, q, d, in.Customer, in.At)
		if err != nil {
			return pricing.Result{}, err
		}
		if reason != "" {
			rejected = append(rejected, pricing.Rejection{DiscountID: d.ID, Code: c.Code, Reason: reason})
			continue
		}
		p, err := toPricing(d, c.Code)
		if err != nil {
			return pricing.Result{}, err
		}
		candidates = append(candidates, p)
		seen[d.ID] = true
	}
	candidates = append(candidates, in.Extra...)
	res := pricing.Evaluate(in.Cart, candidates)
	res.Rejected = append(rejected, res.Rejected...)
	return res, nil
}

// ---------- admin preview ----------

// PreviewInput tries discounts on a cart of real variants (admin "test",
// and the storefront cart until checkout lands).
type PreviewInput struct {
	Lines []struct {
		VariantID uuid.UUID `json:"variant_id"`
		Quantity  int64     `json:"quantity"`
	} `json:"lines"`
	Codes      []string   `json:"codes"`
	CustomerID *uuid.UUID `json:"customer_id"`
	Shipping   *struct {
		Amount  string `json:"amount"`
		Country string `json:"country"`
	} `json:"shipping"`
}

type PreviewApplication struct {
	pricing.Application
	AmountDecimal string `json:"amount_decimal"`
}

type PreviewLine struct {
	VariantID uuid.UUID `json:"variant_id"`
	Title     string    `json:"title"`
	Quantity  int64     `json:"quantity"`
	Total     string    `json:"total"`
	Discount  string    `json:"discount"`
}

type Preview struct {
	Applications []PreviewApplication `json:"applications"`
	Lines        []PreviewLine        `json:"lines"`
	Subtotal     string               `json:"subtotal"`
	Discount     string               `json:"discount"`
	Rejected     []pricing.Rejection  `json:"rejected"`
}

func (s *Service) Preview(ctx context.Context, in PreviewInput) (Preview, error) {
	if err := authz.Require(ctx, authz.DiscountsView); err != nil {
		return Preview{}, err
	}
	cur := current(ctx).Currency
	if len(in.Lines) == 0 || len(in.Lines) > 100 {
		return Preview{}, fieldErr("lines", "required", "Add 1 to 100 products.")
	}
	var out Preview
	err := s.inStore(ctx, func(tx db.TenantTx, _ *discountsdb.Queries) error {
		idList := make([]uuid.UUID, len(in.Lines))
		for i, l := range in.Lines {
			idList[i] = l.VariantID
		}
		info, err := s.catalog.VariantTaxInfo(ctx, tx, idList)
		if err != nil {
			return err
		}
		cart := pricing.Cart{Currency: cur}
		for _, l := range in.Lines {
			v, ok := info[l.VariantID]
			if !ok {
				return fieldErr("lines", "not_found", "A product in the cart no longer exists.")
			}
			if l.Quantity < 1 || l.Quantity > 10000 {
				return fieldErr("lines", "invalid", "Quantities go from 1 to 10,000.")
			}
			cart.Lines = append(cart.Lines, pricing.Line{Key: l.VariantID.String(), ProductID: v.ProductID, VariantID: v.VariantID,
				CollectionIDs: v.CollectionIDs, Quantity: l.Quantity, UnitPrice: v.Price, CompareAtPrice: v.CompareAt})
			out.Lines = append(out.Lines, PreviewLine{VariantID: v.VariantID, Title: v.Title, Quantity: l.Quantity})
		}
		if in.Shipping != nil && in.Shipping.Amount != "" {
			amt, err := parseAmount("shipping.amount", in.Shipping.Amount, cur, true)
			if err != nil {
				return err
			}
			cart.Shipping = []pricing.ShippingLine{{Key: "shipping", Amount: amt, Country: strings.ToUpper(in.Shipping.Country)}}
		}
		res, err := s.Evaluate(ctx, tx, EvalInput{Cart: cart, Codes: in.Codes, Customer: CustomerRef{ID: in.CustomerID}})
		if err != nil {
			return err
		}
		var subtotal int64
		for i, l := range cart.Lines {
			var d int64
			for _, a := range res.Lines[i] {
				d += a.Amount
			}
			subtotal += l.Quantity * l.UnitPrice
			out.Lines[i].Total, out.Lines[i].Discount = decimal(l.Quantity*l.UnitPrice, cur), decimal(d, cur)
		}
		out.Subtotal, out.Discount, out.Rejected = decimal(subtotal, cur), decimal(res.Total, cur), res.Rejected
		for _, a := range res.Applications {
			out.Applications = append(out.Applications, PreviewApplication{Application: a, AmountDecimal: decimal(a.Amount, cur)})
		}
		if out.Applications == nil {
			out.Applications = []PreviewApplication{}
		}
		return nil
	})
	return out, err
}

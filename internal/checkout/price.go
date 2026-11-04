package checkout

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/pricing"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/tax"
)

// The pricing pipeline (specs 11 §6), one function for cart and checkout so
// prices never "jump" between them:
//
//	1 base prices (catalog) -> 2 product and 3 order discounts (16, per-line
//	allocations) -> 4 shipping rate (14) -> 5 shipping discounts -> 6 taxes
//	per line and shipping, inclusive or exclusive (15) -> tip -> total.
//
// Every amount is in minor units of the store currency; rounding happens
// inside the discount and tax engines, per line.

type LineInput struct {
	Key        string            `json:"key"`
	VariantID  uuid.UUID         `json:"variant_id"`
	Quantity   int64             `json:"quantity"`
	Properties map[string]string `json:"properties"`
}

type PriceInput struct {
	Lines    []LineInput
	Codes    []string
	Customer discounts.CustomerRef
	// TaxExempt: the signed-in customer is exempt (10).
	TaxExempt bool
	// Destination country/region for taxes (shipping address, pickup
	// location, or the store's country as an estimate).
	Country, Region string
	// Shipping is the chosen option, nil before one is chosen.
	Shipping *shipping.Option
	Tip      int64
	At       time.Time
}

type DiscountAllocation struct {
	Title  string        `json:"title"`
	Code   string        `json:"code,omitempty"`
	Class  pricing.Class `json:"class"`
	Amount int64         `json:"amount"`
}

type PricedLine struct {
	Key               string               `json:"key"`
	VariantID         uuid.UUID            `json:"variant_id"`
	ProductID         uuid.UUID            `json:"product_id"`
	ProductTitle      string               `json:"product_title"`
	VariantTitle      string               `json:"variant_title"`
	Handle            string               `json:"handle"`
	Vendor            string               `json:"vendor"`
	ProductType       string               `json:"product_type"`
	SKU               string               `json:"sku"`
	Image             string               `json:"image,omitempty"`
	ImageAlt          string               `json:"image_alt,omitempty"`
	Properties        map[string]string    `json:"properties"`
	Quantity          int64                `json:"quantity"`
	UnitPrice         int64                `json:"unit_price"`
	CompareAtPrice    int64                `json:"compare_at_price,omitempty"`
	OriginalLinePrice int64                `json:"original_line_price"`
	Discounts         []DiscountAllocation `json:"discounts"`
	LineDiscount      int64                `json:"line_discount"`  // product discounts
	OrderDiscount     int64                `json:"order_discount"` // its share of order discounts
	FinalLinePrice    int64                `json:"final_line_price"`
	Tax               int64                `json:"tax"`
	TaxLines          []tax.TaxLine        `json:"tax_lines"`
	RequiresShipping  bool                 `json:"requires_shipping"`
	GiftCard          bool                 `json:"gift_card"`
	Taxable           bool                 `json:"taxable"`
	WeightGrams       int64                `json:"weight_grams"`
	TaxCode           string               `json:"-"`
	InventoryItemID   *uuid.UUID           `json:"-"`
}

type AppliedDiscount struct {
	DiscountID uuid.UUID     `json:"discount_id"`
	Title      string        `json:"title"`
	Code       string        `json:"code,omitempty"`
	Class      pricing.Class `json:"class"`
	Type       string        `json:"type"`
	Amount     int64         `json:"amount"`
}

type ShippingCharge struct {
	Handle   string        `json:"handle"`
	Kind     shipping.Kind `json:"kind"`
	Title    string        `json:"title"`
	Price    int64         `json:"price"`
	Discount int64         `json:"discount"`
	Final    int64         `json:"final"`
	Tax      int64         `json:"tax"`
}

// Problem is something that stops the buyer from paying: an item that can't
// be sold any more, or not in the quantity asked for.
type Problem struct {
	Code      string    `json:"code"` // unavailable | insufficient_stock | not_found
	VariantID uuid.UUID `json:"variant_id"`
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Available int       `json:"available,omitempty"`
}

type Breakdown struct {
	Currency         string              `json:"currency"`
	Lines            []PricedLine        `json:"lines"`
	Discounts        []AppliedDiscount   `json:"discounts"`
	Rejected         []pricing.Rejection `json:"rejected"`
	Shipping         *ShippingCharge     `json:"shipping"`
	Taxes            []tax.TaxLine       `json:"taxes"`
	PricesIncludeTax bool                `json:"prices_include_tax"`
	TaxCollected     bool                `json:"tax_collected"`
	OriginalSubtotal int64               `json:"original_subtotal"` // before any discount
	Subtotal         int64               `json:"subtotal"`          // after product discounts (Sooquna "Subtotal")
	OrderDiscount    int64               `json:"order_discount"`
	DiscountTotal    int64               `json:"discount_total"` // product + order + shipping
	ShippingTotal    int64               `json:"shipping_total"`
	Tax              int64               `json:"tax"`
	Tip              int64               `json:"tip"`
	PaymentFee       int64               `json:"payment_fee"` // e.g. a cash on delivery fee
	PaymentFeeTitle  string              `json:"payment_fee_title,omitempty"`
	Total            int64               `json:"total"`
	// Gift cards pay part or all of the total; TotalDue is what's left to pay.
	GiftCards        []GiftCardPayment `json:"gift_cards"`
	GiftCardTotal    int64             `json:"gift_card_total"`
	TotalDue         int64             `json:"total_due"`
	RequiresShipping bool              `json:"requires_shipping"`
	ItemCount        int64             `json:"item_count"`
	TotalWeight      int64             `json:"total_weight"`
	Problems         []Problem         `json:"problems"`
}

// PricingStage is one step of the pricing pipeline. The built-in stages
// run in this order: "lines" (base prices, problems) → "discounts"
// (product, order and shipping discounts) → "shipping" (the chosen rate
// and its discount) → "tax" → "totals". V2 modules add their own between
// them with InsertPricingStage (specs-v2/00 §4): bundles and B2B price
// lists before "discounts", loyalty after it, app functions anywhere.
type PricingStage interface {
	Name() string
	Apply(ctx context.Context, r *PricingRun) error
}

// PricingRun is what the stages share while pricing one cart or checkout.
// Out is the breakdown being built; Cart is what the discount engine sees
// (a stage before "discounts" can change prices there and in Out.Lines).
type PricingRun struct {
	Tx       db.TenantTx
	Currency string
	In       PriceInput
	Out      Breakdown
	Cart     pricing.Cart

	variants     map[uuid.UUID]catalog.CartVariant
	stock        map[uuid.UUID]inventory.Availability
	discounts    pricing.Result
	shipDiscount int64
	tax          tax.Result
}

// pricingStage adapts a function.
type pricingStage struct {
	name string
	fn   func(ctx context.Context, r *PricingRun) error
}

func (p pricingStage) Name() string                                   { return p.name }
func (p pricingStage) Apply(ctx context.Context, r *PricingRun) error { return p.fn(ctx, r) }

// PricingStageFunc makes a stage from a function.
func PricingStageFunc(name string, fn func(ctx context.Context, r *PricingRun) error) PricingStage {
	return pricingStage{name, fn}
}

func (s *Service) builtinStages() []PricingStage {
	return []PricingStage{
		pricingStage{"lines", s.stageLines},
		pricingStage{"discounts", s.stageDiscounts},
		pricingStage{"shipping", s.stageShipping},
		pricingStage{"tax", s.stageTax},
		pricingStage{"totals", s.stageTotals},
	}
}

// InsertPricingStage runs st right after the stage named after (or first,
// with after ""). Call it while wiring the app, before serving.
func (s *Service) InsertPricingStage(after string, st PricingStage) error {
	stages := s.pricingStages()
	at := 0
	if after != "" {
		at = slices.IndexFunc(stages, func(x PricingStage) bool { return x.Name() == after }) + 1
		if at == 0 {
			return fmt.Errorf("checkout: no pricing stage %q", after)
		}
	}
	s.stages = slices.Insert(stages, at, st)
	return nil
}

func (s *Service) pricingStages() []PricingStage {
	if s.stages == nil {
		s.stages = s.builtinStages()
	}
	return s.stages
}

// price runs the pipeline inside tx.
func (s *Service) price(ctx context.Context, tx db.TenantTx, currency string, in PriceInput) (Breakdown, error) {
	if in.At.IsZero() {
		in.At = time.Now()
	}
	r := &PricingRun{Tx: tx, Currency: currency, In: in, Cart: pricing.Cart{Currency: currency},
		Out: Breakdown{Currency: currency, Lines: []PricedLine{}, Discounts: []AppliedDiscount{}, Rejected: []pricing.Rejection{},
			Taxes: []tax.TaxLine{}, Problems: []Problem{}, Tip: in.Tip}}
	for _, st := range s.pricingStages() {
		if err := st.Apply(ctx, r); err != nil {
			return r.Out, err
		}
	}
	return r.Out, nil
}

// stageLines: base prices; lines that can't be sold are reported, not priced.
func (s *Service) stageLines(ctx context.Context, r *PricingRun) error {
	in, out := r.In, &r.Out
	ids := make([]uuid.UUID, 0, len(in.Lines))
	for _, l := range in.Lines {
		ids = append(ids, l.VariantID)
	}
	var err error
	if r.variants, err = s.catalog.CartVariants(ctx, r.Tx, ids); err != nil {
		return err
	}
	if r.stock, err = s.inventory.AvailabilityOf(ctx, r.Tx, ids); err != nil {
		return err
	}
	for _, l := range in.Lines {
		v, ok := r.variants[l.VariantID]
		if !ok {
			out.Problems = append(out.Problems, Problem{Code: "not_found", VariantID: l.VariantID, Key: l.Key})
			continue
		}
		title := lineTitle(v)
		if !v.Sellable {
			out.Problems = append(out.Problems, Problem{Code: "unavailable", VariantID: l.VariantID, Key: l.Key, Title: title})
			continue
		}
		if a, ok := r.stock[l.VariantID]; ok && a.Limited && int64(a.Available) < l.Quantity {
			out.Problems = append(out.Problems, Problem{Code: "insufficient_stock", VariantID: l.VariantID, Key: l.Key, Title: title,
				Available: max(a.Available, 0)})
		}
		props := l.Properties
		if props == nil {
			props = map[string]string{}
		}
		out.Lines = append(out.Lines, PricedLine{Key: l.Key, VariantID: v.VariantID, ProductID: v.ProductID, ProductTitle: v.ProductTitle,
			VariantTitle: v.VariantTitle, Handle: v.Handle, Vendor: v.Vendor, ProductType: v.ProductType, SKU: v.SKU, Image: v.Image,
			ImageAlt: v.ImageAlt, Properties: props, Quantity: l.Quantity, UnitPrice: v.Price, CompareAtPrice: v.CompareAt,
			OriginalLinePrice: v.Price * l.Quantity, Discounts: []DiscountAllocation{}, RequiresShipping: v.RequiresShipping,
			GiftCard: v.GiftCard, Taxable: v.Taxable, WeightGrams: v.WeightGrams, TaxCode: v.TaxCode, InventoryItemID: v.InventoryItemID, TaxLines: []tax.TaxLine{}})
		r.Cart.Lines = append(r.Cart.Lines, pricing.Line{Key: l.Key, ProductID: v.ProductID, VariantID: v.VariantID, CollectionIDs: v.CollectionIDs,
			Quantity: l.Quantity, UnitPrice: v.Price, CompareAtPrice: v.CompareAt})
		out.ItemCount += l.Quantity
		out.TotalWeight += v.WeightGrams * l.Quantity
		out.OriginalSubtotal += v.Price * l.Quantity
		out.RequiresShipping = out.RequiresShipping || v.RequiresShipping
	}
	if in.Shipping != nil {
		r.Cart.Shipping = []pricing.ShippingLine{{Key: "shipping", Amount: in.Shipping.Price, Country: strings.ToUpper(in.Country)}}
	}
	return nil
}

// stageDiscounts: automatic ones and entered codes, best combination,
// allocated to lines (product and order) and shipping.
func (s *Service) stageDiscounts(ctx context.Context, r *PricingRun) error {
	in, out := r.In, &r.Out
	var res pricing.Result
	if len(r.Cart.Lines) > 0 {
		var err error
		if res, err = s.discounts.Evaluate(ctx, r.Tx, discounts.EvalInput{Cart: r.Cart, Codes: in.Codes, Customer: in.Customer, At: in.At}); err != nil {
			return err
		}
	}
	r.discounts = res
	class := map[uuid.UUID]pricing.Application{}
	for _, a := range res.Applications {
		class[a.DiscountID] = a
		out.Discounts = append(out.Discounts, AppliedDiscount{DiscountID: a.DiscountID, Title: a.Title, Code: a.Code, Class: a.Class, Type: a.Type, Amount: a.Amount})
	}
	if res.Rejected != nil {
		out.Rejected = res.Rejected
	}
	for i := range out.Lines {
		if i >= len(res.Lines) {
			break
		}
		for _, al := range res.Lines[i] {
			a := class[al.DiscountID]
			out.Lines[i].Discounts = append(out.Lines[i].Discounts, DiscountAllocation{Title: a.Title, Code: a.Code, Class: a.Class, Amount: al.Amount})
			if a.Class == pricing.ClassOrder {
				out.Lines[i].OrderDiscount += al.Amount
			} else {
				out.Lines[i].LineDiscount += al.Amount
			}
		}
		out.Lines[i].FinalLinePrice = out.Lines[i].OriginalLinePrice - out.Lines[i].LineDiscount
		out.Subtotal += out.Lines[i].FinalLinePrice
		out.OrderDiscount += out.Lines[i].OrderDiscount
	}
	return nil
}

// stageShipping: the chosen rate and its discounts.
func (s *Service) stageShipping(_ context.Context, r *PricingRun) error {
	in, out := r.In, &r.Out
	if in.Shipping == nil {
		return nil
	}
	if len(r.discounts.Shipping) > 0 {
		for _, al := range r.discounts.Shipping[0] {
			r.shipDiscount += al.Amount
		}
	}
	out.Shipping = &ShippingCharge{Handle: in.Shipping.Handle, Kind: in.Shipping.Kind, Title: in.Shipping.Title, Price: in.Shipping.Price,
		Discount: r.shipDiscount, Final: in.Shipping.Price - r.shipDiscount}
	return nil
}

// stageTax: taxes on what the buyer pays for each line and for shipping.
func (s *Service) stageTax(ctx context.Context, r *PricingRun) error {
	in, out := r.In, &r.Out
	tin := tax.Input{Currency: r.Currency, Country: in.Country, Region: in.Region, CustomerExempt: in.TaxExempt}
	for _, l := range out.Lines {
		tin.Lines = append(tin.Lines, tax.Line{Key: l.Key, ProductID: l.ProductID, Quantity: l.Quantity, UnitPrice: l.UnitPrice,
			Discount: l.LineDiscount + l.OrderDiscount, Taxable: l.Taxable && !l.GiftCard, TaxCode: taxCodeOf(l)})
	}
	if out.Shipping != nil {
		tin.Shipping = []tax.ShippingLine{{Key: "shipping", Title: out.Shipping.Title, Amount: out.Shipping.Price, Discount: r.shipDiscount}}
	}
	tr, err := s.tax.Calculate(ctx, r.Tx, in.At, tin)
	if err != nil {
		return err
	}
	r.tax = tr
	out.PricesIncludeTax, out.TaxCollected, out.Tax = tr.PricesIncludeTax, tr.Collecting, tr.Tax
	if tr.Summary != nil {
		out.Taxes = tr.Summary
	}
	for i := range out.Lines {
		if i < len(tr.Lines) {
			out.Lines[i].Tax = tr.Lines[i].Tax
			if tr.Lines[i].TaxLines != nil {
				out.Lines[i].TaxLines = tr.Lines[i].TaxLines
			}
		}
	}
	if out.Shipping != nil && len(tr.Shipping) > 0 {
		out.Shipping.Tax = tr.Shipping[0].Tax
		out.ShippingTotal = out.Shipping.Final
	}
	return nil
}

// stageTotals: the tax engine's total already holds lines + shipping (+ tax
// when prices exclude it).
func (s *Service) stageTotals(_ context.Context, r *PricingRun) error {
	out := &r.Out
	out.DiscountTotal = out.OriginalSubtotal - out.Subtotal + out.OrderDiscount + r.shipDiscount
	out.Total = r.tax.Total + out.Tip
	return nil
}

func lineTitle(v catalog.CartVariant) string {
	if v.VariantTitle == "" {
		return v.ProductTitle
	}
	return v.ProductTitle + " - " + v.VariantTitle
}

// taxCodeOf: gift cards are never taxed when sold (they're taxed when spent).
func taxCodeOf(l PricedLine) string {
	if l.GiftCard {
		return "exempt"
	}
	return l.TaxCode
}

// Signature is a stable summary of what the buyer is charged: completing a
// checkout requires the signature the buyer last saw (specs 11 §3).
func (b Breakdown) Signature() string {
	var sb strings.Builder
	sb.WriteString(b.Currency)
	for _, l := range b.Lines {
		sb.WriteString("|" + l.VariantID.String() + ":" + itoa(l.Quantity) + ":" + itoa(l.FinalLinePrice) + ":" + itoa(l.OrderDiscount))
	}
	if b.Shipping != nil {
		sb.WriteString("|s:" + b.Shipping.Handle + ":" + itoa(b.Shipping.Final))
	}
	codes := make([]string, 0, len(b.Discounts))
	for _, d := range b.Discounts {
		codes = append(codes, d.DiscountID.String()+":"+itoa(d.Amount))
	}
	sort.Strings(codes)
	sb.WriteString("|d:" + strings.Join(codes, ","))
	sb.WriteString("|t:" + itoa(b.Tax) + "|tip:" + itoa(b.Tip) + "|fee:" + itoa(b.PaymentFee) + "|total:" + itoa(b.Total))
	for _, g := range b.GiftCards {
		sb.WriteString("|gc:" + g.ID.String() + ":" + itoa(g.Amount))
	}
	return hashString(sb.String())
}

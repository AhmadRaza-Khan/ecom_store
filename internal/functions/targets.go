package functions

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Extension targets: where checkout calls functions, what they can read
// (the input schema their query is checked against) and what they answer.
// Amounts are integers in minor units of the store's currency (1250 = 12.50).

const (
	TargetDiscounts   = "cart.discounts"
	TargetValidation  = "cart.validation"
	TargetTransform   = "cart.transform"
	TargetDelivery    = "delivery.customization"
	TargetPayment     = "payment.customization"
	TargetFulfillment = "fulfillment.constraints"
)

// Targets in the order checkout runs them.
var Targets = []string{TargetTransform, TargetDiscounts, TargetDelivery, TargetPayment, TargetValidation, TargetFulfillment}

// IsTarget reports whether name is a target.
func IsTarget(name string) bool { return slices.Contains(Targets, name) }

// Limits of an answer.
const (
	maxOperations = 100
	maxTitle      = 100
	maxMessage    = 300
)

// ---------- input schemas ----------

var (
	productT = withMeta(obj(map[string]*Type{
		"id": leaf, "handle": leaf, "title": leaf, "vendor": leaf, "product_type": leaf, "tags": leaf, "is_gift_card": leaf,
		"collection_ids": leaf,
	}))
	merchandiseT = obj(map[string]*Type{
		"id": leaf, "sku": leaf, "title": leaf, "requires_shipping": leaf, "weight_grams": leaf, "product": productT,
	})
	lineT = obj(map[string]*Type{
		"id": leaf, "quantity": leaf, "properties": leaf, "merchandise": merchandiseT,
		"cost":       obj(map[string]*Type{"unit_price": leaf, "compare_at_price": leaf, "subtotal": leaf, "total": leaf}),
		"components": list(obj(map[string]*Type{"quantity": leaf, "merchandise": merchandiseT})),
	})
	customerT = withMeta(obj(map[string]*Type{
		"id": leaf, "email": leaf, "phone": leaf, "first_name": leaf, "last_name": leaf, "tags": leaf,
		"number_of_orders": leaf, "amount_spent": leaf, "accepts_marketing": leaf,
	}))
	addressT = obj(map[string]*Type{"country_code": leaf, "province_code": leaf, "city": leaf, "zip": leaf})
	cartT    = obj(map[string]*Type{
		"lines": list(lineT), "item_count": leaf, "currency": leaf, "discount_codes": leaf, "note": leaf,
		"cost":             obj(map[string]*Type{"subtotal": leaf, "total": leaf}),
		"buyer":            obj(map[string]*Type{"email": leaf, "phone": leaf, "customer": customerT}),
		"delivery_address": addressT,
	})
	shopT = withMeta(obj(map[string]*Type{"handle": leaf, "currency": leaf, "country_code": leaf}))
	// Every target can read the store, its own settings and the buyer's language.
	common = map[string]*Type{"shop": shopT, "settings": leaf, "locale": leaf}

	optionT   = obj(map[string]*Type{"handle": leaf, "kind": leaf, "title": leaf, "price": leaf})
	methodT   = obj(map[string]*Type{"handle": leaf, "kind": leaf, "title": leaf})
	locationT = obj(map[string]*Type{"id": leaf, "name": leaf, "country_code": leaf, "city": leaf, "available": leaf})
)

func with(extra map[string]*Type) *Type {
	f := map[string]*Type{}
	for k, v := range common {
		f[k] = v
	}
	for k, v := range extra {
		f[k] = v
	}
	return obj(f)
}

// InputSchema is what a target's functions can ask for.
func InputSchema(target string) *Type {
	switch target {
	case TargetDiscounts, TargetValidation, TargetTransform:
		return with(map[string]*Type{"cart": cartT})
	case TargetDelivery:
		return with(map[string]*Type{"cart": cartT, "delivery_options": list(optionT)})
	case TargetPayment:
		return with(map[string]*Type{"cart": cartT, "payment_methods": list(methodT)})
	case TargetFulfillment:
		ful := obj(map[string]*Type{
			"lines":            list(obj(map[string]*Type{"id": leaf, "quantity": leaf, "merchandise": merchandiseT, "locations": list(locationT)})),
			"delivery_address": addressT,
		})
		return with(map[string]*Type{"fulfillment": ful, "locations": list(locationT)})
	}
	return nil
}

// ---------- answers ----------

// DiscountValue: one of percentage (0–100) or fixed_amount (minor units).
type DiscountValue struct {
	Percentage  *float64 `json:"percentage,omitempty"`
	FixedAmount *int64   `json:"fixed_amount,omitempty"`
	// OncePerOrder: a fixed amount off the targeted lines together, not each item.
	OncePerOrder bool `json:"applies_once_per_order,omitempty"`
}

// DiscountTarget: lines (by line or variant ID), the order, or shipping.
type DiscountTarget struct {
	Line     string    `json:"line,omitempty"`
	Variant  string    `json:"variant,omitempty"`
	Order    *struct{} `json:"order,omitempty"`
	Shipping *struct{} `json:"shipping,omitempty"`
}

type Discount struct {
	Title        string           `json:"title"`
	Value        DiscountValue    `json:"value"`
	Targets      []DiscountTarget `json:"targets"`
	CombinesWith struct {
		Product  bool `json:"product"`
		Order    bool `json:"order"`
		Shipping bool `json:"shipping"`
	} `json:"combines_with"`
}

// Class is product, order or shipping (from the targets).
func (d Discount) Class() string {
	switch {
	case d.Targets[0].Order != nil:
		return "order"
	case d.Targets[0].Shipping != nil:
		return "shipping"
	}
	return "product"
}

type DiscountsAnswer struct {
	Discounts []Discount `json:"discounts"`
}

type ValidationError struct {
	Message string `json:"message"`
	// Target: "cart" (default) or a line's ID.
	Target string `json:"target,omitempty"`
}

type ValidationAnswer struct {
	Errors []ValidationError `json:"errors"`
}

// TransformItem is one item a line expands to.
type TransformItem struct {
	Variant  string `json:"variant"`
	Quantity int64  `json:"quantity"`
}

type TransformPrice struct {
	FixedUnitPrice *int64 `json:"fixed_unit_price,omitempty"`
}

type TransformOp struct {
	// Expand: the line becomes a bundle of items (they hold the stock and
	// are shipped and taxed); its price stays unless price is set.
	Expand *struct {
		Line  string          `json:"line"`
		Items []TransformItem `json:"items"`
		Title string          `json:"title,omitempty"`
		Price *TransformPrice `json:"price,omitempty"`
	} `json:"expand,omitempty"`
	// Update: a line's title or unit price.
	Update *struct {
		Line  string          `json:"line"`
		Title string          `json:"title,omitempty"`
		Price *TransformPrice `json:"price,omitempty"`
	} `json:"update,omitempty"`
}

type TransformAnswer struct {
	Operations []TransformOp `json:"operations"`
}

// CustomizeOp hides, renames or moves a delivery option or payment method
// (by its handle).
type CustomizeOp struct {
	Hide *struct {
		Handle string `json:"handle"`
	} `json:"hide,omitempty"`
	Rename *struct {
		Handle string `json:"handle"`
		Title  string `json:"title"`
	} `json:"rename,omitempty"`
	Move *struct {
		Handle string `json:"handle"`
		Index  int    `json:"index"`
	} `json:"move,omitempty"`
}

type CustomizeAnswer struct {
	Operations []CustomizeOp `json:"operations"`
}

// Constraint: the lines may only ship from these locations.
type Constraint struct {
	Lines     []string `json:"lines"`
	Locations []string `json:"locations"`
}

type FulfillmentAnswer struct {
	Constraints []Constraint `json:"constraints"`
}

// ParseAnswer reads and checks a function's answer for its target.
func ParseAnswer(target string, raw []byte) (any, error) {
	dec := func(v any) error {
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if err := d.Decode(v); err != nil {
			return fmt.Errorf("the answer isn't valid for %s: %w", target, err)
		}
		return nil
	}
	switch target {
	case TargetDiscounts:
		var a DiscountsAnswer
		if err := dec(&a); err != nil {
			return nil, err
		}
		return a, a.check()
	case TargetValidation:
		var a ValidationAnswer
		if err := dec(&a); err != nil {
			return nil, err
		}
		return a, a.check()
	case TargetTransform:
		var a TransformAnswer
		if err := dec(&a); err != nil {
			return nil, err
		}
		return a, a.check()
	case TargetDelivery, TargetPayment:
		var a CustomizeAnswer
		if err := dec(&a); err != nil {
			return nil, err
		}
		return a, a.check()
	case TargetFulfillment:
		var a FulfillmentAnswer
		if err := dec(&a); err != nil {
			return nil, err
		}
		return a, a.check()
	}
	return nil, fmt.Errorf("unknown target %s", target)
}

func errAnswer(format string, a ...any) error { return fmt.Errorf("answer: "+format, a...) }

func (a DiscountsAnswer) check() error {
	if len(a.Discounts) > maxOperations {
		return errAnswer("at most %d discounts", maxOperations)
	}
	for i, d := range a.Discounts {
		at := fmt.Sprintf("discounts[%d]", i)
		if strings.TrimSpace(d.Title) == "" || len([]rune(d.Title)) > maxTitle {
			return errAnswer("%s.title: 1–%d characters", at, maxTitle)
		}
		v := d.Value
		switch {
		case (v.Percentage == nil) == (v.FixedAmount == nil):
			return errAnswer("%s.value: give percentage or fixed_amount", at)
		case v.Percentage != nil && (*v.Percentage <= 0 || *v.Percentage > 100):
			return errAnswer("%s.value.percentage: above 0, at most 100", at)
		case v.FixedAmount != nil && *v.FixedAmount <= 0:
			return errAnswer("%s.value.fixed_amount: above 0", at)
		}
		if len(d.Targets) == 0 || len(d.Targets) > maxOperations {
			return errAnswer("%s.targets: 1–%d", at, maxOperations)
		}
		kinds := map[string]bool{}
		for j, t := range d.Targets {
			n := 0
			for _, set := range []bool{t.Line != "", t.Variant != "", t.Order != nil, t.Shipping != nil} {
				if set {
					n++
				}
			}
			if n != 1 {
				return errAnswer("%s.targets[%d]: one of line, variant, order or shipping", at, j)
			}
			switch {
			case t.Order != nil:
				kinds["order"] = true
			case t.Shipping != nil:
				kinds["shipping"] = true
			default:
				kinds["lines"] = true
			}
		}
		if len(kinds) > 1 {
			return errAnswer("%s.targets: lines, the order or shipping, not a mix", at)
		}
	}
	return nil
}

func (a ValidationAnswer) check() error {
	if len(a.Errors) > maxOperations {
		return errAnswer("at most %d errors", maxOperations)
	}
	for i, e := range a.Errors {
		if strings.TrimSpace(e.Message) == "" || len([]rune(e.Message)) > maxMessage {
			return errAnswer("errors[%d].message: 1–%d characters", i, maxMessage)
		}
	}
	return nil
}

func (a TransformAnswer) check() error {
	if len(a.Operations) > maxOperations {
		return errAnswer("at most %d operations", maxOperations)
	}
	for i, op := range a.Operations {
		at := fmt.Sprintf("operations[%d]", i)
		if (op.Expand == nil) == (op.Update == nil) {
			return errAnswer("%s: one of expand or update", at)
		}
		var price *TransformPrice
		if e := op.Expand; e != nil {
			if e.Line == "" || len(e.Items) == 0 || len(e.Items) > 30 {
				return errAnswer("%s.expand: a line and 1–30 items", at)
			}
			for j, it := range e.Items {
				if it.Variant == "" || it.Quantity < 1 || it.Quantity > 1000 {
					return errAnswer("%s.expand.items[%d]: a variant and a quantity of 1–1000", at, j)
				}
			}
			if len([]rune(e.Title)) > maxTitle {
				return errAnswer("%s.expand.title: at most %d characters", at, maxTitle)
			}
			price = e.Price
		}
		if u := op.Update; u != nil {
			if u.Line == "" || (u.Title == "" && u.Price == nil) {
				return errAnswer("%s.update: a line and a title or price", at)
			}
			if len([]rune(u.Title)) > maxTitle {
				return errAnswer("%s.update.title: at most %d characters", at, maxTitle)
			}
			price = u.Price
		}
		if price != nil && (price.FixedUnitPrice == nil || *price.FixedUnitPrice < 0) {
			return errAnswer("%s: price.fixed_unit_price must be 0 or more", at)
		}
	}
	return nil
}

func (a CustomizeAnswer) check() error {
	if len(a.Operations) > maxOperations {
		return errAnswer("at most %d operations", maxOperations)
	}
	for i, op := range a.Operations {
		at := fmt.Sprintf("operations[%d]", i)
		n := 0
		for _, set := range []bool{op.Hide != nil, op.Rename != nil, op.Move != nil} {
			if set {
				n++
			}
		}
		switch {
		case n != 1:
			return errAnswer("%s: one of hide, rename or move", at)
		case op.Hide != nil && op.Hide.Handle == "",
			op.Rename != nil && op.Rename.Handle == "",
			op.Move != nil && op.Move.Handle == "":
			return errAnswer("%s: a handle", at)
		case op.Rename != nil && (strings.TrimSpace(op.Rename.Title) == "" || len([]rune(op.Rename.Title)) > maxTitle):
			return errAnswer("%s.rename.title: 1–%d characters", at, maxTitle)
		case op.Move != nil && op.Move.Index < 0:
			return errAnswer("%s.move.index: 0 or more", at)
		}
	}
	return nil
}

func (a FulfillmentAnswer) check() error {
	if len(a.Constraints) > maxOperations {
		return errAnswer("at most %d constraints", maxOperations)
	}
	for i, c := range a.Constraints {
		if len(c.Lines) == 0 || len(c.Locations) == 0 {
			return errAnswer("constraints[%d]: lines and locations", i)
		}
	}
	return nil
}

// ---------- benchmark inputs ----------

// SampleInput is a typical input for target, used to try a function when
// its version is uploaded.
func SampleInput() Node {
	product := Node{"id": "7d0c1a52-0000-4000-8000-000000000001", "handle": "linen-shirt", "title": "Linen shirt", "vendor": "Sooquna",
		"product_type": "Shirts", "tags": []any{"summer"}, "is_gift_card": false, "collection_ids": []any{}}
	merch := Node{"id": "7d0c1a52-0000-4000-8000-000000000002", "sku": "LS-M", "title": "M", "requires_shipping": true, "weight_grams": 300,
		"product": product}
	line := Node{"id": "7d0c1a52-0000-4000-8000-000000000002", "quantity": 2, "properties": map[string]any{}, "merchandise": merch,
		"cost": Node{"unit_price": 12000, "compare_at_price": 0, "subtotal": 24000, "total": 24000}, "components": []Node{}}
	addr := Node{"country_code": "QA", "province_code": "", "city": "Doha", "zip": ""}
	loc := Node{"id": "7d0c1a52-0000-4000-8000-000000000003", "name": "Warehouse", "country_code": "QA", "city": "Doha", "available": 10}
	return Node{
		"shop":     Node{"handle": "sample", "currency": "QAR", "country_code": "QA"},
		"settings": map[string]any{},
		"locale":   "en",
		"cart": Node{"lines": []Node{line}, "item_count": 2, "currency": "QAR", "discount_codes": []any{}, "note": "",
			"cost":  Node{"subtotal": 24000, "total": 24000},
			"buyer": Node{"email": "buyer@example.com", "phone": "", "customer": nil}, "delivery_address": addr},
		"delivery_options": []Node{{"handle": "standard", "kind": "shipping", "title": "Standard", "price": 1500}},
		"payment_methods":  []Node{{"handle": "card", "kind": "card", "title": "Card"}, {"handle": "cod", "kind": "cod", "title": "Cash on delivery"}},
		"fulfillment": Node{"lines": []Node{{"id": "0", "quantity": 2, "merchandise": merch, "locations": []Node{loc}}},
			"delivery_address": addr},
		"locations": []Node{loc},
	}
}

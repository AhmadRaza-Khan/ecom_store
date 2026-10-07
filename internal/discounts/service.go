// Package discounts manages discounts and their codes (specs 16): the admin
// resource, code lookup, evaluation against a cart (via internal/pricing)
// and redemption accounting. Modelled on Shopify's discount resources.
package discounts

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/catalog"
	"github.com/ecom-platform/ecom/internal/customers"
	"github.com/ecom-platform/ecom/internal/discounts/discountsdb"
	"github.com/ecom-platform/ecom/internal/outbox"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/money"
	"github.com/ecom-platform/ecom/internal/pricing"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

var (
	ErrNotFound          = errs.NotFound("discount_not_found", "Discount not found.")
	ErrCodeNotFound      = errs.NotFound("discount_code_not_found", "Discount code not found.")
	ErrVersionConflict   = errs.Conflict("version_conflict", "This discount was changed by someone else. Reload to see their changes.")
	ErrUsageLimitReached = errs.Conflict("usage_limit_reached", "This discount has reached its usage limit.")
	ErrAlreadyUsed       = errs.Conflict("already_used", "This customer has already used this discount.")
)

type Service struct {
	tdb       *db.TenantDB
	catalog   *catalog.Service
	customers *customers.Service
	events    outbox.Emitter
	log       *slog.Logger
}

func NewService(tdb *db.TenantDB, jc *jobs.Client, cat *catalog.Service, cust *customers.Service, log *slog.Logger) *Service {
	return &Service{tdb: tdb, catalog: cat, customers: cust, events: outbox.Emitter{Jobs: jc}, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx, q *discountsdb.Queries) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error { return fn(tx, discountsdb.New(tx)) })
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// ---------- amounts in the API ----------

// parsePercent reads "10" / "12.5" (0 < p ≤ 100, 2 decimals) into hundredths of a percent.
func parsePercent(s string) (int64, bool) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok || r.Sign() <= 0 || r.Cmp(big.NewRat(100, 1)) > 0 {
		return 0, false
	}
	r.Mul(r, big.NewRat(100, 1))
	if !r.IsInt() {
		return 0, false
	}
	return r.Num().Int64(), true
}

func formatPercent(bps int64) string {
	whole, frac := bps/100, bps%100
	out := big.NewInt(whole).String()
	if frac != 0 {
		f := big.NewInt(frac).String()
		if frac < 10 {
			f = "0" + f
		}
		out += "." + strings.TrimRight(f, "0")
	}
	return out
}

func parseAmount(field, s, currency string, allowZero bool) (int64, error) {
	m, err := money.Parse(s, currency)
	if err != nil || m.Amount < 0 || (!allowZero && m.Amount == 0) {
		return 0, fieldErr(field, "invalid", "Enter an amount like 25.00.")
	}
	return m.Amount, nil
}

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

// ---------- views ----------

type Ref struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
}

// Items is a "applies to" selection with names for the editor.
type Items struct {
	All              bool        `json:"all"`
	ProductIDs       []uuid.UUID `json:"product_ids"`
	VariantIDs       []uuid.UUID `json:"variant_ids"`
	CollectionIDs    []uuid.UUID `json:"collection_ids"`
	ExcludeSaleItems bool        `json:"exclude_sale_items"`
	OncePerOrder     bool        `json:"once_per_order"`
	Products         []Ref       `json:"products,omitempty"`    // output only
	Variants         []Ref       `json:"variants,omitempty"`    // output only
	Collections      []Ref       `json:"collections,omitempty"` // output only
}

type BXGYView struct {
	Buy struct {
		Type     string `json:"type"` // quantity | amount
		Quantity int64  `json:"quantity"`
		Amount   string `json:"amount"`
		Items    Items  `json:"items"`
	} `json:"buy"`
	Get struct {
		Quantity  int64  `json:"quantity"`
		Items     Items  `json:"items"`
		ValueType string `json:"value_type"` // percentage | free
		Value     string `json:"value"`      // percent
	} `json:"get"`
	MaxUsesPerOrder int64 `json:"max_uses_per_order"`
}

type ShippingView struct {
	Countries []string `json:"countries"` // empty = all
	MaxRate   *string  `json:"max_rate"`
}

type Eligibility struct {
	All         bool        `json:"all"`
	SegmentIDs  []uuid.UUID `json:"segment_ids"`
	CustomerIDs []uuid.UUID `json:"customer_ids"`
	Segments    []Ref       `json:"segments,omitempty"`  // output only
	Customers   []Ref       `json:"customers,omitempty"` // output only
}

type MinRequirement struct {
	Type     string `json:"type"` // none | amount | quantity
	Amount   string `json:"amount,omitempty"`
	Quantity int64  `json:"quantity,omitempty"`
}

// Discount is the admin resource (Shopify DiscountCodeNode / DiscountAutomaticNode).
type Discount struct {
	ID                  uuid.UUID            `json:"id"`
	Title               string               `json:"title"`
	Method              string               `json:"method"` // code | automatic
	Type                string               `json:"type"`   // product | order | bxgy | shipping
	Status              string               `json:"status"` // active | scheduled | expired
	ValueType           string               `json:"value_type"`
	Value               string               `json:"value"` // percent or amount
	AppliesTo           Items                `json:"applies_to"`
	BXGY                *BXGYView            `json:"bxgy,omitempty"`
	Shipping            ShippingView         `json:"shipping"`
	CustomerEligibility Eligibility          `json:"customer_eligibility"`
	MinRequirement      MinRequirement       `json:"min_requirement"`
	CombinesWith        pricing.CombinesWith `json:"combines_with"`
	UsageLimit          *int32               `json:"usage_limit"`
	OncePerCustomer     bool                 `json:"once_per_customer"`
	StartsAt            time.Time            `json:"starts_at"`
	EndsAt              *time.Time           `json:"ends_at"`
	UsageCount          int32                `json:"usage_count"`
	Code                string               `json:"code,omitempty"` // the code (first, when there are several)
	CodesCount          int64                `json:"codes_count"`
	Currency            string               `json:"currency"`
	CreatedAt           time.Time            `json:"created_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
	Version             int32                `json:"version"`
}

func statusOf(starts time.Time, ends *time.Time, now time.Time) string {
	switch {
	case starts.After(now):
		return "scheduled"
	case ends != nil && !ends.After(now):
		return "expired"
	}
	return "active"
}

func itemsOf(sel pricing.Selection) Items {
	return Items{All: sel.All, ProductIDs: nonNil(sel.ProductIDs), VariantIDs: nonNil(sel.VariantIDs), CollectionIDs: nonNil(sel.CollectionIDs),
		ExcludeSaleItems: sel.ExcludeSaleItems, OncePerOrder: sel.OncePerOrder}
}

func nonNil(v []uuid.UUID) []uuid.UUID {
	if v == nil {
		return []uuid.UUID{}
	}
	return v
}

func view(d discountsdb.Discount, now time.Time, cur string) (Discount, error) {
	out := Discount{ID: d.ID, Title: d.Title, Method: string(d.Method), Type: string(d.Type), Status: statusOf(d.StartsAt, d.EndsAt, now),
		ValueType: d.ValueType, UsageLimit: d.UsageLimit, OncePerCustomer: d.OncePerCustomer, StartsAt: d.StartsAt, EndsAt: d.EndsAt,
		UsageCount: d.UsageCount, Currency: cur, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt, Version: d.Version}
	switch d.ValueType {
	case "percentage":
		out.Value = formatPercent(d.Value)
	case "fixed_amount":
		out.Value = decimal(d.Value, cur)
	}
	var sel pricing.Selection
	if err := json.Unmarshal(d.AppliesTo, &sel); err != nil {
		return out, err
	}
	out.AppliesTo = itemsOf(sel)
	var elig struct {
		All         bool        `json:"all"`
		SegmentIDs  []uuid.UUID `json:"segment_ids"`
		CustomerIDs []uuid.UUID `json:"customer_ids"`
	}
	_ = json.Unmarshal(d.CustomerEligibility, &elig)
	out.CustomerEligibility = Eligibility{All: elig.All, SegmentIDs: nonNil(elig.SegmentIDs), CustomerIDs: nonNil(elig.CustomerIDs)}
	var req pricing.Requirement
	_ = json.Unmarshal(d.MinRequirement, &req)
	out.MinRequirement = MinRequirement{Type: req.Type, Quantity: req.Quantity}
	if req.Type == "" {
		out.MinRequirement.Type = "none"
	}
	if req.Type == "amount" {
		out.MinRequirement.Amount = decimal(req.Amount, cur)
	}
	_ = json.Unmarshal(d.CombinesWith, &out.CombinesWith)
	var ship pricing.FreeShipping
	_ = json.Unmarshal(d.Shipping, &ship)
	out.Shipping = ShippingView{Countries: ship.Countries}
	if out.Shipping.Countries == nil {
		out.Shipping.Countries = []string{}
	}
	if ship.MaxRate != nil {
		v := decimal(*ship.MaxRate, cur)
		out.Shipping.MaxRate = &v
	}
	if d.Type == discountsdb.DiscountTypeBxgy {
		var b pricing.BXGY
		if err := json.Unmarshal(d.Prerequisites, &b); err != nil {
			return out, err
		}
		v := &BXGYView{MaxUsesPerOrder: b.MaxUsesPerOrder}
		v.Buy.Type, v.Buy.Quantity, v.Buy.Items = b.Buy.Type, b.Buy.Quantity, itemsOf(b.Buy.Items)
		if b.Buy.Type == "amount" {
			v.Buy.Amount = decimal(b.Buy.Amount, cur)
		}
		v.Get.Quantity, v.Get.Items, v.Get.ValueType = b.Get.Quantity, itemsOf(b.Get.Items), b.Get.Value.Type
		if b.Get.Value.Type == "percentage" {
			v.Get.Value = formatPercent(b.Get.Value.Value)
		}
		out.BXGY = v
	}
	return out, nil
}

// ---------- input ----------

// Input creates or updates a discount. Method and type are set on create.
type Input struct {
	Title               string               `json:"title"`
	Method              string               `json:"method"`
	Type                string               `json:"type"`
	Code                string               `json:"code"` // code discounts: the (first) code
	ValueType           string               `json:"value_type"`
	Value               string               `json:"value"`
	AppliesTo           Items                `json:"applies_to"`
	BXGY                *BXGYView            `json:"bxgy"`
	Shipping            ShippingView         `json:"shipping"`
	CustomerEligibility Eligibility          `json:"customer_eligibility"`
	MinRequirement      MinRequirement       `json:"min_requirement"`
	CombinesWith        pricing.CombinesWith `json:"combines_with"`
	UsageLimit          *int32               `json:"usage_limit"`
	OncePerCustomer     bool                 `json:"once_per_customer"`
	StartsAt            *time.Time           `json:"starts_at"`
	EndsAt              *time.Time           `json:"ends_at"`
	Version             int32                `json:"version"`
}

// stored is an Input checked and converted for the database.
type stored struct {
	title                                                          string
	valueType                                                      string
	value                                                          int64
	appliesTo, prerequisites, shipping, eligibility, minReq, combo []byte
	startsAt                                                       time.Time
	endsAt                                                         *time.Time
}

func selectionOf(field string, it Items, needOne bool) (pricing.Selection, error) {
	sel := pricing.Selection{All: it.All, ProductIDs: it.ProductIDs, VariantIDs: it.VariantIDs, CollectionIDs: it.CollectionIDs,
		ExcludeSaleItems: it.ExcludeSaleItems, OncePerOrder: it.OncePerOrder}
	if sel.All {
		sel.ProductIDs, sel.VariantIDs, sel.CollectionIDs = nil, nil, nil
	} else if needOne && len(sel.ProductIDs)+len(sel.VariantIDs)+len(sel.CollectionIDs) == 0 {
		return sel, fieldErr(field, "required", "Choose products or collections.")
	}
	if len(sel.ProductIDs)+len(sel.VariantIDs)+len(sel.CollectionIDs) > 500 {
		return sel, fieldErr(field, "too_many", "Choose at most 500 products, variants or collections.")
	}
	return sel, nil
}

// normalizeCode trims a code; codes are case-insensitive and have no spaces.
func normalizeCode(c string) (string, error) {
	c = strings.TrimSpace(c)
	if c == "" {
		return "", fieldErr("code", "required", "Enter a discount code.")
	}
	if utf8.RuneCountInString(c) > 255 || strings.IndexFunc(c, unicode.IsSpace) >= 0 {
		return "", fieldErr("code", "invalid", "Codes can't contain spaces (255 characters at most).")
	}
	return c, nil
}

func (s *Service) check(ctx context.Context, tx db.TenantTx, typ string, in *Input) (stored, error) {
	cur := current(ctx).Currency
	var st stored
	in.Title = strings.TrimSpace(in.Title)
	if utf8.RuneCountInString(in.Title) > 255 {
		return st, fieldErr("title", "too_long", "Titles can be at most 255 characters.")
	}
	st.title = in.Title

	// Value.
	switch typ {
	case "shipping":
		st.valueType = "free"
	case "bxgy":
		st.valueType = "percentage" // the value lives in prerequisites.get
	default:
		st.valueType = in.ValueType
		switch in.ValueType {
		case "percentage":
			v, ok := parsePercent(in.Value)
			if !ok {
				return st, fieldErr("value", "invalid", "Enter a percentage from 0.01 to 100.")
			}
			st.value = v
		case "fixed_amount":
			v, err := parseAmount("value", in.Value, cur, false)
			if err != nil {
				return st, err
			}
			st.value = v
		default:
			return st, fieldErr("value_type", "invalid", "Choose a percentage or a fixed amount.")
		}
	}

	// Applies to.
	sel := pricing.Selection{All: true}
	var err error
	if typ == "product" {
		if sel, err = selectionOf("applies_to", in.AppliesTo, true); err != nil {
			return st, err
		}
	}
	if typ == "order" {
		sel.ExcludeSaleItems = in.AppliesTo.ExcludeSaleItems
	}
	if st.appliesTo, err = json.Marshal(sel); err != nil {
		return st, err
	}

	// Buy X get Y.
	st.prerequisites = []byte("{}")
	if typ == "bxgy" {
		if in.BXGY == nil {
			return st, fieldErr("bxgy", "required", "Set what customers buy and get.")
		}
		var b pricing.BXGY
		b.Buy.Type = in.BXGY.Buy.Type
		switch b.Buy.Type {
		case "quantity":
			if in.BXGY.Buy.Quantity < 1 || in.BXGY.Buy.Quantity > 1000 {
				return st, fieldErr("bxgy.buy.quantity", "invalid", "Enter a quantity from 1 to 1,000.")
			}
			b.Buy.Quantity = in.BXGY.Buy.Quantity
		case "amount":
			if b.Buy.Amount, err = parseAmount("bxgy.buy.amount", in.BXGY.Buy.Amount, cur, false); err != nil {
				return st, err
			}
		default:
			return st, fieldErr("bxgy.buy.type", "invalid", "Choose a minimum quantity or amount.")
		}
		if b.Buy.Items, err = selectionOf("bxgy.buy.items", in.BXGY.Buy.Items, true); err != nil {
			return st, err
		}
		if in.BXGY.Get.Quantity < 1 || in.BXGY.Get.Quantity > 1000 {
			return st, fieldErr("bxgy.get.quantity", "invalid", "Enter a quantity from 1 to 1,000.")
		}
		b.Get.Quantity = in.BXGY.Get.Quantity
		if b.Get.Items, err = selectionOf("bxgy.get.items", in.BXGY.Get.Items, true); err != nil {
			return st, err
		}
		switch in.BXGY.Get.ValueType {
		case "free":
			b.Get.Value = pricing.Value{Type: "free"}
		case "percentage":
			v, ok := parsePercent(in.BXGY.Get.Value)
			if !ok {
				return st, fieldErr("bxgy.get.value", "invalid", "Enter a percentage from 0.01 to 100.")
			}
			b.Get.Value = pricing.Value{Type: "percentage", Value: v}
		default:
			return st, fieldErr("bxgy.get.value_type", "invalid", "Choose a percentage or free.")
		}
		if in.BXGY.MaxUsesPerOrder < 0 || in.BXGY.MaxUsesPerOrder > 1000 {
			return st, fieldErr("bxgy.max_uses_per_order", "invalid", "Enter up to 1,000 uses per order.")
		}
		b.MaxUsesPerOrder = in.BXGY.MaxUsesPerOrder
		if st.prerequisites, err = json.Marshal(b); err != nil {
			return st, err
		}
	}

	// Free shipping.
	ship := pricing.FreeShipping{}
	if typ == "shipping" {
		for _, c := range in.Shipping.Countries {
			c = strings.ToUpper(strings.TrimSpace(c))
			if len(c) != 2 {
				return st, fieldErr("shipping.countries", "invalid", "Use 2-letter country codes.")
			}
			if !slices.Contains(ship.Countries, c) {
				ship.Countries = append(ship.Countries, c)
			}
		}
		if in.Shipping.MaxRate != nil && strings.TrimSpace(*in.Shipping.MaxRate) != "" {
			v, err := parseAmount("shipping.max_rate", *in.Shipping.MaxRate, cur, true)
			if err != nil {
				return st, err
			}
			ship.MaxRate = &v
		}
	}
	if st.shipping, err = json.Marshal(ship); err != nil {
		return st, err
	}

	// Customer eligibility.
	elig := in.CustomerEligibility
	if elig.All || len(elig.SegmentIDs)+len(elig.CustomerIDs) == 0 {
		elig = Eligibility{All: true}
	} else if len(elig.SegmentIDs) > 0 && len(elig.CustomerIDs) > 0 {
		return st, fieldErr("customer_eligibility", "invalid", "Choose segments or specific customers, not both.")
	}
	if len(elig.SegmentIDs)+len(elig.CustomerIDs) > 500 {
		return st, fieldErr("customer_eligibility", "too_many", "Choose at most 500 segments or customers.")
	}
	if st.eligibility, err = json.Marshal(map[string]any{"all": elig.All, "segment_ids": nonNil(elig.SegmentIDs), "customer_ids": nonNil(elig.CustomerIDs)}); err != nil {
		return st, err
	}

	// Minimum requirement.
	req := pricing.Requirement{Type: in.MinRequirement.Type}
	switch req.Type {
	case "", "none":
		req.Type = "none"
	case "amount":
		if req.Amount, err = parseAmount("min_requirement.amount", in.MinRequirement.Amount, cur, false); err != nil {
			return st, err
		}
	case "quantity":
		if in.MinRequirement.Quantity < 1 || in.MinRequirement.Quantity > 100000 {
			return st, fieldErr("min_requirement.quantity", "invalid", "Enter a quantity of at least 1.")
		}
		req.Quantity = in.MinRequirement.Quantity
	default:
		return st, fieldErr("min_requirement.type", "invalid", "Choose none, a minimum amount or a minimum quantity.")
	}
	if typ == "bxgy" {
		req = pricing.Requirement{Type: "none"} // the "buy" part is the requirement
	}
	if st.minReq, err = json.Marshal(req); err != nil {
		return st, err
	}
	if st.combo, err = json.Marshal(in.CombinesWith); err != nil {
		return st, err
	}

	// Limits and dates.
	if in.UsageLimit != nil && *in.UsageLimit < 1 {
		return st, fieldErr("usage_limit", "invalid", "Enter a limit of at least 1, or remove it.")
	}
	st.startsAt = time.Now()
	if in.StartsAt != nil {
		st.startsAt = *in.StartsAt
	}
	st.endsAt = in.EndsAt
	if st.endsAt != nil && !st.endsAt.After(st.startsAt) {
		return st, fieldErr("ends_at", "invalid", "The end date must be after the start date.")
	}
	return st, s.checkRefs(ctx, tx, sel, in, elig)
}

// checkRefs makes sure chosen products, collections, segments and customers exist.
func (s *Service) checkRefs(ctx context.Context, tx db.TenantTx, sel pricing.Selection, in *Input, elig Eligibility) error {
	sels := []pricing.Selection{sel}
	if in.BXGY != nil {
		for _, it := range []Items{in.BXGY.Buy.Items, in.BXGY.Get.Items} {
			sels = append(sels, pricing.Selection{ProductIDs: it.ProductIDs, VariantIDs: it.VariantIDs, CollectionIDs: it.CollectionIDs})
		}
	}
	for _, x := range sels {
		for kind, list := range map[string][]uuid.UUID{"product": x.ProductIDs, "variant": x.VariantIDs, "collection": x.CollectionIDs} {
			found, err := s.catalog.ResourceTitles(ctx, tx, kind, list)
			if err != nil {
				return err
			}
			if len(found) < len(dedupe(list)) {
				return fieldErr("applies_to", "not_found", "Some selected "+kind+"s no longer exist.")
			}
		}
	}
	if s.customers != nil && len(elig.SegmentIDs)+len(elig.CustomerIDs) > 0 {
		names, err := s.customers.Names(ctx, tx, elig.CustomerIDs, elig.SegmentIDs)
		if err != nil {
			return err
		}
		if len(names) < len(dedupe(elig.CustomerIDs))+len(dedupe(elig.SegmentIDs)) {
			return fieldErr("customer_eligibility", "not_found", "Some selected customers or segments no longer exist.")
		}
	}
	return nil
}

func dedupe(v []uuid.UUID) []uuid.UUID {
	out := slices.Clone(v)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(out)
}

// ---------- read ----------

// decorate fills names, codes and currency.
func (s *Service) decorate(ctx context.Context, tx db.TenantTx, q *discountsdb.Queries, list []Discount) error {
	cur := current(ctx).Currency
	idList := make([]uuid.UUID, len(list))
	for i := range list {
		idList[i] = list[i].ID
		list[i].Currency = cur
	}
	sums, err := q.CodeSummaries(ctx, idList)
	if err != nil {
		return err
	}
	for _, c := range sums {
		for i := range list {
			if list[i].ID == c.DiscountID {
				list[i].Code, list[i].CodesCount = c.FirstCode, c.Codes
			}
		}
	}
	names := func(kind string, ids []uuid.UUID) ([]Ref, error) {
		if len(ids) == 0 {
			return nil, nil
		}
		m, err := s.catalog.ResourceTitles(ctx, tx, kind, ids)
		if err != nil {
			return nil, err
		}
		out := []Ref{}
		for _, id := range ids {
			if t, ok := m[id]; ok {
				out = append(out, Ref{ID: id, Title: t})
			}
		}
		return out, nil
	}
	fill := func(it *Items) error {
		var err error
		if it.Products, err = names("product", it.ProductIDs); err != nil {
			return err
		}
		if it.Variants, err = names("variant", it.VariantIDs); err != nil {
			return err
		}
		it.Collections, err = names("collection", it.CollectionIDs)
		return err
	}
	for i := range list {
		d := &list[i]
		if err := fill(&d.AppliesTo); err != nil {
			return err
		}
		if d.BXGY != nil {
			if err := fill(&d.BXGY.Buy.Items); err != nil {
				return err
			}
			if err := fill(&d.BXGY.Get.Items); err != nil {
				return err
			}
		}
		if s.customers != nil && !d.CustomerEligibility.All {
			m, err := s.customers.Names(ctx, tx, d.CustomerEligibility.CustomerIDs, d.CustomerEligibility.SegmentIDs)
			if err != nil {
				return err
			}
			for _, id := range d.CustomerEligibility.SegmentIDs {
				d.CustomerEligibility.Segments = append(d.CustomerEligibility.Segments, Ref{ID: id, Title: m[id]})
			}
			for _, id := range d.CustomerEligibility.CustomerIDs {
				d.CustomerEligibility.Customers = append(d.CustomerEligibility.Customers, Ref{ID: id, Title: m[id]})
			}
		}
	}
	return nil
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (Discount, error) {
	if err := authz.Require(ctx, authz.DiscountsView); err != nil {
		return Discount{}, err
	}
	var out Discount
	err := s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		d, err := q.GetDiscount(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if out, err = view(d, time.Now(), current(ctx).Currency); err != nil {
			return err
		}
		list := []Discount{out}
		err = s.decorate(ctx, tx, q, list)
		out = list[0]
		return err
	})
	return out, err
}

// ---------- write ----------

func (s *Service) Create(ctx context.Context, in Input) (Discount, error) {
	if err := authz.Require(ctx, authz.DiscountsManage); err != nil {
		return Discount{}, err
	}
	if in.Method != "code" && in.Method != "automatic" {
		return Discount{}, fieldErr("method", "invalid", "Choose a discount code or an automatic discount.")
	}
	if !slices.Contains([]string{"product", "order", "bxgy", "shipping"}, in.Type) {
		return Discount{}, fieldErr("type", "invalid", "Unknown discount type.")
	}
	code := ""
	if in.Method == "code" {
		c, err := normalizeCode(in.Code)
		if err != nil {
			return Discount{}, err
		}
		code = c
		if strings.TrimSpace(in.Title) == "" {
			in.Title = code
		}
	} else if strings.TrimSpace(in.Title) == "" {
		return Discount{}, fieldErr("title", "required", "Give the discount a title; customers see it at checkout.")
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		st, err := s.check(ctx, tx, in.Type, &in)
		if err != nil {
			return err
		}
		a := audit.ActorFrom(ctx)
		d, err := q.InsertDiscount(ctx, discountsdb.InsertDiscountParams{StoreID: tx.StoreID(), ID: ids.New(), Title: st.title,
			Method: discountsdb.DiscountMethod(in.Method), Type: discountsdb.DiscountType(in.Type), ValueType: st.valueType, Value: st.value,
			AppliesTo: st.appliesTo, Prerequisites: st.prerequisites, Shipping: st.shipping, CustomerEligibility: st.eligibility,
			MinRequirement: st.minReq, CombinesWith: st.combo, UsageLimit: in.UsageLimit, OncePerCustomer: in.OncePerCustomer,
			StartsAt: st.startsAt, EndsAt: st.endsAt, CreatedBy: a.Name})
		if err != nil {
			return err
		}
		id = d.ID
		if code != "" {
			if _, err := q.InsertCode(ctx, discountsdb.InsertCodeParams{StoreID: tx.StoreID(), ID: ids.New(), DiscountID: d.ID, Code: code}); err != nil {
				if isUnique(err) {
					return fieldErr("code", "taken", "This code is already used by another discount.")
				}
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "discount.created", ResourceType: "discount", ResourceID: d.ID.String(),
			Metadata: map[string]any{"title": d.Title, "method": in.Method, "type": in.Type, "code": code}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "discount.created", outbox.Resource{Type: "discount", ID: d.ID.String()}, nil)
	})
	if err != nil {
		return Discount{}, err
	}
	return s.Get(ctx, id)
}

func (s *Service) Update(ctx context.Context, id uuid.UUID, in Input) (Discount, error) {
	if err := authz.Require(ctx, authz.DiscountsManage); err != nil {
		return Discount{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		cur, err := q.GetDiscountForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.Method == discountsdb.DiscountMethodAutomatic && strings.TrimSpace(in.Title) == "" {
			return fieldErr("title", "required", "Give the discount a title; customers see it at checkout.")
		}
		// A single-code discount edits its code with the form (Shopify-style).
		if cur.Method == discountsdb.DiscountMethodCode && strings.TrimSpace(in.Code) != "" {
			n, err := q.CountCodes(ctx, id)
			if err != nil {
				return err
			}
			if n == 1 {
				code, err := normalizeCode(in.Code)
				if err != nil {
					return err
				}
				codes, err := q.ListCodes(ctx, discountsdb.ListCodesParams{DiscountID: id, Q: "", Lim: 1})
				if err != nil {
					return err
				}
				if len(codes) == 1 && !strings.EqualFold(codes[0].Code, code) {
					if _, err := q.UpdateCode(ctx, discountsdb.UpdateCodeParams{ID: codes[0].ID, DiscountID: id, Code: code}); err != nil {
						if isUnique(err) {
							return fieldErr("code", "taken", "This code is already used by another discount.")
						}
						return err
					}
				}
				if strings.TrimSpace(in.Title) == "" || strings.EqualFold(in.Title, codes[0].Code) {
					in.Title = code
				}
			}
		}
		if strings.TrimSpace(in.Title) == "" {
			in.Title = cur.Title
		}
		st, err := s.check(ctx, tx, string(cur.Type), &in)
		if err != nil {
			return err
		}
		if in.StartsAt == nil {
			st.startsAt = cur.StartsAt
		}
		if in.UsageLimit != nil && *in.UsageLimit < cur.UsageCount {
			return fieldErr("usage_limit", "invalid", "The limit can't be below the uses so far.")
		}
		d, err := q.UpdateDiscount(ctx, discountsdb.UpdateDiscountParams{ID: id, Version: in.Version, Title: st.title, ValueType: st.valueType,
			Value: st.value, AppliesTo: st.appliesTo, Prerequisites: st.prerequisites, Shipping: st.shipping, CustomerEligibility: st.eligibility,
			MinRequirement: st.minReq, CombinesWith: st.combo, UsageLimit: in.UsageLimit, OncePerCustomer: in.OncePerCustomer,
			StartsAt: st.startsAt, EndsAt: st.endsAt})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrVersionConflict
		}
		if err != nil {
			return err
		}
		before, _ := view(cur, time.Now(), current(ctx).Currency)
		after, _ := view(d, time.Now(), current(ctx).Currency)
		if err := audit.Write(ctx, tx, audit.Entry{Action: "discount.updated", ResourceType: "discount", ResourceID: id.String(),
			Changes: audit.Diff(before, after)}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "discount.updated", outbox.Resource{Type: "discount", ID: id.String()}, nil)
	})
	if err != nil {
		return Discount{}, err
	}
	return s.Get(ctx, id)
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.DiscountsManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		n, err := q.DeleteDiscount(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "discount.deleted", ResourceType: "discount", ResourceID: id.String()}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "discount.deleted", outbox.Resource{Type: "discount", ID: id.String()}, nil)
	})
}

// SetActive activates (clears a past end date, starts now if scheduled) or
// deactivates (ends now) a discount, like Shopify's Activate/Deactivate.
func (s *Service) SetActive(ctx context.Context, id uuid.UUID, active bool) (Discount, error) {
	if err := authz.Require(ctx, authz.DiscountsManage); err != nil {
		return Discount{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		d, err := q.GetDiscountForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		now := time.Now()
		starts, ends := d.StartsAt, d.EndsAt
		if active {
			if starts.After(now) {
				starts = now
			}
			if ends != nil && !ends.After(now) {
				ends = nil
			}
		} else {
			if !starts.Before(now) {
				starts = now.Add(-time.Second)
			}
			ends = &now
		}
		if _, err := q.SetDiscountDates(ctx, discountsdb.SetDiscountDatesParams{ID: id, StartsAt: starts, EndsAt: ends}); err != nil {
			return err
		}
		action := map[bool]string{true: "discount.activated", false: "discount.deactivated"}[active]
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "discount", ResourceID: id.String()}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "discount.updated", outbox.Resource{Type: "discount", ID: id.String()}, nil)
	})
	if err != nil {
		return Discount{}, err
	}
	return s.Get(ctx, id)
}

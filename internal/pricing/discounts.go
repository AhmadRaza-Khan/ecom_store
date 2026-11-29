// Package pricing evaluates carts (specs 11, 16 §3). This file is the
// discount engine: pure functions over a cart snapshot and the store's
// candidate discounts. It picks the best valid combination for the customer
// and returns per-line allocations in exact minor units.
package pricing

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Class is what a discount reduces: product lines, the order subtotal, or shipping.
type Class string

const (
	ClassProduct  Class = "product"
	ClassOrder    Class = "order"
	ClassShipping Class = "shipping"
	// ClassBundle is the rounding that makes a bundle's component lines add
	// up to the bundle's price exactly (specs-v2/51); not a discount.
	ClassBundle Class = "bundle"
)

// Code validation reasons (specs 16 §3); translated by the storefront.
const (
	ReasonNotFound            = "not_found"
	ReasonExpired             = "expired"
	ReasonNotStarted          = "not_started"
	ReasonUsageLimitReached   = "usage_limit_reached"
	ReasonMinimumNotMet       = "minimum_not_met"
	ReasonNotEligibleCustomer = "not_eligible_customer"
	ReasonNotCombinable       = "not_combinable"
	ReasonNotApplicable       = "not_applicable_to_cart"
)

// Selection picks lines (Sooquna "applies to": all, products, variants, collections).
type Selection struct {
	All              bool        `json:"all"`
	ProductIDs       []uuid.UUID `json:"product_ids,omitempty"`
	VariantIDs       []uuid.UUID `json:"variant_ids,omitempty"`
	CollectionIDs    []uuid.UUID `json:"collection_ids,omitempty"`
	ExcludeSaleItems bool        `json:"exclude_sale_items,omitempty"` // lines with a compare-at price above the price
	OncePerOrder     bool        `json:"once_per_order,omitempty"`     // fixed amount: once for the order, not per item
}

func (s Selection) Matches(l Line) bool {
	if s.ExcludeSaleItems && l.CompareAtPrice > l.UnitPrice {
		return false
	}
	if s.All {
		return true
	}
	if slices.Contains(s.ProductIDs, l.ProductID) || slices.Contains(s.VariantIDs, l.VariantID) {
		return true
	}
	for _, c := range l.CollectionIDs {
		if slices.Contains(s.CollectionIDs, c) {
			return true
		}
	}
	return false
}

// Value is how much a discount takes off.
type Value struct {
	Type  string `json:"type"`  // percentage | fixed_amount | free
	Value int64  `json:"value"` // percentage: hundredths of a percent (1050 = 10.5%); fixed: minor units
}

type Requirement struct {
	Type     string `json:"type"` // none | amount | quantity
	Amount   int64  `json:"amount,omitempty"`
	Quantity int64  `json:"quantity,omitempty"`
}

// BXGY is "buy X get Y".
type BXGY struct {
	Buy struct {
		Type     string    `json:"type"` // quantity | amount
		Quantity int64     `json:"quantity,omitempty"`
		Amount   int64     `json:"amount,omitempty"`
		Items    Selection `json:"items"`
	} `json:"buy"`
	Get struct {
		Quantity int64     `json:"quantity"`
		Items    Selection `json:"items"`
		Value    Value     `json:"value"` // percentage or free
	} `json:"get"`
	MaxUsesPerOrder int64 `json:"max_uses_per_order,omitempty"` // 0 = unlimited
}

// FreeShipping limits a shipping discount.
type FreeShipping struct {
	Countries []string `json:"countries,omitempty"` // empty = all countries
	MaxRate   *int64   `json:"max_rate,omitempty"`  // exclude shipping rates above this amount
}

type CombinesWith struct {
	Product  bool `json:"product"`
	Order    bool `json:"order"`
	Shipping bool `json:"shipping"`
}

func (c CombinesWith) allows(cl Class) bool {
	switch cl {
	case ClassProduct:
		return c.Product
	case ClassOrder:
		return c.Order
	case ClassShipping:
		return c.Shipping
	case ClassBundle:
		return false // bundle rounding isn't a discount: it never combines
	}
	return false
}

// Discount is one candidate (already checked for dates, usage limits and
// customer eligibility by the caller, which has the database).
type Discount struct {
	ID           uuid.UUID    `json:"id"`
	Title        string       `json:"title"`
	Code         string       `json:"code,omitempty"` // the code the customer entered; "" for automatic discounts
	Type         string       `json:"type"`           // product | order | bxgy | shipping
	Value        Value        `json:"value"`
	AppliesTo    Selection    `json:"applies_to"`
	BXGY         *BXGY        `json:"bxgy,omitempty"`
	Shipping     FreeShipping `json:"shipping"`
	Requirement  Requirement  `json:"min_requirement"`
	CombinesWith CombinesWith `json:"combines_with"`
	CreatedAt    time.Time    `json:"created_at"`
}

// Class: buy X get Y reduces product lines.
func (d Discount) Class() Class {
	switch d.Type {
	case "order":
		return ClassOrder
	case "shipping":
		return ClassShipping
	}
	return ClassProduct
}

// Line is a cart line: amounts in minor units.
type Line struct {
	Key            string      `json:"key"`
	ProductID      uuid.UUID   `json:"product_id"`
	VariantID      uuid.UUID   `json:"variant_id"`
	CollectionIDs  []uuid.UUID `json:"collection_ids,omitempty"`
	Quantity       int64       `json:"quantity"`
	UnitPrice      int64       `json:"unit_price"`
	CompareAtPrice int64       `json:"compare_at_price,omitempty"`
}

func (l Line) total() int64 { return l.Quantity * l.UnitPrice }

type ShippingLine struct {
	Key     string `json:"key"`
	Amount  int64  `json:"amount"`
	Country string `json:"country"`
}

type Cart struct {
	Currency string         `json:"currency"`
	Lines    []Line         `json:"lines"`
	Shipping []ShippingLine `json:"shipping"`
}

type Allocation struct {
	DiscountID uuid.UUID `json:"discount_id"`
	Amount     int64     `json:"amount"`
}

// Application is a discount that applies to the cart (Sooquna
// "discount application").
type Application struct {
	DiscountID uuid.UUID `json:"discount_id"`
	Title      string    `json:"title"`
	Code       string    `json:"code,omitempty"`
	Type       string    `json:"type"`
	Class      Class     `json:"class"`
	Value      Value     `json:"value"`
	Amount     int64     `json:"amount"`
}

type Rejection struct {
	DiscountID uuid.UUID `json:"discount_id"`
	Code       string    `json:"code"`
	Reason     string    `json:"reason"`
}

type Result struct {
	Applications []Application  `json:"applications"`
	Lines        [][]Allocation `json:"lines"`    // per cart line
	Shipping     [][]Allocation `json:"shipping"` // per shipping line
	Total        int64          `json:"total"`
	Rejected     []Rejection    `json:"rejected"`
}

// ---------- amounts ----------

// percentOf is amount × bps / 10000 rounded half up (bps: hundredths of a percent).
func percentOf(amount, bps int64) int64 {
	return (amount*bps + 5000) / 10000
}

// spread splits total over weights by largest remainder; shares never
// exceed their weight.
func spread(total int64, weights []int64) []int64 {
	out := make([]int64, len(weights))
	var sum int64
	for _, w := range weights {
		sum += w
	}
	if total <= 0 || sum <= 0 {
		return out
	}
	total = min(total, sum)
	type rem struct {
		i int
		r int64
	}
	rems := make([]rem, 0, len(weights))
	var given int64
	for i, w := range weights {
		// total*w fits: totals are minor units well below 2^31 in practice; use
		// 128-bit-safe split via quotient/remainder.
		q := mulDiv(total, w, sum)
		out[i] = q.q
		given += q.q
		rems = append(rems, rem{i, q.r})
	}
	sort.SliceStable(rems, func(a, b int) bool { return rems[a].r > rems[b].r })
	for j := 0; given < total && j < len(rems); j++ {
		if out[rems[j].i] < weights[rems[j].i] {
			out[rems[j].i]++
			given++
		}
	}
	return out
}

type qr struct{ q, r int64 }

// mulDiv computes a*b/c with the remainder, without overflow for the
// magnitudes of money amounts (a, b < 2^40).
func mulDiv(a, b, c int64) qr {
	hi := a / c
	lo := a % c
	// a*b/c = hi*b + lo*b/c
	q := hi*b + (lo*b)/c
	r := (lo * b) % c
	return qr{q, r}
}

// ---------- evaluation ----------

type state struct {
	lines    []int64 // remaining amount per line
	shipping []int64
	allocL   [][]Allocation
	allocS   [][]Allocation
}

func newState(c Cart) *state {
	s := &state{lines: make([]int64, len(c.Lines)), shipping: make([]int64, len(c.Shipping)),
		allocL: make([][]Allocation, len(c.Lines)), allocS: make([][]Allocation, len(c.Shipping))}
	for i, l := range c.Lines {
		s.lines[i] = l.total()
	}
	for i, sh := range c.Shipping {
		s.shipping[i] = sh.Amount
	}
	return s
}

func (s *state) takeLine(i int, id uuid.UUID, amount int64) int64 {
	amount = min(amount, s.lines[i])
	if amount <= 0 {
		return 0
	}
	s.lines[i] -= amount
	s.allocL[i] = append(s.allocL[i], Allocation{DiscountID: id, Amount: amount})
	return amount
}

// meetsMinimum checks the minimum purchase requirement on the original
// cart: entitled lines for product discounts, the whole cart otherwise.
func meetsMinimum(d Discount, c Cart) bool {
	var amount, qty int64
	for _, l := range c.Lines {
		if d.Type == "product" && !d.AppliesTo.Matches(l) {
			continue
		}
		amount += l.total()
		qty += l.Quantity
	}
	switch d.Requirement.Type {
	case "amount":
		return amount >= d.Requirement.Amount
	case "quantity":
		return qty >= d.Requirement.Quantity
	}
	return true
}

// apply applies one discount to the state and returns the amount saved.
func apply(d Discount, c Cart, s *state) int64 {
	switch d.Type {
	case "product":
		return applyProduct(d, c, s)
	case "order":
		return applyOrder(d, s)
	case "bxgy":
		return applyBXGY(d, c, s)
	case "shipping":
		return applyShipping(d, c, s)
	}
	return 0
}

func applyProduct(d Discount, c Cart, s *state) int64 {
	var saved int64
	var eligible []int
	for i, l := range c.Lines {
		if d.AppliesTo.Matches(l) {
			eligible = append(eligible, i)
		}
	}
	switch {
	case d.Value.Type == "percentage":
		for _, i := range eligible {
			saved += s.takeLine(i, d.ID, percentOf(c.Lines[i].total(), d.Value.Value))
		}
	case d.Value.Type == "fixed_amount" && d.AppliesTo.OncePerOrder:
		weights := make([]int64, len(eligible))
		for j, i := range eligible {
			weights[j] = s.lines[i]
		}
		for j, amt := range spread(d.Value.Value, weights) {
			saved += s.takeLine(eligible[j], d.ID, amt)
		}
	case d.Value.Type == "fixed_amount":
		for _, i := range eligible {
			saved += s.takeLine(i, d.ID, d.Value.Value*c.Lines[i].Quantity)
		}
	}
	return saved
}

func applyOrder(d Discount, s *state) int64 {
	var base int64
	for _, r := range s.lines {
		base += r
	}
	var total int64
	switch d.Value.Type {
	case "percentage":
		total = percentOf(base, d.Value.Value)
	case "fixed_amount":
		total = d.Value.Value
	}
	weights := slices.Clone(s.lines)
	var saved int64
	for i, amt := range spread(total, weights) {
		saved += s.takeLine(i, d.ID, amt)
	}
	return saved
}

type unit struct {
	line  int
	price int64
}

func applyBXGY(d Discount, c Cart, s *state) int64 {
	b := d.BXGY
	if b == nil || b.Get.Quantity <= 0 {
		return 0
	}
	// Units, cheapest first: customers get the cheapest qualifying items.
	var gets, buys []unit
	for i, l := range c.Lines {
		for range l.Quantity {
			if b.Get.Items.Matches(l) {
				gets = append(gets, unit{i, l.UnitPrice})
			}
			if b.Buy.Items.Matches(l) {
				buys = append(buys, unit{i, l.UnitPrice})
			}
		}
	}
	sort.SliceStable(gets, func(a, z int) bool { return gets[a].price < gets[z].price })
	sort.SliceStable(buys, func(a, z int) bool { return buys[a].price > buys[z].price })
	// usedLine[line] counts units of a line already taken (as buy or get).
	usedLine := map[int]int64{}
	free := func(u unit) bool { return usedLine[u.line] < c.Lines[u.line].Quantity }
	take := func(list []unit, n int64, skip map[int]int64) ([]unit, bool) {
		var out []unit
		local := map[int]int64{}
		for _, u := range list {
			if int64(len(out)) == n {
				break
			}
			if usedLine[u.line]+local[u.line]+skip[u.line] < c.Lines[u.line].Quantity {
				out = append(out, u)
				local[u.line]++
			}
		}
		return out, int64(len(out)) == n
	}
	var discounted []unit
	uses := int64(0)
	for b.MaxUsesPerOrder == 0 || uses < b.MaxUsesPerOrder {
		got, ok := take(gets, b.Get.Quantity, nil)
		if !ok {
			break
		}
		reserved := map[int]int64{}
		for _, u := range got {
			reserved[u.line]++
		}
		if b.Buy.Type == "amount" {
			// Spend on buy items (excluding the items being given) must reach the amount.
			var spent int64
			for _, u := range buys {
				if free(u) {
					spent += u.price
				}
			}
			for _, u := range got {
				if b.Buy.Items.Matches(c.Lines[u.line]) {
					spent -= u.price
				}
			}
			if spent < b.Buy.Amount*(uses+1) {
				break
			}
		} else {
			paid, ok := take(buys, b.Buy.Quantity, reserved)
			if !ok {
				break
			}
			for _, u := range paid {
				usedLine[u.line]++
			}
		}
		for _, u := range got {
			usedLine[u.line]++
		}
		discounted = append(discounted, got...)
		uses++
	}
	pct := int64(10000)
	if b.Get.Value.Type == "percentage" {
		pct = b.Get.Value.Value
	}
	var saved int64
	for _, u := range discounted {
		saved += s.takeLine(u.line, d.ID, percentOf(u.price, pct))
	}
	return saved
}

func applyShipping(d Discount, c Cart, s *state) int64 {
	var saved int64
	for i, sh := range c.Shipping {
		if len(d.Shipping.Countries) > 0 && !slices.ContainsFunc(d.Shipping.Countries, func(x string) bool { return strings.EqualFold(x, sh.Country) }) {
			continue
		}
		if d.Shipping.MaxRate != nil && sh.Amount > *d.Shipping.MaxRate {
			continue
		}
		amt := s.shipping[i]
		if amt <= 0 {
			continue
		}
		s.shipping[i] = 0
		s.allocS[i] = append(s.allocS[i], Allocation{DiscountID: d.ID, Amount: amt})
		saved += amt
	}
	return saved
}

// compatible: every pair must allow each other's class.
func compatible(a, b Discount) bool {
	return a.CombinesWith.allows(b.Class()) && b.CombinesWith.allows(a.Class())
}

var classOrder = map[Class]int{ClassProduct: 0, ClassOrder: 1, ClassShipping: 2}

// run applies a set of discounts in the canonical order (products, then the
// order, then shipping; earliest created first) and returns the state and
// the savings per discount.
func run(set []Discount, c Cart) (*state, []int64) {
	order := slices.Clone(set)
	sort.SliceStable(order, func(a, b int) bool {
		if classOrder[order[a].Class()] != classOrder[order[b].Class()] {
			return classOrder[order[a].Class()] < classOrder[order[b].Class()]
		}
		return earlier(order[a], order[b])
	})
	s := newState(c)
	saved := make([]int64, len(set))
	for _, d := range order {
		amt := apply(d, c, s)
		saved[slices.IndexFunc(set, func(x Discount) bool { return x.ID == d.ID })] = amt
	}
	return s, saved
}

func earlier(a, b Discount) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID.String() < b.ID.String()
}

// maxExhaustive bounds the subset search (2^12 = 4096 combinations); beyond
// it a greedy pass is used.
const maxExhaustive = 12

// Evaluate picks the best valid combination of candidate discounts for the
// cart: the most total savings, ties broken by the earliest-created
// discounts (specs 16 §2).
func Evaluate(c Cart, candidates []Discount) Result {
	res := Result{Applications: []Application{}, Rejected: []Rejection{}}
	reject := func(d Discount, reason string) {
		if d.Code != "" { // automatic discounts that don't apply are silent
			res.Rejected = append(res.Rejected, Rejection{DiscountID: d.ID, Code: d.Code, Reason: reason})
		}
	}
	// 1. Each on its own: minimum met and something to take off.
	var valid []Discount
	alone := map[uuid.UUID]int64{}
	for _, d := range candidates {
		if !meetsMinimum(d, c) {
			reject(d, ReasonMinimumNotMet)
			continue
		}
		_, saved := run([]Discount{d}, c)
		if saved[0] <= 0 {
			reject(d, ReasonNotApplicable)
			continue
		}
		alone[d.ID] = saved[0]
		valid = append(valid, d)
	}
	sort.SliceStable(valid, func(a, b int) bool { return earlier(valid[a], valid[b]) })

	// 2. Best combination.
	var best []Discount
	var bestTotal int64 = -1
	consider := func(set []Discount) {
		_, saved := run(set, c)
		var total int64
		for _, v := range saved {
			total += v
		}
		if total > bestTotal || total == bestTotal && earlierSet(set, best) {
			best, bestTotal = slices.Clone(set), total
		}
	}
	if len(valid) <= maxExhaustive {
		n := len(valid)
		for mask := 0; mask < 1<<n; mask++ {
			var set []Discount
			ok := true
			for i := 0; i < n && ok; i++ {
				if mask&(1<<i) == 0 {
					continue
				}
				for _, other := range set {
					if !compatible(other, valid[i]) {
						ok = false
						break
					}
				}
				set = append(set, valid[i])
			}
			if ok {
				consider(set)
			}
		}
	} else {
		greedy := slices.Clone(valid)
		sort.SliceStable(greedy, func(a, b int) bool { return alone[greedy[a].ID] > alone[greedy[b].ID] })
		var set []Discount
		for _, d := range greedy {
			if slices.IndexFunc(set, func(o Discount) bool { return !compatible(o, d) }) >= 0 {
				continue
			}
			set = append(set, d)
		}
		consider(set)
	}

	// 3. Results.
	s, saved := run(best, c)
	chosen := map[uuid.UUID]bool{}
	for i, d := range best {
		if saved[i] <= 0 {
			continue
		}
		chosen[d.ID] = true
		res.Applications = append(res.Applications, Application{DiscountID: d.ID, Title: d.Title, Code: d.Code, Type: d.Type,
			Class: d.Class(), Value: d.Value, Amount: saved[i]})
		res.Total += saved[i]
	}
	sort.SliceStable(res.Applications, func(a, b int) bool {
		return classOrder[res.Applications[a].Class] < classOrder[res.Applications[b].Class]
	})
	for _, d := range valid {
		if !chosen[d.ID] {
			reject(d, ReasonNotCombinable)
		}
	}
	res.Lines, res.Shipping = s.allocL, s.allocS
	for i := range res.Lines {
		if res.Lines[i] == nil {
			res.Lines[i] = []Allocation{}
		}
	}
	for i := range res.Shipping {
		if res.Shipping[i] == nil {
			res.Shipping[i] = []Allocation{}
		}
	}
	return res
}

// earlierSet: for equal savings, prefer the set whose discounts were created
// first (compared in creation order), then the smaller set.
func earlierSet(a, b []Discount) bool {
	if b == nil {
		return true
	}
	for i := 0; i < min(len(a), len(b)); i++ {
		if a[i].ID != b[i].ID {
			return earlier(a[i], b[i])
		}
	}
	return len(a) < len(b)
}

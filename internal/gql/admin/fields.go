package admin

import (
	"context"
	"encoding/json"
	"html"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/gql"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// Object fields that need more than the loaded row.

var tagRe = regexp.MustCompile(`<[^>]*>`)

func plainText(h string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(h, " "))), " ")
}

// ---------- products ----------

func (r *Resolver) onlineStoreURL(ctx context.Context, p *Product) *string {
	if p.PublishedAt == nil || p.status != "active" || r.StorefrontURL == nil {
		return nil
	}
	sc := current(ctx)
	u := storelinks.For(sc, r.StorefrontURL(sc.Handle)).Product(p.Handle)
	return &u
}

func (r *Resolver) onlyDefault(ctx context.Context, p *Product) (bool, error) {
	vs, err := one(ctx, ld(ctx).variantsOf, p.UUID)
	return len(vs) == 1 && vs[0].Title == "Default Title", err
}

func (r *Resolver) totalInventory(ctx context.Context, p *Product) (int, error) {
	vs, err := one(ctx, ld(ctx).variantsOf, p.UUID)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, v := range vs {
		n, err := r.variantQuantity(ctx, v)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func (r *Resolver) priceRange(ctx context.Context, p *Product) (*ProductPriceRange, error) {
	vs, err := one(ctx, ld(ctx).variantsOf, p.UUID)
	if err != nil {
		return nil, err
	}
	cur := current(ctx).Currency
	out := &ProductPriceRange{MinVariantPrice: &MoneyV2{Amount: dec(0, cur), CurrencyCode: cur}, MaxVariantPrice: &MoneyV2{Amount: dec(0, cur), CurrencyCode: cur}}
	var lo, hi *float64
	for _, v := range vs {
		f := parseAmount(v.Price)
		if lo == nil || f < *lo {
			lo, out.MinVariantPrice = &f, &MoneyV2{Amount: v.Price, CurrencyCode: cur}
		}
		if hi == nil || f > *hi {
			hi, out.MaxVariantPrice = &f, &MoneyV2{Amount: v.Price, CurrencyCode: cur}
		}
	}
	return out, nil
}

func parseAmount(s string) float64 {
	var f float64
	_ = json.Unmarshal([]byte(s), &f)
	return f
}

func (r *Resolver) productVariants(ctx context.Context, p *Product, first *int, after *string, last *int, before *string) (*ProductVariantConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	vs, err := one(ctx, ld(ctx).variantsOf, p.UUID)
	if err != nil {
		return nil, err
	}
	items, cursors, info := gql.Slice(vs, func(v *ProductVariant) uuid.UUID { return v.UUID }, pg)
	return variantConn(items, cursors, info), nil
}

func (r *Resolver) productMedia(ctx context.Context, p *Product, first *int, after *string, last *int, before *string) (*MediaConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	ms, err := one(ctx, ld(ctx).mediaOf, p.UUID)
	if err != nil {
		return nil, err
	}
	items, cursors, info := gql.Slice(ms, func(m *Media) uuid.UUID { return idOfGID(m.ID) }, pg)
	return mediaConn(items, cursors, info), nil
}

func (r *Resolver) featuredMedia(ctx context.Context, p *Product) (*Media, error) {
	ms, err := one(ctx, ld(ctx).mediaOf, p.UUID)
	if err != nil || len(ms) == 0 {
		return nil, err
	}
	return ms[0], nil
}

func (r *Resolver) productCollections(ctx context.Context, p *Product, first *int, after *string, last *int, before *string) (*CollectionConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	cs, err := one(ctx, ld(ctx).collsOf, p.UUID)
	if err != nil {
		return nil, err
	}
	items, cursors, info := gql.Slice(cs, func(c *Collection) uuid.UUID { return c.UUID }, pg)
	return collectionConn(items, cursors, info), nil
}

// ---------- variants ----------

func (r *Resolver) variantQuantity(ctx context.Context, v *ProductVariant) (int, error) {
	if v.itemID == nil {
		return 0, nil
	}
	levels, err := one(ctx, ld(ctx).levelsOf, *v.itemID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range levels {
		n += l.Available
	}
	return n, nil
}

func (r *Resolver) selectedOptions(ctx context.Context, v *ProductVariant) ([]*SelectedOption, error) {
	opts, err := one(ctx, ld(ctx).optionsOf, v.productID)
	if err != nil {
		return nil, err
	}
	out := []*SelectedOption{}
	for i, val := range v.options {
		name := "Title"
		if i < len(opts) {
			name = opts[i].Name
		}
		out = append(out, &SelectedOption{Name: name, Value: val})
	}
	return out, nil
}

func (r *Resolver) variantImage(ctx context.Context, v *ProductVariant) (*Image, error) {
	if v.imageMediaID == nil {
		return nil, nil
	}
	m, err := one(ctx, ld(ctx).media, *v.imageMediaID)
	if err != nil || m == nil {
		return nil, err
	}
	return m.Preview, nil
}

func (r *Resolver) variantProduct(ctx context.Context, v *ProductVariant) (*Product, error) {
	return one(ctx, ld(ctx).product, v.productID)
}

func (r *Resolver) variantItem(ctx context.Context, v *ProductVariant) (*InventoryItem, error) {
	if v.itemID == nil {
		return nil, nil
	}
	return one(ctx, ld(ctx).item, *v.itemID)
}

func (i *InventoryItem) unitCost() *MoneyV2 {
	if i.cost == nil {
		return nil
	}
	return moneyV2(*i.cost, i.currency)
}

func (r *Resolver) inventoryLevels(ctx context.Context, i *InventoryItem, first *int, after *string, last *int, before *string) (*InventoryLevelConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	ls, err := one(ctx, ld(ctx).levelsOf, i.UUID)
	if err != nil {
		return nil, err
	}
	items, cursors, info := gql.Slice(ls, func(l *InventoryLevel) uuid.UUID { return l.locationID }, pg)
	return levelConn(items, cursors, info), nil
}

// ---------- collections ----------

func (c *Collection) ruleSet() *CollectionRuleSet {
	if c.Kind != "smart" {
		return nil
	}
	out := &CollectionRuleSet{AppliedDisjunctively: c.disjunctive, Rules: []*CollectionRule{}}
	_ = json.Unmarshal(c.rules, &out.Rules)
	return out
}

func (r *Resolver) collectionImage(ctx context.Context, c *Collection) (*Image, error) {
	if c.imageAssetID == nil {
		return nil, nil
	}
	var img *Image
	err := r.read(ctx, "", func(tx dbTx) error {
		views, err := r.Media.Views(ctx, tx, []uuid.UUID{*c.imageAssetID})
		if a, ok := views[*c.imageAssetID]; ok {
			img = previewImage(a, c.Title)
		}
		return err
	})
	return img, err
}

// ---------- customers ----------

func (c *Customer) displayName() string {
	n := strings.TrimSpace(deref(c.FirstName) + " " + deref(c.LastName))
	if n != "" {
		return n
	}
	if c.Email != nil {
		return *c.Email
	}
	if c.Phone != nil {
		return *c.Phone
	}
	return "Customer"
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (r *Resolver) addresses(ctx context.Context, c *Customer) ([]*MailingAddress, error) {
	as, err := one(ctx, ld(ctx).addressesOf, c.UUID)
	out := make([]*MailingAddress, len(as))
	for i, a := range as {
		m := a.MailingAddress
		out[i] = &m
	}
	return out, err
}

func (r *Resolver) defaultAddress(ctx context.Context, c *Customer) (*MailingAddress, error) {
	as, err := one(ctx, ld(ctx).addressesOf, c.UUID)
	for _, a := range as {
		if a.isDefault {
			m := a.MailingAddress
			return &m, err
		}
	}
	if len(as) > 0 {
		m := as[0].MailingAddress
		return &m, err
	}
	return nil, err
}

// ---------- orders ----------

func (o *Order) outstanding() int64 {
	if o.State == "cancelled" {
		return 0
	}
	return max(o.total-o.received, 0)
}

func (r *Resolver) orderCustomer(ctx context.Context, o *Order) (*Customer, error) {
	if o.customerID == nil {
		return nil, nil
	}
	return one(ctx, ld(ctx).customer, *o.customerID)
}

func (r *Resolver) lineItems(ctx context.Context, o *Order, first *int, after *string, last *int, before *string) (*LineItemConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	ls, err := one(ctx, ld(ctx).linesOf, o.UUID)
	if err != nil {
		return nil, err
	}
	items, cursors, info := gql.Slice(ls, func(l *LineItem) uuid.UUID { return l.UUID }, pg)
	return lineConn(items, cursors, info), nil
}

func (l *LineItem) name() string {
	if l.VariantTitle != nil && *l.VariantTitle != "" && *l.VariantTitle != "Default Title" {
		return l.Title + " - " + *l.VariantTitle
	}
	return l.Title
}

func (l *LineItem) discountedUnit() *MoneyV2 {
	if l.Quantity == 0 {
		return moneyV2(l.price, l.currency)
	}
	return moneyV2(l.price-l.discount/int64(l.Quantity), l.currency)
}

func (l *LineItem) imageObj() *Image {
	if l.image == nil {
		return nil
	}
	return &Image{URL: *l.image, AltText: &l.Title}
}

func (r *Resolver) lineProduct(ctx context.Context, l *LineItem) (*Product, error) {
	if l.productID == nil {
		return nil, nil
	}
	return one(ctx, ld(ctx).product, *l.productID)
}

func (r *Resolver) lineVariant(ctx context.Context, l *LineItem) (*ProductVariant, error) {
	if l.variantID == nil {
		return nil, nil
	}
	return one(ctx, ld(ctx).variant, *l.variantID)
}

// ---------- metafields ----------

func (r *Resolver) metafield(ctx context.Context, o owner, namespace, key string) (*Metafield, error) {
	ms, err := one(ctx, ld(ctx).metafieldsOf, o)
	for _, m := range ms {
		if m.Namespace == namespace && m.Key == key {
			return m, err
		}
	}
	return nil, err
}

func (r *Resolver) metafields(ctx context.Context, o owner, namespace *string, first *int, after *string, last *int, before *string) (*MetafieldConnection, error) {
	pg, err := gql.PageOf(first, after, last, before)
	if err != nil {
		return nil, err
	}
	ms, err := one(ctx, ld(ctx).metafieldsOf, o)
	if err != nil {
		return nil, err
	}
	if namespace != nil {
		var kept []*Metafield
		for _, m := range ms {
			if m.Namespace == *namespace {
				kept = append(kept, m)
			}
		}
		ms = kept
	}
	items, cursors, info := gql.Slice(ms, func(m *Metafield) uuid.UUID { return idOfGID(m.ID) }, pg)
	return metafieldConn(items, cursors, info), nil
}

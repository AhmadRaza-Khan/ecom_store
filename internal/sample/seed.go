package sample

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/sample/art"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/factory"
)

type seeder struct {
	s        *Service
	ctx      context.Context
	sc       tenancy.StoreContext
	batch    uuid.UUID
	kind     string
	o        Options
	ds       Dataset
	g        *factory.Gen
	base     int // keeps emails, SKUs and barcodes apart between batches
	primary  string
	others   []string // the store's other languages (sample text is translated into each)
	location inventory.Location
	assets   map[string]uuid.UUID

	products    []seeded
	collections map[string]uuid.UUID
	customers   []buyer
	welcome     *discounts.Discount
	pages       map[string]uuid.UUID
	blog        uuid.UUID
}

type seeded struct {
	def      Product
	id       uuid.UUID
	variants []stocked
}

type stocked struct {
	id    uuid.UUID
	left  int
	price int64
}

type buyer struct {
	id     uuid.UUID
	email  string
	phone  string
	locale string
	addr   address.Address
}

// seed fills a batch. A retried job first clears what an earlier attempt
// added, so it never doubles up.
func (s *Service) seed(ctx context.Context, storeID, batch uuid.UUID, kind string, o Options) error {
	ctx, sc, err := s.workCtx(ctx, storeID)
	if err != nil {
		return err
	}
	if err := s.clear(ctx, batch, false); err != nil {
		return fmt.Errorf("sample data: clearing an earlier attempt: %w", err)
	}
	o = o.withDefaults()
	seed := o.Seed
	if seed == 0 {
		seed = binary.BigEndian.Uint64(batch[8:])
	}
	sd := &seeder{s: s, ctx: ctx, sc: sc, batch: batch, kind: kind, o: o, ds: For(o.Industry), g: factory.New(seed),
		base: int(seed % 9000), assets: map[string]uuid.UUID{}, collections: map[string]uuid.UUID{}, pages: map[string]uuid.UUID{}}
	steps := []struct {
		name string
		fn   func() error
	}{
		{"languages", sd.languages}, {"location", sd.pickLocation}, {"products", sd.addProducts}, {"collections", sd.addCollections},
		{"customers", sd.addCustomers}, {"discounts", sd.addDiscounts}, {"content", sd.addContent}, {"delivery", sd.addDelivery},
		{"orders", sd.addOrders}, {"finish", sd.finish},
	}
	for _, st := range steps {
		if err := st.fn(); err != nil {
			s.log.WarnContext(ctx, "sample data failed", slog.String("step", st.name), slog.Any("error", err))
			return fmt.Errorf("sample data %s: %w", st.name, err)
		}
	}
	s.purgeStorefront(ctx, storeID)
	return nil
}

func (sd *seeder) tx(fn func(tx db.TenantTx) error) error {
	return sd.s.tdb.WithStore(sd.ctx, sd.sc.ID, fn)
}

func (sd *seeder) record(typ string, list ...uuid.UUID) error {
	return sd.tx(func(tx db.TenantTx) error { return record(sd.ctx, tx, sd.batch, typ, list...) })
}

func (sd *seeder) text(t T) string { return t.In(sd.primary) }

// translate saves the store's other languages for one resource: values
// builds the fields in a language (keys as localize names them); a field
// with no translation (the same text as the source) isn't saved.
func (sd *seeder) translate(typ string, id uuid.UUID, values func(lang string) map[string]string) error {
	src := values(sd.primary)
	for _, l := range sd.others {
		v := values(l)
		for k, x := range v {
			if strings.TrimSpace(x) == "" || x == src[k] {
				delete(v, k)
			}
		}
		if len(v) == 0 {
			continue
		}
		if _, err := sd.s.localize.Put(sd.ctx, typ, id.String(), l, v); err != nil {
			return err
		}
	}
	return nil
}

func (sd *seeder) languages() error {
	sd.primary = sd.sc.PrimaryLocale
	if sd.primary == "" {
		sd.primary = "en"
	}
	v, err := sd.s.localize.Locales(sd.ctx)
	if err != nil {
		return err
	}
	for _, l := range v.Locales {
		if !l.Primary {
			sd.others = append(sd.others, l.Code)
		}
	}
	return nil
}

func (sd *seeder) pickLocation() error {
	locs, err := sd.s.inventory.Locations(sd.ctx)
	if err != nil {
		return err
	}
	for _, l := range locs {
		if l.Active && (l.FulfilsOnlineOrders || sd.location.ID == uuid.Nil) {
			sd.location = l
			if l.FulfilsOnlineOrders {
				break
			}
		}
	}
	if sd.location.ID == uuid.Nil {
		return errs.Conflict("no_location", "Add an active location before adding sample data.")
	}
	return nil
}

// ---------- pictures ----------

// picture imports the rendered picture once per store and returns its asset
// (uuid.Nil without a rasterizer: products then have no pictures).
func (sd *seeder) picture(kind, color, accent string) (uuid.UUID, error) {
	if sd.s.raster == nil || sd.o.NoImages {
		return uuid.Nil, nil
	}
	key := kind + color + accent
	if id, ok := sd.assets[key]; ok {
		return id, nil
	}
	jpg, err := sd.s.render(art.Spec{Kind: kind, Color: color, Accent: accent})
	if err != nil {
		return uuid.Nil, err
	}
	a, err := sd.s.media.ImportBytes(sd.ctx, "product_media", fmt.Sprintf("sample-%s-%s.jpg", kind, strings.TrimPrefix(color, "#")), jpg)
	if err != nil {
		return uuid.Nil, err
	}
	sd.assets[key] = a.ID
	return a.ID, sd.record("asset", a.ID)
}

// render rasterizes once per process (dev seeding makes many stores).
func (s *Service) render(spec art.Spec) ([]byte, error) {
	key := spec.Kind + spec.Color + spec.Accent
	s.rasterMu.Lock()
	jpg, ok := s.rasterOut[key]
	s.rasterMu.Unlock()
	if ok {
		return jpg, nil
	}
	jpg, err := s.raster(art.Render(spec))
	if err != nil {
		return nil, err
	}
	s.rasterMu.Lock()
	if len(s.rasterOut) < 500 {
		s.rasterOut[key] = jpg
	}
	s.rasterMu.Unlock()
	return jpg, nil
}

// ---------- products ----------

func (sd *seeder) addProducts() error {
	n := len(sd.ds.Products)
	if sd.o.Products > 0 {
		n = sd.o.Products
	}
	for _, def := range sd.ds.Products {
		if !def.Warranty.Empty() {
			if err := sd.recordDefinition("specs", "warranty", T{"Warranty", "الضمان"}, "single_line_text"); err != nil {
				return err
			}
			break
		}
	}
	for _, def := range sd.ds.Products {
		if !def.Specs.Empty() {
			if err := sd.recordDefinition("specs", "table", T{"Specifications", "المواصفات"}, "multi_line_text"); err != nil {
				return err
			}
			if err := sd.recordDefinition("specs", "in_box", T{"In the box", "محتويات العلبة"}, "multi_line_text"); err != nil {
				return err
			}
			break
		}
	}
	for _, def := range sd.ds.Products {
		if !def.Notes[1].Empty() {
			for i, key := range noteKeys {
				if err := sd.recordDefinition("fragrance", key, noteNames[i], "single_line_text"); err != nil {
					return err
				}
			}
			break
		}
	}
	for i := 0; i < n; i++ {
		def := sd.ds.Products[i%len(sd.ds.Products)]
		p, err := sd.addProduct(def, i, i/len(sd.ds.Products))
		if err != nil {
			return fmt.Errorf("%s: %w", def.Key, err)
		}
		sd.products = append(sd.products, p)
	}
	return nil
}

func (t T) Empty() bool { return t.EN == "" && t.AR == "" }

func (sd *seeder) addProduct(def Product, index, edition int) (seeded, error) {
	cur := sd.sc.Currency
	title := sd.text(def.Title)
	if edition > 0 {
		title = fmt.Sprintf("%s %d", title, edition+1)
	}
	in := catalog.ProductInput{Title: title, BodyHTML: sd.text(def.Body), Status: "active", ProductType: sd.text(def.Type), Vendor: def.Vendor,
		Published: ptr(true), Tags: append([]string{}, def.Tags...)}
	for _, o := range def.Options {
		oi := catalog.OptionInput{Name: sd.text(o.Name)}
		for _, v := range o.Values {
			ov := catalog.OptionValueInput{Value: sd.text(v.Name)}
			if v.Color != "" {
				ov.SwatchColor = ptr(v.Color)
			}
			oi.Values = append(oi.Values, ov)
		}
		in.Options = append(in.Options, oi)
	}
	combos := [][]int{{}}
	for _, o := range def.Options {
		var next [][]int
		for _, c := range combos {
			for j := range o.Values {
				next = append(next, append(slices.Clone(c), j))
			}
		}
		combos = next
	}
	price := Price(def.Price, cur)
	var compare *string
	if def.CompareAt > def.Price {
		compare = ptr(Decimal(Price(def.CompareAt, cur), cur))
	}
	stock := make([]int, len(combos))
	for vi, c := range combos {
		var names []string
		for oi, j := range c {
			names = append(names, sd.text(def.Options[oi].Values[j].Name))
		}
		stock[vi] = sd.stockFor(def.Stock, vi)
		sku := fmt.Sprintf("S%d-%s-%d", sd.base, strings.ToUpper(strings.ReplaceAll(def.Key, "-", "")), vi+1)
		if edition > 0 {
			sku = fmt.Sprintf("S%d-%s%d-%d", sd.base, strings.ToUpper(strings.ReplaceAll(def.Key, "-", "")), edition+1, vi+1)
		}
		in.Variants = append(in.Variants, catalog.VariantInput{Options: names, SKU: truncate(sku, 60),
			Barcode: factory.EAN13(sd.base*10_000_000 + index*100 + vi), Price: Decimal(price, cur), CompareAtPrice: compare,
			Weight: float64(max(def.Grams, 1)), WeightUnit: "g", Taxable: ptr(true), RequiresShipping: ptr(true), InventoryPolicy: "deny",
			InventoryTracked: ptr(true), InventoryQuantities: []catalog.InventoryQuantity{{LocationID: sd.location.ID, Available: stock[vi]}}})
	}
	p, err := sd.s.catalog.Create(sd.ctx, in)
	if err != nil {
		return seeded{}, err
	}
	if err := sd.record("product", p.ID); err != nil {
		return seeded{}, err
	}
	out := seeded{def: def, id: p.ID}

	// Pictures: one per colour (the colour option paints them), set on the
	// variants of that colour.
	colourOpt := -1
	for oi, o := range def.Options {
		if len(o.Values) > 0 && o.Values[0].Color != "" {
			colourOpt = oi
			break
		}
	}
	media := map[int]uuid.UUID{}
	if colourOpt >= 0 {
		for j, v := range def.Options[colourOpt].Values {
			mid, err := sd.attach(p.ID, def.Art, v.Color, title+" – "+sd.text(v.Name))
			if err != nil {
				return seeded{}, err
			}
			media[j] = mid
		}
	} else {
		c := def.Color
		if c == "" {
			c = "#c8a27a"
		}
		if _, err := sd.attach(p.ID, def.Art, c, title); err != nil {
			return seeded{}, err
		}
	}
	p, err = sd.s.catalog.Get(sd.ctx, p.ID)
	if err != nil {
		return seeded{}, err
	}
	if colourOpt >= 0 && len(media) > 0 && media[0] != uuid.Nil {
		upd := updateInput(p)
		for vi := range upd.Variants {
			if mid := media[combos[vi][colourOpt]]; mid != uuid.Nil {
				upd.Variants[vi].ImageMediaID = ptr(mid)
			}
		}
		if p, err = sd.s.catalog.Update(sd.ctx, p.ID, upd); err != nil {
			return seeded{}, err
		}
	}
	for vi, v := range p.Variants {
		out.variants = append(out.variants, stocked{id: v.ID, left: stock[min(vi, len(stock)-1)], price: price})
	}
	if !def.Warranty.Empty() {
		val, _ := json.Marshal(sd.text(def.Warranty))
		if _, err := sd.s.catalog.SetMetafields(sd.ctx, "product", p.ID, []catalog.MetafieldInput{{Namespace: "specs", Key: "warranty",
			Type: "single_line_text", Value: val}}); err != nil {
			return seeded{}, err
		}
	}
	var notes []catalog.MetafieldInput
	for key, v := range map[string]T{"table": def.Specs, "in_box": def.InBox} {
		if !v.Empty() {
			val, _ := json.Marshal(sd.text(v))
			notes = append(notes, catalog.MetafieldInput{Namespace: "specs", Key: key, Type: "multi_line_text", Value: val})
		}
	}
	for i, n := range def.Notes {
		if !n.Empty() {
			val, _ := json.Marshal(sd.text(n))
			notes = append(notes, catalog.MetafieldInput{Namespace: "fragrance", Key: noteKeys[i], Type: "single_line_text", Value: val})
		}
	}
	if len(notes) > 0 {
		if _, err := sd.s.catalog.SetMetafields(sd.ctx, "product", p.ID, notes); err != nil {
			return seeded{}, err
		}
	}
	return out, sd.translate("product", p.ID, func(l string) map[string]string {
		tr := map[string]string{"title": def.Title.In(l), "body_html": def.Body.In(l)}
		if edition > 0 {
			tr["title"] = fmt.Sprintf("%s %d", tr["title"], edition+1)
		}
		for oi, o := range def.Options {
			tr[fmt.Sprintf("option%d.name", oi+1)] = o.Name.In(l)
			for _, v := range o.Values {
				// Values are keyed by the source text.
				tr[fmt.Sprintf("option%d.value:%s", oi+1, sd.text(v.Name))] = v.Name.In(l)
			}
		}
		return tr
	})
}

func (sd *seeder) attach(productID uuid.UUID, kind, color, alt string) (uuid.UUID, error) {
	asset, err := sd.picture(kind, color, "")
	if err != nil || asset == uuid.Nil {
		return uuid.Nil, err
	}
	mv, err := sd.s.catalog.AttachMedia(sd.ctx, productID, catalog.MediaInput{AssetID: &asset, Alt: alt})
	return mv.ID, err
}

// stockFor: normal 12–100, low 1–4, out 0, mixed (every third variant out).
func (sd *seeder) stockFor(plan string, variant int) int {
	switch plan {
	case stockLow:
		return sd.g.Between(1, 4)
	case stockOut:
		return 0
	case stockMixed:
		if variant%3 == 2 {
			return 0
		}
	}
	return sd.g.Between(12, 100)
}

// updateInput restates a product for Update (variants keep their ids).
func updateInput(p catalog.Product) catalog.ProductInput {
	in := catalog.ProductInput{Title: p.Title, Handle: p.Handle, BodyHTML: p.BodyHTML, Status: p.Status, ProductType: p.ProductType, Vendor: p.Vendor,
		CategoryID: p.CategoryID, TemplateSuffix: p.TemplateSuffix, SEOTitle: p.SEOTitle, SEODescription: p.SEODescription, Published: ptr(p.Published),
		PublishAt: p.PublishAt, GiftCard: p.GiftCard, Tags: p.Tags, Version: p.Version}
	for _, o := range p.Options {
		in.Options = append(in.Options, catalog.OptionInput{Name: o.Name, Values: o.Values})
	}
	for _, v := range p.Variants {
		id := v.ID
		in.Variants = append(in.Variants, catalog.VariantInput{ID: &id, Options: v.Options, SKU: v.SKU, Barcode: v.Barcode, Price: v.Price,
			CompareAtPrice: v.CompareAtPrice, Taxable: ptr(v.Taxable), TaxCode: v.TaxCode, RequiresShipping: ptr(v.RequiresShipping),
			Weight: v.Weight, WeightUnit: v.WeightUnit, InventoryPolicy: v.InventoryPolicy, ImageMediaID: v.ImageMediaID, HSCode: v.HSCode,
			CountryOfOrigin: v.CountryOfOrigin})
	}
	return in
}

// Scent notes metafields (themes like Anbar show them on cards and product pages).
var (
	noteKeys  = [3]string{"top", "heart", "base"}
	noteNames = [3]T{{"Top notes", "المقدمة"}, {"Heart notes", "القلب"}, {"Base notes", "القاعدة"}}
)

// recordDefinition pins a product metafield (the warranty, scent notes) on
// product pages: created once; an existing definition is the merchant's and stays.
func (sd *seeder) recordDefinition(namespace, key string, name T, typ string) error {
	d, err := sd.s.catalog.CreateDefinition(sd.ctx, catalog.DefinitionInput{OwnerType: "product", Namespace: namespace, Key: key,
		Name: sd.text(name), Type: typ, StorefrontAccess: true})
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) && (e.Kind == errs.KindConflict || e.Kind == errs.KindInvalid) {
			return nil // already defined
		}
		return err
	}
	return sd.record("metafield_definition", d.ID)
}

// ---------- collections ----------

func (sd *seeder) addCollections() error {
	cur := sd.sc.Currency
	for _, c := range sd.ds.Collections {
		in := catalog.CollectionInput{Kind: "manual", Title: sd.text(c.Title), Handle: c.Key, BodyHTML: sd.text(c.Body), Published: ptr(true)}
		title := c.Title
		if c.UnderQAR > 0 {
			amount := strings.TrimRight(strings.TrimRight(Decimal(Price(c.UnderQAR, cur), cur), "0"), ".")
			in.Kind = "smart"
			in.Rules = []catalog.Rule{{Column: "price", Relation: "less_than", Condition: Decimal(Price(c.UnderQAR, cur), cur)}}
			under := T{"Under " + cur + " " + amount, "أقل من " + amount + " " + cur}
			title = under
			in.Title = sd.text(under)
		} else {
			for _, p := range sd.products {
				if slices.Contains(p.def.Collections, c.Key) || (c.Key == "new-arrivals" && p.def.New) {
					if !slices.Contains(in.ProductIDs, p.id) {
						in.ProductIDs = append(in.ProductIDs, p.id)
					}
				}
			}
		}
		img, err := sd.picture(c.Art, c.Color, "")
		if err != nil {
			return err
		}
		if img != uuid.Nil {
			in.ImageAssetID = &img
		}
		col, err := sd.s.catalog.CreateCollection(sd.ctx, in)
		if err != nil {
			return fmt.Errorf("%s: %w", c.Key, err)
		}
		sd.collections[c.Key] = col.ID
		if err := sd.record("collection", col.ID); err != nil {
			return err
		}
		body := c.Body
		if err := sd.translate("collection", col.ID, func(l string) map[string]string {
			return map[string]string{"title": title.In(l), "body_html": body.In(l)}
		}); err != nil {
			return err
		}
	}
	return nil
}

// ---------- customers ----------

var buyerCountries = []string{"QA", "AE", "SA"}

func (sd *seeder) addCustomers() error {
	home := sd.sc.Country
	known := slices.Contains(factory.AddressCountries, home)
	for i := 0; i < sd.o.Customers; i++ {
		p := sd.g.Person()
		country := factory.Pick(sd.g, buyerCountries)
		if known && sd.g.Chance(0.6) {
			country = home
		}
		locale := sd.primary
		if len(sd.others) > 0 && sd.g.Chance(0.4) {
			locale = factory.Pick(sd.g, sd.others)
		}
		arabic := strings.HasPrefix(locale, "ar")
		phone := factory.Phone(country, sd.base*10+i*7919)
		email := factory.Email(p, sd.base*1000+i+1)
		addr := sd.g.Address(country, p, phone, arabic)
		first, last := p.FirstName, p.LastName
		if arabic {
			first, last = p.FirstNameAr, p.LastNameAr
		}
		var tags []string
		if i%7 == 0 {
			tags = append(tags, "vip")
		}
		if i%9 == 4 {
			tags = append(tags, "wholesale")
		}
		consent := &customers.ConsentInput{State: "not_subscribed", OptInLevel: "unknown"}
		switch r := sd.g.Intn(10); {
		case r < 6:
			consent = &customers.ConsentInput{State: "subscribed", OptInLevel: "single_opt_in"}
		case r < 8:
			consent = &customers.ConsentInput{State: "unsubscribed", OptInLevel: "single_opt_in"}
		}
		c, err := sd.s.customers.Create(sd.ctx, customers.CustomerInput{Email: &email, Phone: &phone, FirstName: &first, LastName: &last,
			Locale: &locale, Tags: &tags, EmailMarketing: consent, Addresses: []customers.AddressInput{{Address: addr, Default: true}}, Source: "admin"})
		if err != nil {
			if skippable(err) {
				continue // e.g. the address or phone a store's rules refuse: fewer customers, not a failure
			}
			return err
		}
		if err := sd.record("customer", c.ID); err != nil {
			return err
		}
		sd.customers = append(sd.customers, buyer{id: c.ID, email: email, phone: phone, locale: locale, addr: addr})
	}
	return nil
}

// skippable errors leave one sample row out instead of failing the batch.
func skippable(err error) bool {
	var e *errs.Error
	return errors.As(err, &e) && (e.Kind == errs.KindInvalid || e.Kind == errs.KindConflict)
}

// ---------- discounts ----------

func (sd *seeder) addDiscounts() error {
	cur := sd.sc.Currency
	d, err := sd.s.discounts.Create(sd.ctx, discounts.Input{Title: "", Method: "code", Type: "order", Code: "WELCOME10", ValueType: "percentage",
		Value: "10", AppliesTo: discounts.Items{All: true}, CustomerEligibility: discounts.Eligibility{All: true},
		MinRequirement: discounts.MinRequirement{Type: "none"}, OncePerCustomer: true})
	switch {
	case err == nil:
		sd.welcome = &d
		if err := sd.record("discount", d.ID); err != nil {
			return err
		}
	case !skippable(err): // a WELCOME10 the merchant made stays theirs
		return err
	}
	over := Decimal(Price(sd.ds.FreeShipQAR, cur), cur)
	title := T{"Free shipping over " + cur + " " + strings.TrimSuffix(strings.TrimSuffix(over, ".00"), ".000"),
		"شحن مجاني للطلبات فوق " + strings.TrimSuffix(strings.TrimSuffix(over, ".00"), ".000") + " " + cur}
	f, err := sd.s.discounts.Create(sd.ctx, discounts.Input{Title: sd.text(title), Method: "automatic", Type: "shipping",
		AppliesTo: discounts.Items{All: true}, CustomerEligibility: discounts.Eligibility{All: true},
		MinRequirement: discounts.MinRequirement{Type: "amount", Amount: over}})
	if err != nil {
		if skippable(err) {
			return nil
		}
		return err
	}
	return sd.record("discount", f.ID)
}

// ---------- content ----------

func (sd *seeder) addContent() error {
	type pg struct {
		key    string
		title  T
		body   T
		footer bool
	}
	list := []pg{{"about", T{"About us", "من نحن"}, sd.ds.About, true}, {"faq", T{"FAQ", "الأسئلة الشائعة"}, sd.ds.FAQ, true}}
	if !sd.ds.SizeGuide.Empty() {
		list = append(list, pg{"size-guide", T{"Size guide", "دليل المقاسات"}, sd.ds.SizeGuide, true})
	}
	for _, p := range list {
		page, err := sd.s.content.SavePage(sd.ctx, nil, content.PageInput{Title: sd.text(p.title), Handle: p.key, BodyHTML: sd.text(p.body), Visible: true})
		if err != nil {
			return fmt.Errorf("page %s: %w", p.key, err)
		}
		sd.pages[p.key] = page.ID
		if err := sd.record("page", page.ID); err != nil {
			return err
		}
		if err := sd.translate("page", page.ID, func(l string) map[string]string {
			return map[string]string{"title": p.title.In(l), "body_html": p.body.In(l)}
		}); err != nil {
			return err
		}
	}
	blog, err := sd.s.content.SaveBlog(sd.ctx, nil, content.BlogInput{Title: sd.text(sd.ds.BlogTitle), Handle: "journal", Comments: "moderated"})
	if err != nil {
		return fmt.Errorf("blog: %w", err)
	}
	sd.blog = blog.ID
	if err := sd.record("blog", blog.ID); err != nil {
		return err
	}
	if err := sd.translate("blog", blog.ID, func(l string) map[string]string { return map[string]string{"title": sd.ds.BlogTitle.In(l)} }); err != nil {
		return err
	}
	for i, a := range sd.ds.Articles {
		in := content.ArticleInput{BlogID: blog.ID, Title: sd.text(a.Title), Author: sd.sc.Name, BodyHTML: sd.text(a.Body), SummaryHTML: sd.text(a.Summary),
			Tags: a.Tags, Visible: true, ImageAlt: sd.text(a.Title)}
		img, err := sd.picture(a.Art, a.Color, "")
		if err != nil {
			return err
		}
		if img != uuid.Nil {
			in.ImageAssetID = &img
		}
		in.PublishAt = nil
		art, err := sd.s.content.SaveArticle(sd.ctx, nil, in)
		if err != nil {
			return fmt.Errorf("article %d: %w", i, err)
		}
		if err := sd.record("article", art.ID); err != nil {
			return err
		}
		if err := sd.translate("article", art.ID, func(l string) map[string]string {
			return map[string]string{"title": a.Title.In(l), "body_html": a.Body.In(l), "summary_html": a.Summary.In(l), "image_alt": a.Title.In(l)}
		}); err != nil {
			return err
		}
	}
	return sd.addMenuItems()
}

// addMenuItems links the sample collections and pages from the main and
// footer menus; removal takes exactly these items out again.
func (sd *seeder) addMenuItems() error {
	menus, err := sd.s.content.Menus(sd.ctx)
	if err != nil {
		return err
	}
	item := func(title T, typ string, ref uuid.UUID, children ...content.MenuItem) content.MenuItem {
		it := content.MenuItem{ID: ids.New().String(), Title: sd.text(title), Type: typ, Items: children}
		if ref != uuid.Nil {
			it.Ref = ref.String()
		}
		if it.Items == nil {
			it.Items = []content.MenuItem{}
		}
		return it
	}
	var added []uuid.UUID
	for _, m := range menus {
		var extra []content.MenuItem
		switch m.Handle {
		case "main-menu":
			var shop []content.MenuItem
			for _, c := range sd.ds.Collections {
				if id, ok := sd.collections[c.Key]; ok {
					shop = append(shop, item(c.Title, "collection", id))
				}
			}
			if len(shop) > 0 {
				extra = append(extra, item(T{"Shop", "تسوق"}, "catalog", uuid.Nil, shop...))
			}
			extra = append(extra, item(sd.ds.BlogTitle, "blog", sd.blog), item(T{"About", "من نحن"}, "page", sd.pages["about"]))
		case "footer":
			extra = append(extra, item(T{"About us", "من نحن"}, "page", sd.pages["about"]), item(T{"FAQ", "الأسئلة الشائعة"}, "page", sd.pages["faq"]))
			if id, ok := sd.pages["size-guide"]; ok {
				extra = append(extra, item(T{"Size guide", "دليل المقاسات"}, "page", id))
			}
		default:
			continue
		}
		var walk func([]content.MenuItem)
		walk = func(items []content.MenuItem) {
			for _, it := range items {
				added = append(added, uuid.MustParse(it.ID))
				walk(it.Items)
			}
		}
		walk(extra)
		in := content.MenuInput{Version: m.Version, Handle: m.Handle, Title: m.Title, Items: append(stripResolved(m.Items), extra...)}
		if _, err := sd.s.content.SaveMenu(sd.ctx, &m.ID, in); err != nil {
			return fmt.Errorf("menu %s: %w", m.Handle, err)
		}
	}
	return sd.record("menu_item", added...)
}

// stripResolved drops read-only fields before saving items back.
func stripResolved(items []content.MenuItem) []content.MenuItem {
	out := make([]content.MenuItem, len(items))
	for i, it := range items {
		it.Href, it.Missing = "", false
		it.Items = stripResolved(it.Items)
		out[i] = it
	}
	return out
}

// ---------- grocery: pickup and local delivery ----------

// City centres for the sample local-delivery radius.
var centres = map[string][2]float64{"QA": {25.2854, 51.5310}, "AE": {25.2048, 55.2708}, "SA": {24.7136, 46.6753}, "KW": {29.3759, 47.9774},
	"BH": {26.2285, 50.5860}, "OM": {23.5880, 58.3829}}

func (sd *seeder) addDelivery() error {
	if sd.ds.Industry != "grocery" {
		return nil
	}
	loc := sd.location
	if !loc.PickupEnabled {
		ready := loc.PickupReadyTime
		if ready == "" {
			ready = "2h"
		}
		if _, err := sd.s.inventory.SetPickup(sd.ctx, loc.ID, inventory.PickupInput{Enabled: true, ReadyTime: ready,
			Instructions: sd.text(T{"Bring your order number. We'll bring it to your car.", "أحضر رقم طلبك وسنوصله إلى سيارتك."})}); err != nil {
			return err
		}
		if err := sd.record("pickup", loc.ID); err != nil {
			return err
		}
	}
	centre, ok := centres[sd.sc.Country]
	if !ok {
		return nil
	}
	v, err := sd.s.shipping.LocalDelivery(sd.ctx, loc.ID)
	if err != nil || v.Enabled {
		return err
	}
	cur := sd.sc.Currency
	radius, free := "15", Decimal(Price(sd.ds.FreeShipQAR, cur), cur)
	if _, err := sd.s.shipping.UpdateLocalDelivery(sd.ctx, loc.ID, shipping.LocalDeliveryInput{Enabled: true, Schedule: v.Schedule,
		Instructions: v.Instructions, Areas: []shipping.AreaInput{{Name: sd.text(T{"Within 15 km", "ضمن ١٥ كم"}), Kind: "radius", RadiusKm: &radius,
			Price: Decimal(Price(10, cur), cur), FreeOver: &free}},
		Latitude: &centre[0], Longitude: &centre[1], Version: v.Version}); err != nil {
		if skippable(err) {
			return nil
		}
		return err
	}
	return sd.record("local_delivery", loc.ID)
}

// ---------- orders ----------

// order plans, Sooquna's dashboard mix: fulfilled and delivered, waiting
// to ship, cash on delivery, refunds, cancellations and returns.
const (
	planDelivered = iota
	planUnfulfilled
	planCODPending
	planCODDelivered
	planPartialRefund
	planCancelled
	planReturned
)

var planShare = []struct {
	plan  int
	share float64
}{{planDelivered, 0.30}, {planUnfulfilled, 0.15}, {planCODPending, 0.15}, {planCODDelivered, 0.125}, {planPartialRefund, 0.10},
	{planCancelled, 0.10}, {planReturned, 0.075}}

var couriers = []string{"Aramex", "DHL Express", "SMSA", "Qatar Post"}

func (sd *seeder) addOrders() error {
	n := sd.o.Orders
	if n == 0 || len(sd.customers) == 0 || len(sd.products) == 0 {
		return nil
	}
	// When: spread over the period, oldest first (numbers follow time);
	// recent ones are the ones still waiting.
	now := time.Now()
	times := make([]time.Time, n)
	for i := range times {
		ago := time.Duration(math.Pow(sd.g.Rand().Float64(), 1.15) * float64(sd.o.Days) * float64(24*time.Hour))
		times[i] = now.Add(-ago - time.Duration(sd.g.Intn(3600))*time.Second)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	plans := make([]int, 0, n)
	for _, p := range planShare {
		for k := 0; k < int(math.Round(p.share*float64(n))); k++ {
			plans = append(plans, p.plan)
		}
	}
	for len(plans) < n {
		plans = append(plans, planDelivered)
	}
	plans = plans[:n]
	sd.g.Rand().Shuffle(len(plans), func(i, j int) { plans[i], plans[j] = plans[j], plans[i] })
	// Waiting orders are the newest; finished ones the older.
	sort.SliceStable(plans, func(i, j int) bool { return !waiting(plans[i]) && waiting(plans[j]) })

	cur := sd.sc.Currency
	freeOver := Price(sd.ds.FreeShipQAR, cur)
	for i := 0; i < n; i++ {
		b := sd.customers[sd.g.Intn(len(sd.customers))]
		lines, subtotal := sd.pickLines()
		if len(lines) == 0 {
			break // sold out
		}
		in := orders.SampleOrderInput{CustomerID: &b.id, Email: b.email, Phone: b.phone, Locale: b.locale, Lines: lines, ShippingAddress: &b.addr}
		if subtotal >= freeOver {
			in.Shipping = &orders.ShippingInput{Title: sd.text(T{"Free shipping", "شحن مجاني"}), Price: "0"}
		} else {
			in.Shipping = &orders.ShippingInput{Title: sd.text(T{"Standard delivery", "توصيل عادي"}), Price: Decimal(Price(sd.ds.Shipping, cur), cur)}
		}
		if sd.welcome != nil && sd.g.Chance(0.2) {
			in.Discount = &orders.DiscountInput{Type: "percentage", Value: "10", Title: "WELCOME10"}
			in.DiscountID, in.Code = &sd.welcome.ID, "WELCOME10"
		}
		plan := plans[i]
		switch plan {
		case planCODPending, planCODDelivered:
			in.PaymentMethod = "cod"
		case planCancelled:
			in.PaymentMethod, in.Paid = "cod", false
			if sd.g.Chance(0.5) {
				in.PaymentMethod, in.Paid = "card", true
			}
		default:
			in.PaymentMethod, in.Paid = "card", true
		}
		id, err := sd.s.orders.CreateSample(sd.ctx, in)
		if err != nil {
			if skippable(err) {
				sd.s.log.InfoContext(sd.ctx, "sample order skipped", slog.Any("error", err))
				continue
			}
			return err
		}
		if err := sd.record("order", id); err != nil {
			return err
		}
		if err := sd.progress(id, plan); err != nil {
			return fmt.Errorf("order %d: %w", i+1, err)
		}
		shift, err := sd.s.orders.BackdateSample(sd.ctx, id, times[i])
		if err != nil {
			return err
		}
		if err := sd.s.shiftPayments(sd.ctx, id, shift); err != nil {
			return err
		}
	}
	return nil
}

func waiting(plan int) bool { return plan == planUnfulfilled || plan == planCODPending }

// pickLines takes 1–3 in-stock variants of different products.
func (sd *seeder) pickLines() ([]orders.DraftLineInput, int64) {
	var out []orders.DraftLineInput
	var subtotal int64
	want := 1 + sd.g.Intn(3)
	used := map[int]bool{}
	for tries := 0; len(out) < want && tries < 40; tries++ {
		pi := sd.g.Intn(len(sd.products))
		if used[pi] {
			continue
		}
		p := &sd.products[pi]
		var avail []int
		for vi, v := range p.variants {
			if v.left > 0 {
				avail = append(avail, vi)
			}
		}
		if len(avail) == 0 {
			continue
		}
		v := &p.variants[avail[sd.g.Intn(len(avail))]]
		qty := 1
		if v.left > 3 && sd.g.Chance(0.2) {
			qty = 2
		}
		v.left -= qty
		used[pi] = true
		vid := v.id
		out = append(out, orders.DraftLineInput{VariantID: &vid, Quantity: int64(qty)})
		subtotal += v.price * int64(qty)
	}
	return out, subtotal
}

// progress moves an order along its plan with the real order actions.
func (sd *seeder) progress(id uuid.UUID, plan int) error {
	o := sd.s.orders
	fulfil := func() error {
		ord, err := o.Get(sd.ctx, id)
		if err != nil {
			return err
		}
		for _, fo := range ord.FulfillmentOrders {
			if fo.Status == "closed" || len(fo.Lines) == 0 {
				continue
			}
			ord, err = o.Fulfil(sd.ctx, id, orders.FulfilInput{FulfillmentOrderID: fo.ID, TrackingCompany: factory.Pick(sd.g, couriers),
				TrackingNumber: fmt.Sprintf("SMP%09d", sd.g.Intn(1_000_000_000))})
			if err != nil {
				return err
			}
		}
		for _, f := range ord.Fulfillments {
			delivered := "delivered"
			if _, err := o.UpdateFulfillment(sd.ctx, id, f.ID, orders.ShipmentInput{ShipmentStatus: &delivered}); err != nil {
				return err
			}
		}
		return nil
	}
	refundAll := func(note string, partial bool) error {
		ord, err := o.Get(sd.ctx, id)
		if err != nil {
			return err
		}
		var lines []orders.RefundLineInput
		for _, l := range ord.Lines {
			lines = append(lines, orders.RefundLineInput{LineID: l.ID, Quantity: l.Quantity})
			if partial {
				lines[0].Quantity = 1
				break
			}
		}
		_, err = o.CreateRefund(sd.ctx, id, orders.RefundInput{Lines: lines, Restock: true, Note: note, IdempotencyKey: "sample:" + id.String()})
		return err
	}
	switch plan {
	case planDelivered:
		return fulfil()
	case planCODDelivered:
		if err := fulfil(); err != nil {
			return err
		}
		return o.MarkSamplePaid(sd.ctx, id)
	case planPartialRefund:
		if err := fulfil(); err != nil {
			return err
		}
		return refundAll(sd.text(T{"One item arrived damaged.", "وصلت قطعة تالفة."}), true)
	case planReturned:
		if err := fulfil(); err != nil {
			return err
		}
		return refundAll(sd.text(T{"Returned by the customer.", "أرجعها العميل."}), false)
	case planCancelled:
		ord, err := o.Get(sd.ctx, id)
		if err != nil {
			return err
		}
		_, err = o.Cancel(sd.ctx, id, orders.CancelInput{Reason: "customer", Refund: ord.FinancialStatus == "paid", Restock: true})
		return err
	}
	return nil // unfulfilled, COD pending: as placed
}

// ---------- finish ----------

func (sd *seeder) finish() error {
	err := sd.tx(func(tx db.TenantTx) error {
		ctx := sd.ctx
		for typ, table := range flagged {
			if _, err := tx.Exec(ctx, `UPDATE `+table+` t SET is_sample = true FROM seed_records r
				WHERE r.batch_id = $1 AND r.resource_type = $2 AND t.id = r.resource_id AND NOT t.is_sample`, sd.batch, typ); err != nil {
				return err
			}
		}
		for typ, table := range editable {
			if _, err := tx.Exec(ctx, `UPDATE seed_records r SET version_at_seed = t.version FROM `+table+` t
				WHERE r.batch_id = $1 AND r.resource_type = $2 AND t.id = r.resource_id`, sd.batch, typ); err != nil {
				return err
			}
		}
		if sd.kind != KindMerchant {
			// Developers want full dashboards.
			if _, err := tx.Exec(ctx, `UPDATE store_settings SET sample_in_reports = true`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE seed_batches SET status = 'ready', finished_at = now(), error = NULL, version = version + 1,
			counts = (SELECT coalesce(jsonb_object_agg(resource_type, n), '{}') FROM (SELECT resource_type, count(*) AS n FROM seed_records
			  WHERE batch_id = $1 GROUP BY 1) c) WHERE id = $1`, sd.batch); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, sd.s.jobs, tx, ReportsArgs{Store: jobs.Store{ID: tx.StoreID()}}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "sample_data.added", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"batch": sd.batch, "industry": sd.ds.Industry, "products": len(sd.products), "customers": len(sd.customers)}})
	})
	return err
}

func ptr[T any](v T) *T { return &v }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// shiftPayments moves a sample order's test payments with the order
// (append-only for the app: the platform role, scoped to the store and
// the sample provider).
func (s *Service) shiftPayments(ctx context.Context, orderID uuid.UUID, shift time.Duration) error {
	sc, _ := tenancy.FromContext(ctx)
	_, err := s.platform.Exec(ctx, `UPDATE payment_transactions SET created_at = created_at + $3::interval, processed_at = processed_at + $3::interval
		WHERE store_id = $1 AND order_id = $2 AND provider = 'sample' AND test`, sc.ID, orderID, shift)
	return err
}

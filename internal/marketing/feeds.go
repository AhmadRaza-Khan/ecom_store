package marketing

// Product feeds (27 §5): Google Merchant Center format (RSS 2.0 with the
// g: namespace, or tab-separated), which Meta, TikTok and Snapchat catalogs
// read too. One item per variant grouped by product, prices in the store
// currency, the product's language from translations, GTIN, brand and
// Google category from the product taxonomy. A secret token in the URL
// keeps the feed private; it's rebuilt at most hourly.

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var feedChannels = []string{"google", "meta", "tiktok", "snapchat"}

const feedTTL = time.Hour

type FeedSettings struct {
	IncludeOutOfStock bool   `json:"include_out_of_stock"`
	BrandFallback     string `json:"brand_fallback"` // when a product has no vendor; store name when empty
}

type Feed struct {
	ID       uuid.UUID    `json:"id"`
	Channel  string       `json:"channel"`
	Name     string       `json:"name"`
	Locale   string       `json:"locale"`
	Country  string       `json:"country"`
	Settings FeedSettings `json:"settings"`
	// products limits the items to these products (sales channels, specs-v2/63).
	products []uuid.UUID
	URL      string `json:"url"`
	TSVURL   string `json:"tsv_url"`
	// ReviewsURL is Google's product ratings feed (specs-v2/48 §1, Google channel).
	ReviewsURL  string     `json:"reviews_url,omitempty"`
	LastBuiltAt *time.Time `json:"last_built_at"`
	LastItems   int        `json:"last_items"`
	CreatedAt   time.Time  `json:"created_at"`
}

type FeedInput struct {
	Channel  string       `json:"channel"`
	Name     string       `json:"name"`
	Locale   string       `json:"locale"`
	Country  string       `json:"country"`
	Settings FeedSettings `json:"settings"`
}

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

func (in *FeedInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	in.Locale = baseLang(in.Locale)
	switch {
	case !slices.Contains(feedChannels, in.Channel):
		return fieldErr("channel", "invalid", "Choose Google, Meta, TikTok or Snapchat.")
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 120:
		return fieldErr("name", "invalid", "Enter a name up to 120 characters.")
	case !localeRe.MatchString(in.Locale):
		return fieldErr("locale", "invalid", "Choose a language.")
	case in.Country != "" && !countryRe.MatchString(in.Country):
		return fieldErr("country", "invalid", "Choose a country.")
	case utf8.RuneCountInString(in.Settings.BrandFallback) > 70:
		return fieldErr("settings.brand_fallback", "too_long", "Keep the brand under 70 characters.")
	}
	return nil
}

func (s *Service) feedURL(ctx context.Context, token, ext string) string {
	return s.links(ctx).Feed(token, ext)
}

func (s *Service) scanFeed(ctx context.Context) func(r pgx.CollectableRow) (Feed, error) {
	return func(r pgx.CollectableRow) (Feed, error) {
		var f Feed
		var token string
		err := r.Scan(&f.ID, &f.Channel, &f.Name, &f.Locale, &f.Country, &f.Settings, &token, &f.LastBuiltAt, &f.LastItems, &f.CreatedAt)
		f.URL, f.TSVURL = s.feedURL(ctx, token, "xml"), s.feedURL(ctx, token, "tsv")
		if f.Channel == "google" {
			f.ReviewsURL = s.feedURL(ctx, token, "reviews.xml")
		}
		return f, err
	}
}

const feedCols = `id, channel, name, locale, country, settings, token, last_built_at, last_items, created_at`

func (s *Service) Feeds(ctx context.Context) ([]Feed, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return nil, err
	}
	var out []Feed
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+feedCols+` FROM feeds ORDER BY created_at`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, s.scanFeed(ctx))
		return err
	})
	if out == nil {
		out = []Feed{}
	}
	return out, err
}

func (s *Service) feedIn(ctx context.Context, tx db.TenantTx, id uuid.UUID) (Feed, error) {
	rows, err := tx.Query(ctx, `SELECT `+feedCols+` FROM feeds WHERE id = $1`, id)
	if err != nil {
		return Feed{}, err
	}
	f, err := pgx.CollectExactlyOneRow(rows, s.scanFeed(ctx))
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

func (s *Service) CreateFeed(ctx context.Context, in FeedInput) (Feed, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Feed{}, err
	}
	if in.Locale == "" {
		in.Locale = current(ctx).PrimaryLocale
	}
	if in.Country == "" {
		in.Country = current(ctx).Country
	}
	if err := in.validate(); err != nil {
		return Feed{}, err
	}
	var f Feed
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM feeds`).Scan(&n); err != nil {
			return err
		}
		if n >= 20 {
			return fieldErr("channel", "too_many", "A store can have up to 20 feeds.")
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO feeds (store_id, id, channel, name, locale, country, token, settings) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			tx.StoreID(), id, in.Channel, in.Name, in.Locale, in.Country, crypto.NewToken(), in.Settings); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "feed.created", ResourceType: "feed", ResourceID: id.String(),
			Metadata: map[string]any{"channel": in.Channel}}); err != nil {
			return err
		}
		var err error
		f, err = s.feedIn(ctx, tx, id)
		return err
	})
	return f, err
}

func (s *Service) UpdateFeed(ctx context.Context, id uuid.UUID, in FeedInput) (Feed, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Feed{}, err
	}
	if err := in.validate(); err != nil {
		return Feed{}, err
	}
	var f Feed
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE feeds SET channel = $2, name = $3, locale = $4, country = $5, settings = $6, last_built_at = NULL WHERE id = $1`,
			id, in.Channel, in.Name, in.Locale, in.Country, in.Settings)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		f, err = s.feedIn(ctx, tx, id)
		return err
	})
	if err == nil {
		s.dropFeedCache(ctx, id)
	}
	return f, err
}

// RotateFeedToken replaces the secret URL (the old one stops working).
func (s *Service) RotateFeedToken(ctx context.Context, id uuid.UUID) (Feed, error) {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return Feed{}, err
	}
	var f Feed
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE feeds SET token = $2 WHERE id = $1`, id, crypto.NewToken())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "feed.token_rotated", ResourceType: "feed", ResourceID: id.String()}); err != nil {
			return err
		}
		f, err = s.feedIn(ctx, tx, id)
		return err
	})
	return f, err
}

func (s *Service) DeleteFeed(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.MarketingManage); err != nil {
		return err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM feeds WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "feed.deleted", ResourceType: "feed", ResourceID: id.String()})
	})
	if err == nil {
		s.dropFeedCache(ctx, id)
	}
	return err
}

func feedCacheKey(storeID, id uuid.UUID, ext string) string {
	return "feed:" + storeID.String() + ":" + id.String() + ":" + ext
}

func (s *Service) dropFeedCache(ctx context.Context, id uuid.UUID) {
	if s.rc != nil {
		sid := current(ctx).ID
		_ = s.rc.Del(ctx, feedCacheKey(sid, id, "xml"), feedCacheKey(sid, id, "tsv")).Err()
	}
}

// ---------- building ----------

// FeedItem is one variant in a feed.
type FeedItem struct {
	ID, GroupID, Title, Description, Link, Image string
	Images                                       []string
	Availability, Price, SalePrice               string
	Brand, GTIN, MPN, Category, ProductType      string
	Color, Size, Weight                          string
	Issues                                       []string `json:"-"`
}

var gtinRe = regexp.MustCompile(`^(\d{8}|\d{12}|\d{13}|\d{14})$`)

var (
	colorNames = []string{"color", "colour", "اللون", "لون"}
	sizeNames  = []string{"size", "المقاس", "مقاس", "الحجم", "حجم"}
)

// feedItems loads the published products as feed items.
func (s *Service) feedItems(ctx context.Context, tx db.TenantTx, f Feed) ([]FeedItem, error) {
	sc := current(ctx)
	links := s.links(ctx)
	translate := f.Locale != baseLang(sc.PrimaryLocale)
	catName := "coalesce(nullif(t.full_names->>$2, ''), t.full_name_en)" // the feed's language, else English
	rows, err := tx.Query(ctx, `SELECT p.id, p.title, p.handle, p.body_html, p.vendor, p.product_type, coalesce(`+catName+`, ''),
		coalesce(tr_title.value, ''), coalesce(tr_body.value, ''),
		(SELECT array_agg(m.asset_id ORDER BY m.position) FROM product_media m WHERE m.store_id = p.store_id AND m.product_id = p.id AND m.kind = 'image'),
		(SELECT array_agg(o.name ORDER BY o.position) FROM product_options o WHERE o.store_id = p.store_id AND o.product_id = p.id)
		FROM products p
		LEFT JOIN taxonomy_categories t ON t.id = p.category_id
		LEFT JOIN translations tr_title ON $1 AND tr_title.store_id = p.store_id AND tr_title.resource_type = 'product'
		  AND tr_title.resource_id = p.id::text AND tr_title.locale = $2 AND tr_title.key = 'title'
		LEFT JOIN translations tr_body ON $1 AND tr_body.store_id = p.store_id AND tr_body.resource_type = 'product'
		  AND tr_body.resource_id = p.id::text AND tr_body.locale = $2 AND tr_body.key = 'body_html'
		WHERE p.deleted_at IS NULL AND p.status = 'active' AND NOT p.gift_card AND NOT p.is_sample AND EXISTS (SELECT 1 FROM publications pub
		  WHERE pub.store_id = p.store_id AND pub.resource_type = 'product' AND pub.resource_id = p.id AND pub.channel = 'online_store')
		  AND (cardinality($3::uuid[]) = 0 OR p.id = ANY($3))
		ORDER BY p.created_at`, translate, f.Locale, nonNilIDs(f.products))
	if err != nil {
		return nil, err
	}
	type prod struct {
		id                                 uuid.UUID
		title, handle, body, vendor, ptype string
		category, trTitle, trBody          string
		assets                             []uuid.UUID
		options                            []string
	}
	products, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (prod, error) {
		var p prod
		return p, r.Scan(&p.id, &p.title, &p.handle, &p.body, &p.vendor, &p.ptype, &p.category, &p.trTitle, &p.trBody, &p.assets, &p.options)
	})
	if err != nil || len(products) == 0 {
		return nil, err
	}
	pids := make([]uuid.UUID, len(products))
	var assetIDs []uuid.UUID
	for i, p := range products {
		pids[i] = p.id
		assetIDs = append(assetIDs, p.assets...)
	}
	rows, err = tx.Query(ctx, `SELECT v.id, v.product_id, v.title, coalesce(v.option1, ''), coalesce(v.option2, ''), coalesce(v.option3, ''),
		v.sku, v.barcode, v.price, v.compare_at_price, v.weight_grams::bigint, v.image_media_id IS NOT NULL,
		coalesce((SELECT m.asset_id FROM product_media m WHERE m.store_id = v.store_id AND m.id = v.image_media_id), '00000000-0000-0000-0000-000000000000'::uuid),
		coalesce(i.tracked, false), v.inventory_policy::text,
		coalesce((SELECT sum(lv.available) FROM inventory_levels lv WHERE lv.store_id = v.store_id AND lv.inventory_item_id = v.inventory_item_id), 0)
		FROM variants v LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id
		WHERE v.product_id = ANY($1) ORDER BY v.product_id, v.position`, pids)
	if err != nil {
		return nil, err
	}
	type variant struct {
		id, product                uuid.UUID
		title, o1, o2, o3, sku, bc string
		price                      int64
		compare                    *int64
		grams                      int64
		hasImage                   bool
		image                      uuid.UUID
		tracked                    bool
		policy                     string
		available                  int64
	}
	variants, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (variant, error) {
		var v variant
		return v, r.Scan(&v.id, &v.product, &v.title, &v.o1, &v.o2, &v.o3, &v.sku, &v.bc, &v.price, &v.compare, &v.grams, &v.hasImage, &v.image,
			&v.tracked, &v.policy, &v.available)
	})
	if err != nil {
		return nil, err
	}
	byProduct := map[uuid.UUID][]variant{}
	for _, v := range variants {
		byProduct[v.product] = append(byProduct[v.product], v)
		if v.hasImage {
			assetIDs = append(assetIDs, v.image)
		}
	}
	images := map[uuid.UUID]string{}
	if len(assetIDs) > 0 && s.media != nil {
		got, err := s.media.Views(ctx, tx, assetIDs)
		if err != nil {
			return nil, err
		}
		for id, a := range got {
			images[id] = a.URL
		}
	}
	brandFallback := firstNonEmpty(f.Settings.BrandFallback, sc.Name)
	var out []FeedItem
	for _, p := range products {
		vs := byProduct[p.id]
		title, body := firstNonEmpty(p.trTitle, p.title), firstNonEmpty(p.trBody, p.body)
		desc := plainText(body, 5000)
		var pimgs []string
		for _, a := range p.assets {
			if u := images[a]; u != "" {
				pimgs = append(pimgs, u)
			}
		}
		colorIdx, sizeIdx := -1, -1
		for i, o := range p.options {
			n := strings.ToLower(strings.TrimSpace(o))
			if slices.Contains(colorNames, n) {
				colorIdx = i
			}
			if slices.Contains(sizeNames, n) {
				sizeIdx = i
			}
		}
		for _, v := range vs {
			it := FeedItem{ID: v.id.String(), Title: title, Description: firstNonEmpty(desc, title), Brand: firstNonEmpty(p.vendor, brandFallback),
				MPN: v.sku, Category: p.category, ProductType: firstNonEmpty(p.ptype, p.category),
				Link: links.Variant(p.handle, v.id)}
			if len(vs) > 1 {
				it.GroupID = p.id.String()
				if v.title != "" && v.title != "Default Title" {
					it.Title = title + " - " + v.title
				}
			}
			if utf8.RuneCountInString(it.Title) > 150 {
				it.Title = string([]rune(it.Title)[:150])
			}
			option := func(i int) string {
				switch i {
				case 0:
					return v.o1
				case 1:
					return v.o2
				case 2:
					return v.o3
				}
				return ""
			}
			it.Color, it.Size = option(colorIdx), option(sizeIdx)
			if gtinRe.MatchString(v.bc) {
				it.GTIN = v.bc
			}
			imgs := pimgs
			if v.hasImage && images[v.image] != "" {
				imgs = append([]string{images[v.image]}, slices.DeleteFunc(slices.Clone(pimgs), func(u string) bool { return u == images[v.image] })...)
			}
			if len(imgs) > 0 {
				it.Image = imgs[0]
				it.Images = imgs[1:min(len(imgs), 11)]
			}
			inStock := !v.tracked || v.available > 0
			switch {
			case inStock:
				it.Availability = "in_stock"
			case v.policy == "continue":
				it.Availability = "backorder"
			default:
				it.Availability = "out_of_stock"
			}
			if it.Availability == "out_of_stock" && !f.Settings.IncludeOutOfStock {
				continue
			}
			it.Price = feedPrice(v.price, sc.Currency)
			if v.compare != nil && *v.compare > v.price {
				it.Price, it.SalePrice = feedPrice(*v.compare, sc.Currency), feedPrice(v.price, sc.Currency)
			}
			if v.grams > 0 {
				it.Weight = strconv.FormatInt(v.grams, 10) + " g"
			}
			if it.Image == "" {
				it.Issues = append(it.Issues, "missing_image")
			}
			if v.price <= 0 {
				it.Issues = append(it.Issues, "missing_price")
			}
			if desc == "" {
				it.Issues = append(it.Issues, "missing_description")
			}
			if it.GTIN == "" && it.MPN == "" {
				it.Issues = append(it.Issues, "missing_identifiers")
			}
			if p.vendor == "" {
				it.Issues = append(it.Issues, "missing_brand")
			}
			if p.category == "" {
				it.Issues = append(it.Issues, "missing_category")
			}
			out = append(out, it)
		}
	}
	return out, nil
}

func feedPrice(amount int64, currency string) string {
	return strings.TrimPrefix(display(amount, currency), currency+" ") + " " + currency
}

var tagRe = regexp.MustCompile(`<[^>]*>`)
var spaceRe = regexp.MustCompile(`\s+`)

// plainText strips HTML for descriptions.
func plainText(h string, limit int) string {
	t := strings.TrimSpace(spaceRe.ReplaceAllString(html.UnescapeString(tagRe.ReplaceAllString(h, " ")), " "))
	if utf8.RuneCountInString(t) > limit {
		t = string([]rune(t)[:limit])
	}
	return t
}

type xmlItem struct {
	ID           string   `xml:"g:id"`
	GroupID      string   `xml:"g:item_group_id,omitempty"`
	Title        string   `xml:"g:title"`
	Description  string   `xml:"g:description"`
	Link         string   `xml:"g:link"`
	Image        string   `xml:"g:image_link,omitempty"`
	Images       []string `xml:"g:additional_image_link,omitempty"`
	Availability string   `xml:"g:availability"`
	Price        string   `xml:"g:price"`
	SalePrice    string   `xml:"g:sale_price,omitempty"`
	Brand        string   `xml:"g:brand,omitempty"`
	GTIN         string   `xml:"g:gtin,omitempty"`
	MPN          string   `xml:"g:mpn,omitempty"`
	Identifiers  string   `xml:"g:identifier_exists,omitempty"`
	Condition    string   `xml:"g:condition"`
	Category     string   `xml:"g:google_product_category,omitempty"`
	ProductType  string   `xml:"g:product_type,omitempty"`
	Color        string   `xml:"g:color,omitempty"`
	Size         string   `xml:"g:size,omitempty"`
	Weight       string   `xml:"g:shipping_weight,omitempty"`
}

func renderXML(storeName, link string, items []FeedItem) ([]byte, error) {
	type channel struct {
		Title string    `xml:"title"`
		Link  string    `xml:"link"`
		Desc  string    `xml:"description"`
		Items []xmlItem `xml:"item"`
	}
	type rss struct {
		XMLName xml.Name `xml:"rss"`
		Version string   `xml:"version,attr"`
		G       string   `xml:"xmlns:g,attr"`
		Channel channel  `xml:"channel"`
	}
	doc := rss{Version: "2.0", G: "http://base.google.com/ns/1.0", Channel: channel{Title: storeName, Link: link, Desc: storeName + " products"}}
	for _, it := range items {
		x := xmlItem{ID: it.ID, GroupID: it.GroupID, Title: it.Title, Description: it.Description, Link: it.Link, Image: it.Image, Images: it.Images,
			Availability: it.Availability, Price: it.Price, SalePrice: it.SalePrice, Brand: it.Brand, GTIN: it.GTIN, MPN: it.MPN, Condition: "new",
			Category: it.Category, ProductType: it.ProductType, Color: it.Color, Size: it.Size, Weight: it.Weight}
		if it.GTIN == "" && it.MPN == "" {
			x.Identifiers = "no"
		}
		doc.Channel.Items = append(doc.Channel.Items, x)
	}
	var b bytes.Buffer
	b.WriteString(xml.Header)
	enc := xml.NewEncoder(&b)
	enc.Indent("", " ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func renderTSV(items []FeedItem) []byte {
	clean := func(v string) string { return strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(v) }
	var b bytes.Buffer
	b.WriteString("id\titem_group_id\ttitle\tdescription\tlink\timage_link\tadditional_image_link\tavailability\tprice\tsale_price\tbrand\tgtin\tmpn\tidentifier_exists\tcondition\tgoogle_product_category\tproduct_type\tcolor\tsize\tshipping_weight\n")
	for _, it := range items {
		ident := ""
		if it.GTIN == "" && it.MPN == "" {
			ident = "no"
		}
		row := []string{it.ID, it.GroupID, it.Title, it.Description, it.Link, it.Image, strings.Join(it.Images, ","), it.Availability, it.Price,
			it.SalePrice, it.Brand, it.GTIN, it.MPN, ident, "new", it.Category, it.ProductType, it.Color, it.Size, it.Weight}
		for i := range row {
			row[i] = clean(row[i])
		}
		b.WriteString(strings.Join(row, "\t") + "\n")
	}
	return b.Bytes()
}

// httpFeed serves /.sooquna/feeds/{token}.xml|tsv.
func (s *Service) httpFeed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	file := chi.URLParam(r, "file")
	token, ext, _ := strings.Cut(file, ".")
	if ext == "reviews.xml" && len(token) >= 20 && len(token) <= 64 {
		s.httpRatingsFeed(w, r, token)
		return
	}
	if ext != "xml" && ext != "tsv" || len(token) < 20 || len(token) > 64 {
		http.NotFound(w, r)
		return
	}
	sc := current(ctx)
	var body []byte
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM feeds WHERE token = $1`, token).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		key := feedCacheKey(sc.ID, id, ext)
		if s.rc != nil {
			if cached, err := s.rc.Get(ctx, key).Bytes(); err == nil && len(cached) > 0 {
				body = cached
				return nil
			}
		}
		f, err := s.feedIn(ctx, tx, id)
		if err != nil {
			return err
		}
		items, err := s.feedItems(ctx, tx, f)
		if err != nil {
			return err
		}
		if ext == "xml" {
			if body, err = renderXML(sc.Name, s.links(ctx).Shop(), items); err != nil {
				return err
			}
		} else {
			body = renderTSV(items)
		}
		if s.rc != nil {
			_ = s.rc.Set(ctx, key, body, feedTTL).Err()
		}
		_, err = tx.Exec(ctx, `UPDATE feeds SET last_built_at = now(), last_items = $2 WHERE id = $1`, id, len(items))
		return err
	})
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.WarnContext(ctx, "feed", "error", err)
		http.Error(w, "The feed couldn't be built. Try again.", http.StatusServiceUnavailable)
		return
	}
	if ext == "xml" {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/tab-separated-values; charset=utf-8")
	}
	w.Header().Set("Cache-Control", "private, max-age=900")
	w.Header().Set("X-Robots-Tag", "noindex")
	_, _ = w.Write(body)
}

// FeedIssue is a product the channels may reject or show poorly.
type FeedIssue struct {
	ProductID string   `json:"product_id"`
	VariantID string   `json:"variant_id"`
	Title     string   `json:"title"`
	Issues    []string `json:"issues"`
}

// FeedReport checks a feed's products (Merchant Center's common issues).
type FeedReport struct {
	Items   int            `json:"items"`
	Ready   int            `json:"ready"`
	Counts  map[string]int `json:"counts"`
	Samples []FeedIssue    `json:"samples"`
}

// critical issues make Merchant Center reject the item.
var criticalIssues = []string{"missing_image", "missing_price"}

func (s *Service) CheckFeed(ctx context.Context, id uuid.UUID) (FeedReport, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return FeedReport{}, err
	}
	rep := FeedReport{Counts: map[string]int{}, Samples: []FeedIssue{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		f, err := s.feedIn(ctx, tx, id)
		if err != nil {
			return err
		}
		items, err := s.feedItems(ctx, tx, f)
		if err != nil {
			return err
		}
		rep.Items = len(items)
		for _, it := range items {
			critical := false
			for _, is := range it.Issues {
				rep.Counts[is]++
				critical = critical || slices.Contains(criticalIssues, is)
			}
			if !critical {
				rep.Ready++
			}
			if len(it.Issues) > 0 && len(rep.Samples) < 50 {
				rep.Samples = append(rep.Samples, FeedIssue{ProductID: it.GroupID, VariantID: it.ID, Title: it.Title, Issues: it.Issues})
			}
		}
		return nil
	})
	return rep, err
}

// ChannelItems are some products' items for a sales channel's catalog
// (Meta, Google, specs-v2/63): out-of-stock variants included (the
// channel shows them as such), in the channel's language and country.
func (s *Service) ChannelItems(ctx context.Context, tx db.TenantTx, channel, locale, country string, products []uuid.UUID) ([]FeedItem, error) {
	if len(products) == 0 {
		return nil, nil
	}
	return s.feedItems(ctx, tx, Feed{Channel: channel, Locale: locale, Country: country, Settings: FeedSettings{IncludeOutOfStock: true}, products: products})
}

func nonNilIDs(list []uuid.UUID) []uuid.UUID {
	if list == nil {
		return []uuid.UUID{}
	}
	return list
}

// CatalogItems are the store's products as catalog items in locale (the
// WhatsApp catalog, specs-v2/58 e). Out-of-stock items are included, marked
// as such, so a shared product never disappears from a chat.
func (s *Service) CatalogItems(ctx context.Context, tx db.TenantTx, locale string) ([]FeedItem, error) {
	return s.feedItems(ctx, tx, Feed{Channel: "meta", Locale: locale, Country: current(ctx).Country, Settings: FeedSettings{IncludeOutOfStock: true}})
}

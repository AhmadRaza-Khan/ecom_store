package marketing

// Email content (27 §3): blocks the builder arranges, rendered to
// table-based HTML that mail clients agree on, in the store's brand, left
// to right or right to left by language. Campaigns and automation emails
// share it. Every link goes through the store's click tracker; the footer
// (store address, why you got this, one-click unsubscribe) is always added.

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// Content is an email: blocks top to bottom and the brand style.
type Content struct {
	Blocks []Block `json:"blocks"`
	Style  Style   `json:"style"`
}

type Style struct {
	Accent     string `json:"accent"`     // buttons, links (#rrggbb); store brand when empty
	Background string `json:"background"` // around the email
}

// Block types.
const (
	BlockHeader   = "header"   // logo or store name
	BlockHeading  = "heading"  // Text
	BlockText     = "text"     // Text: paragraphs (blank line), line breaks
	BlockImage    = "image"    // AssetID or Image, Alt, URL
	BlockButton   = "button"   // Text, URL
	BlockProducts = "products" // ProductIDs (live title, price, image), Columns 1-3
	BlockDiscount = "discount" // Code (or {{discount_code}}), Text
	BlockDivider  = "divider"
	BlockSocial   = "social" // Links {instagram: url, ...}
	BlockSpacer   = "spacer"
)

var blockTypes = []string{BlockHeader, BlockHeading, BlockText, BlockImage, BlockButton, BlockProducts, BlockDiscount, BlockDivider, BlockSocial, BlockSpacer}

// socialNetworks in the order they show (and their click index).
var socialNetworks = []string{"instagram", "facebook", "x", "tiktok", "snapchat", "youtube", "whatsapp", "linkedin", "pinterest"}

type Block struct {
	Type       string            `json:"type"`
	Text       string            `json:"text,omitempty"`
	URL        string            `json:"url,omitempty"`
	AssetID    *uuid.UUID        `json:"asset_id,omitempty"`
	Image      string            `json:"image,omitempty"`
	Alt        string            `json:"alt,omitempty"`
	Align      string            `json:"align,omitempty"` // start | center
	ProductIDs []uuid.UUID       `json:"product_ids,omitempty"`
	Columns    int               `json:"columns,omitempty"`
	Code       string            `json:"code,omitempty"`
	Links      map[string]string `json:"links,omitempty"`
}

var (
	hexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	mergeTagRe = regexp.MustCompile(`\{\{\s*([a-z_]+)\s*\}\}`)
	mergeTags  = []string{"first_name", "last_name", "store", "discount_code", "shop_url"}
)

// Validate checks content from the builder.
func (c *Content) Validate(field string) error {
	if len(c.Blocks) > 60 {
		return fieldErr(field+".blocks", "too_many", "Use at most 60 blocks.")
	}
	if c.Style.Accent != "" && !hexColorRe.MatchString(c.Style.Accent) {
		return fieldErr(field+".style.accent", "invalid", "Use a color like #1f2937.")
	}
	if c.Style.Background != "" && !hexColorRe.MatchString(c.Style.Background) {
		return fieldErr(field+".style.background", "invalid", "Use a color like #f5f5f4.")
	}
	for i := range c.Blocks {
		b := &c.Blocks[i]
		f := fmt.Sprintf("%s.blocks.%d", field, i)
		if !slices.Contains(blockTypes, b.Type) {
			return fieldErr(f+".type", "invalid", "Unknown block.")
		}
		b.Text = strings.TrimSpace(b.Text)
		if utf8.RuneCountInString(b.Text) > 5000 {
			return fieldErr(f+".text", "too_long", "Keep text under 5,000 characters.")
		}
		for _, m := range mergeTagRe.FindAllStringSubmatch(b.Text, -1) {
			if !slices.Contains(mergeTags, m[1]) {
				return fieldErr(f+".text", "merge_tag", "Unknown merge tag {{"+m[1]+"}}.")
			}
		}
		if b.Align != "" && b.Align != "start" && b.Align != "center" {
			b.Align = ""
		}
		if b.URL = strings.TrimSpace(b.URL); b.URL != "" && !validLink(b.URL) {
			return fieldErr(f+".url", "invalid", "Use a link starting with https://, or a store path like /collections/all.")
		}
		if b.Image = strings.TrimSpace(b.Image); b.Image != "" && !strings.HasPrefix(b.Image, "https://") {
			return fieldErr(f+".image", "invalid", "Use an image from your files or an https:// link.")
		}
		switch b.Type {
		case BlockButton:
			if b.Text == "" || b.URL == "" {
				return fieldErr(f+".text", "required", "Buttons need a label and a link.")
			}
		case BlockProducts:
			if len(b.ProductIDs) == 0 || len(b.ProductIDs) > 12 {
				return fieldErr(f+".product_ids", "invalid", "Choose 1 to 12 products.")
			}
			b.Columns = min(max(b.Columns, 1), 3)
		case BlockDiscount:
			if b.Code = strings.TrimSpace(b.Code); b.Code == "" || len(b.Code) > 255 {
				return fieldErr(f+".code", "required", "Enter a discount code.")
			}
		case BlockSocial:
			for k, v := range b.Links {
				if !slices.Contains(socialNetworks, k) || !strings.HasPrefix(v, "https://") {
					return fieldErr(f+".links."+k, "invalid", "Use an https:// link to your profile.")
				}
			}
		}
	}
	return nil
}

func validLink(u string) bool {
	if strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//") {
		return true
	}
	if strings.HasPrefix(u, "mailto:") || strings.HasPrefix(u, "tel:") {
		return true
	}
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "https" || p.Scheme == "http") && p.Host != ""
}

// Marketing's own text (recipes, footers, the unsubscribe page) in every
// platform language that has it: locales/<code>.json (docs/I18N.md).
//
//go:embed locales
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

var footerKeys = []string{"why", "unsubscribe", "view_shop", "code", "shop", "compare"}

// words: the footer and surrounding words in locale.
func words(locale string) map[string]string {
	out := map[string]string{}
	for _, k := range footerKeys {
		out[k] = msgs.T(locale, "footer."+k)
	}
	return out
}

// renderOpts are the per-recipient parts.
type renderOpts struct {
	Locale    string
	Subject   string
	Preheader string
	Vars      map[string]string // first_name, last_name, discount_code
	// Track turns block b's link i into a tracked URL (nil: as is).
	Track       func(b, i int, target string) string
	OpenPixel   string
	Unsubscribe string
	UTMCampaign string
}

// brand is the store's look and address, loaded once per send.
type brand struct {
	Name, Logo, Accent, Address, ShopURL string
	Links                                storelinks.Links
	Products                             map[uuid.UUID]emailProduct
	Images                               map[uuid.UUID]string
}

type emailProduct struct {
	Title, URL, Image, Price, Compare string
}

// loadBrand reads what rendering content needs (logo, colors, address,
// the products and images it shows).
func (s *Service) loadBrand(ctx context.Context, tx db.TenantTx, contents ...Content) (brand, error) {
	sc := current(ctx)
	links := s.links(ctx)
	b := brand{Name: sc.Name, ShopURL: links.Shop(), Links: links, Accent: "#111827", Products: map[uuid.UUID]emailProduct{}, Images: map[uuid.UUID]string{}}
	if s.checkout != nil {
		if st, err := s.checkout.Branding(ctx, tx); err == nil {
			b.Logo = st.LogoURL
			if hexColorRe.MatchString(st.AccentColor) {
				b.Accent = st.AccentColor
			}
		}
	}
	var addr map[string]string
	var raw []byte
	_ = tx.QueryRow(ctx, `SELECT address FROM store_settings`).Scan(&raw)
	if json.Unmarshal(raw, &addr) == nil {
		var parts []string
		for _, k := range []string{"address1", "address2", "city", "province", "zip", "country"} {
			if v := strings.TrimSpace(addr[k]); v != "" {
				parts = append(parts, v)
			}
		}
		b.Address = strings.Join(parts, ", ")
	}
	var productIDs, assetIDs []uuid.UUID
	for _, c := range contents {
		for _, bl := range c.Blocks {
			productIDs = append(productIDs, bl.ProductIDs...)
			if bl.AssetID != nil {
				assetIDs = append(assetIDs, *bl.AssetID)
			}
		}
	}
	if len(productIDs) > 0 {
		rows, err := tx.Query(ctx, `SELECT p.id, p.title, p.handle,
			(SELECT min(v.price) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id),
			(SELECT max(v.compare_at_price) FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id),
			(SELECT m.asset_id FROM product_media m WHERE m.store_id = p.store_id AND m.product_id = p.id AND m.kind = 'image' ORDER BY m.position LIMIT 1)
			FROM products p WHERE p.id = ANY($1) AND p.deleted_at IS NULL AND p.status = 'active'`, productIDs)
		if err != nil {
			return b, err
		}
		type prow struct {
			id             uuid.UUID
			title, handle  string
			price, compare *int64
			asset          *uuid.UUID
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (prow, error) {
			var p prow
			return p, r.Scan(&p.id, &p.title, &p.handle, &p.price, &p.compare, &p.asset)
		})
		if err != nil {
			return b, err
		}
		pAssets := map[uuid.UUID]uuid.UUID{}
		for _, p := range list {
			ep := emailProduct{Title: p.title, URL: b.Links.Product(p.handle)}
			if p.price != nil {
				ep.Price = display(*p.price, sc.Currency)
				if p.compare != nil && *p.compare > *p.price {
					ep.Compare = display(*p.compare, sc.Currency)
				}
			}
			b.Products[p.id] = ep
			if p.asset != nil {
				pAssets[p.id] = *p.asset
				assetIDs = append(assetIDs, *p.asset)
			}
		}
		if err := s.images(ctx, tx, assetIDs, b.Images); err != nil {
			return b, err
		}
		for id, a := range pAssets {
			ep := b.Products[id]
			ep.Image = b.Images[a]
			b.Products[id] = ep
		}
	} else if err := s.images(ctx, tx, assetIDs, b.Images); err != nil {
		return b, err
	}
	return b, nil
}

// images resolves assets to a ~600px public URL.
func (s *Service) images(ctx context.Context, tx db.TenantTx, ids []uuid.UUID, out map[uuid.UUID]string) error {
	if len(ids) == 0 || s.media == nil {
		return nil
	}
	got, err := s.media.Views(ctx, tx, ids)
	if err != nil {
		return err
	}
	for id, a := range got {
		out[id] = imageURL(a, 600)
	}
	return nil
}

// imageURL picks the smallest rendition at least w wide (else the original).
func imageURL(a media.Asset, w int) string {
	best := ""
	bestW := 0
	for _, v := range a.Variants {
		if v.Format == "webp" || v.Format == "avif" {
			continue // mail clients: jpeg/png only
		}
		if v.Width >= w && (bestW == 0 || v.Width < bestW) {
			best, bestW = v.URL, v.Width
		}
	}
	if best == "" {
		return a.URL
	}
	return best
}

// merge replaces {{tags}} in already escaped text.
func merge(text string, vars map[string]string) string {
	return mergeTagRe.ReplaceAllStringFunc(text, func(m string) string {
		k := mergeTagRe.FindStringSubmatch(m)[1]
		return template.HTMLEscapeString(vars[k])
	})
}

// abs makes store paths absolute and tags store links with UTM so the
// visit is attributed (26).
func (b brand) abs(link, campaign string) string {
	if strings.HasPrefix(link, "/") {
		link = b.ShopURL + link
	}
	if campaign == "" || b.ShopURL == "" || !strings.HasPrefix(link, b.ShopURL) {
		return link
	}
	u, err := url.Parse(link)
	if err != nil {
		return link
	}
	q := u.Query()
	if q.Get("utm_source") == "" {
		q.Set("utm_source", "sooquna")
		q.Set("utm_medium", "email")
		q.Set("utm_campaign", campaign)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// linkAt is block bi's link i: what the click tracker sends the buyer to.
func (b brand) linkAt(c Content, bi, i int, campaign string) (string, bool) {
	if bi < 0 || bi >= len(c.Blocks) {
		return "", false
	}
	bl := c.Blocks[bi]
	switch bl.Type {
	case BlockHeader:
		return b.abs("/", campaign), true
	case BlockButton, BlockImage:
		if bl.URL != "" && i == 0 {
			return b.abs(bl.URL, campaign), true
		}
	case BlockProducts:
		if i >= 0 && i < len(bl.ProductIDs) {
			if p, ok := b.Products[bl.ProductIDs[i]]; ok {
				return b.abs(p.URL, campaign), true
			}
			return b.abs("/", campaign), true // gone since: the store instead
		}
	case BlockSocial:
		if i >= 0 && i < len(socialNetworks) {
			if v, ok := bl.Links[socialNetworks[i]]; ok {
				return v, true
			}
		}
	}
	return "", false
}

type renderedBlock struct {
	Type, Align       string
	HTML              template.HTML
	Text, Link, Image string
	Alt, Code         string
	Products          []renderedProduct
	Width             string
	Social            []renderedLink
}

type renderedProduct struct {
	Title, Link, Image, Price, Compare string
}

type renderedLink struct{ Label, Link string }

var emailTemplate = template.Must(template.New("email").Funcs(template.FuncMap{"mod": func(a, b int) int { return a % max(b, 1) }}).Parse(`<!doctype html>
<html lang="{{.Lang}}" dir="{{.Dir}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="x-apple-disable-message-reformatting"><title>{{.Subject}}</title></head>
<body style="margin:0;padding:0;background:{{.Background}};font-family:-apple-system,Segoe UI,Tahoma,Arial,sans-serif;color:#1c1917">
<div style="display:none;max-height:0;overflow:hidden;opacity:0">{{.Preheader}}&#8199;&#65279;&#847;&#8199;&#65279;&#847;&#8199;&#65279;&#847;</div>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:{{.Background}}"><tr><td align="center" style="padding:24px 12px">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:600px;background:#ffffff;border-radius:8px">
{{range .Blocks}}<tr><td dir="{{$.Dir}}" style="padding:12px 32px;text-align:{{if eq .Align "center"}}center{{else}}{{$.Start}}{{end}}">
{{- if eq .Type "header"}}<a href="{{.Link}}" style="text-decoration:none;color:#1c1917">{{if .Image}}<img src="{{.Image}}" alt="{{.Alt}}" style="max-height:56px;max-width:220px;border:0">{{else}}<span style="font-size:22px;font-weight:700">{{.Alt}}</span>{{end}}</a>
{{- else if eq .Type "heading"}}<h1 style="margin:8px 0;font-size:26px;line-height:1.25;font-weight:700">{{.HTML}}</h1>
{{- else if eq .Type "text"}}<div style="font-size:16px;line-height:1.6">{{.HTML}}</div>
{{- else if eq .Type "image"}}{{if .Link}}<a href="{{.Link}}">{{end}}<img src="{{.Image}}" alt="{{.Alt}}" width="536" style="width:100%;max-width:536px;height:auto;border:0;border-radius:6px;display:block{{if eq .Align "center"}};margin:0 auto{{end}}">{{if .Link}}</a>{{end}}
{{- else if eq .Type "button"}}<a href="{{.Link}}" style="display:inline-block;background:{{$.Accent}};color:#ffffff;padding:14px 26px;border-radius:6px;text-decoration:none;font-weight:600;font-size:16px">{{.HTML}}</a>
{{- else if eq .Type "products"}}<table role="presentation" width="100%" cellpadding="0" cellspacing="0"><tr>{{range $i, $p := .Products}}{{if and $i (eq (mod $i $.Cols) 0)}}</tr><tr>{{end}}
<td valign="top" width="{{$.ColWidth}}" style="padding:8px;text-align:center"><a href="{{$p.Link}}" style="text-decoration:none;color:#1c1917">{{if $p.Image}}<img src="{{$p.Image}}" alt="{{$p.Title}}" style="width:100%;height:auto;border:0;border-radius:6px;display:block">{{end}}
<div style="margin-top:8px;font-size:15px;font-weight:600">{{$p.Title}}</div><div style="font-size:14px;color:#44403c">{{$p.Price}}{{if $p.Compare}} <s style="color:#a8a29e">{{$p.Compare}}</s>{{end}}</div></a></td>{{end}}</tr></table>
{{- else if eq .Type "discount"}}<div style="border:2px dashed {{$.Accent}};border-radius:8px;padding:16px;text-align:center">{{if .HTML}}<div style="font-size:15px;margin-bottom:8px">{{.HTML}}</div>{{end}}<div style="font-size:13px;color:#57534e">{{$.Words.code}}</div><div style="font-size:22px;font-weight:700;letter-spacing:2px">{{.Code}}</div></div>
{{- else if eq .Type "divider"}}<hr style="border:0;border-top:1px solid #e7e5e4;margin:8px 0">
{{- else if eq .Type "spacer"}}<div style="height:16px;line-height:16px">&nbsp;</div>
{{- else if eq .Type "social"}}{{range .Social}}<a href="{{.Link}}" style="display:inline-block;margin:0 6px;color:{{$.Accent}};text-decoration:none;font-size:14px">{{.Label}}</a>{{end}}
{{- end}}</td></tr>{{end}}
<tr><td dir="{{.Dir}}" style="padding:24px 32px 28px;border-top:1px solid #f5f5f4;text-align:center;font-size:12px;line-height:1.6;color:#78716c">
<div>{{.Why}}</div>{{if .Address}}<div>{{.StoreName}} · {{.Address}}</div>{{end}}
{{if .Unsubscribe}}<div style="margin-top:8px"><a href="{{.Unsubscribe}}" style="color:#78716c">{{.Words.unsubscribe}}</a></div>{{end}}
</td></tr></table></td></tr></table>{{if .OpenPixel}}<img src="{{.OpenPixel}}" width="1" height="1" alt="" style="display:block;border:0;width:1px;height:1px">{{end}}
</body></html>`))

var socialLabels = map[string]string{"instagram": "Instagram", "facebook": "Facebook", "x": "X", "tiktok": "TikTok", "snapchat": "Snapchat",
	"youtube": "YouTube", "whatsapp": "WhatsApp", "linkedin": "LinkedIn", "pinterest": "Pinterest"}

// render builds the email (HTML and plain text) for one recipient.
func (b brand) render(c Content, o renderOpts) (string, string, error) {
	loc := baseLang(o.Locale)
	w := words(loc)
	vars := map[string]string{"store": b.Name, "shop_url": b.ShopURL}
	for k, v := range o.Vars {
		vars[k] = v
	}
	track := func(bi, i int, target string) string {
		if o.Track == nil || target == "" || strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "tel:") {
			return target
		}
		return o.Track(bi, i, target)
	}
	accent := b.Accent
	if c.Style.Accent != "" {
		accent = c.Style.Accent
	}
	bg := "#f5f5f4"
	if c.Style.Background != "" {
		bg = c.Style.Background
	}
	var text strings.Builder
	cols := 2
	blocks := make([]renderedBlock, 0, len(c.Blocks))
	for bi, bl := range c.Blocks {
		rb := renderedBlock{Type: bl.Type, Align: bl.Align}
		esc := merge(template.HTMLEscapeString(bl.Text), vars)
		plain := mergeTagRe.ReplaceAllStringFunc(bl.Text, func(m string) string { return vars[mergeTagRe.FindStringSubmatch(m)[1]] })
		switch bl.Type {
		case BlockHeader:
			rb.Image, rb.Alt = b.Logo, b.Name
			rb.Link = track(bi, 0, b.abs("/", o.UTMCampaign))
			if rb.Align == "" {
				rb.Align = "center"
			}
		case BlockHeading:
			rb.HTML = template.HTML(esc) //nolint:gosec // escaped above
			text.WriteString(plain + "\n\n")
		case BlockText:
			paras := strings.Split(strings.ReplaceAll(esc, "\r\n", "\n"), "\n\n")
			var h strings.Builder
			for _, p := range paras {
				if p = strings.TrimSpace(p); p != "" {
					h.WriteString(`<p style="margin:0 0 12px">` + strings.ReplaceAll(p, "\n", "<br>") + `</p>`)
				}
			}
			rb.HTML = template.HTML(h.String()) //nolint:gosec // escaped above
			text.WriteString(plain + "\n\n")
		case BlockImage:
			rb.Image, rb.Alt = bl.Image, bl.Alt
			if bl.AssetID != nil {
				rb.Image = b.Images[*bl.AssetID]
			}
			if rb.Image == "" {
				continue
			}
			if bl.URL != "" {
				rb.Link = track(bi, 0, b.abs(bl.URL, o.UTMCampaign))
			}
		case BlockButton:
			rb.HTML = template.HTML(esc) //nolint:gosec // escaped above
			target := b.abs(bl.URL, o.UTMCampaign)
			rb.Link = track(bi, 0, target)
			text.WriteString(plain + ": " + target + "\n\n")
			if rb.Align == "" {
				rb.Align = "center"
			}
		case BlockProducts:
			cols = min(max(bl.Columns, 1), 3)
			for i, id := range bl.ProductIDs {
				p, ok := b.Products[id]
				if !ok {
					continue
				}
				rb.Products = append(rb.Products, renderedProduct{Title: p.Title, Image: p.Image, Price: p.Price, Compare: p.Compare,
					Link: track(bi, i, b.abs(p.URL, o.UTMCampaign))})
				text.WriteString(p.Title + " " + p.Price + ": " + b.abs(p.URL, o.UTMCampaign) + "\n")
			}
			if len(rb.Products) == 0 {
				continue
			}
			text.WriteString("\n")
		case BlockDiscount:
			rb.HTML = template.HTML(esc) //nolint:gosec // escaped above
			rb.Code = mergeTagRe.ReplaceAllStringFunc(bl.Code, func(m string) string { return vars[mergeTagRe.FindStringSubmatch(m)[1]] })
			if rb.Code == "" {
				continue
			}
			text.WriteString(plain + " " + w["code"] + ": " + rb.Code + "\n\n")
		case BlockSocial:
			for i, n := range socialNetworks {
				if v, ok := bl.Links[n]; ok {
					rb.Social = append(rb.Social, renderedLink{Label: socialLabels[n], Link: track(bi, i, v)})
				}
			}
			if len(rb.Social) == 0 {
				continue
			}
			rb.Align = "center"
		}
		blocks = append(blocks, rb)
	}
	start := "left"
	if i18n.Dir(loc) == "rtl" {
		start = "right"
	}
	why := strings.ReplaceAll(w["why"], "{store}", b.Name)
	d := map[string]any{
		"Lang": loc, "Dir": i18n.Dir(loc), "Start": start, "Subject": merge(template.HTMLEscapeString(o.Subject), vars),
		"Preheader":  mergeTagRe.ReplaceAllStringFunc(o.Preheader, func(m string) string { return vars[mergeTagRe.FindStringSubmatch(m)[1]] }),
		"Background": template.CSS(bg), "Accent": template.CSS(accent), //nolint:gosec // validated #rrggbb
		"Blocks": blocks, "Cols": cols, "ColWidth": fmt.Sprintf("%d%%", 100/cols), "Words": w, "Why": why,
		"StoreName": b.Name, "Address": b.Address, "Unsubscribe": o.Unsubscribe, "OpenPixel": o.OpenPixel,
	}
	var out bytes.Buffer
	if err := emailTemplate.Execute(&out, d); err != nil {
		return "", "", err
	}
	text.WriteString("--\n" + why + "\n")
	if b.Address != "" {
		text.WriteString(b.Name + " · " + b.Address + "\n")
	}
	if o.Unsubscribe != "" {
		text.WriteString(w["unsubscribe"] + ": " + o.Unsubscribe + "\n")
	}
	return out.String(), text.String(), nil
}

// subjectFor fills merge tags in a subject line.
func subjectFor(subject string, vars map[string]string, store string) string {
	all := map[string]string{"store": store}
	for k, v := range vars {
		all[k] = v
	}
	return strings.TrimSpace(mergeTagRe.ReplaceAllStringFunc(subject, func(m string) string { return all[mergeTagRe.FindStringSubmatch(m)[1]] }))
}

// baseLang is the language part of a locale ("ar-QA" → "ar").
func baseLang(locale string) string {
	if i := strings.IndexAny(locale, "-_"); i > 0 {
		locale = locale[:i]
	}
	if locale == "" {
		return "en"
	}
	return strings.ToLower(locale)
}

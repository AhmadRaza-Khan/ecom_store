package render

import (
	"crypto/md5"  //nolint:gosec // Liquid's md5 filter (not for security)
	"crypto/sha1" //nolint:gosec // Liquid's sha1 filter (not for security)
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/osteele/liquid"
	"github.com/osteele/liquid/values"
	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"

	"github.com/sooquna/sooquna/internal/media/mediaurl"
	"github.com/sooquna/sooquna/internal/platform/address"
)

func esc(s string) string { return template.HTMLEscapeString(s) }

func str(v any) string {
	switch t := unsafe(v).(type) {
	case nil:
		return ""
	case string:
		return t
	case *Obj:
		return t.String()
	default:
		return fmt.Sprint(t)
	}
}

func toInt(v any) int64 {
	switch t := unsafe(v).(type) {
	case int:
		return int64(t)
	case int64:
		return t
	case int32:
		return int64(t)
	case float64:
		return int64(math.Round(t))
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return int64(math.Round(f))
	}
	return 0
}

// kwargs returns the keyword arguments of a filter call.
func kwargs(args []any) (map[string]any, []any) {
	var pos []any
	kw := map[string]any{}
	for _, a := range args {
		if _, ok := a.(kwMarker); ok {
			continue
		}
		if m, ok := a.(map[string]any); ok {
			for k, v := range m {
				kw[k] = v
			}
			continue
		}
		pos = append(pos, a)
	}
	return kw, pos
}

// ---------- money ----------

var currencySymbols = map[string]string{"USD": "$", "EUR": "€", "GBP": "£", "INR": "₹", "TRY": "₺", "JPY": "¥"}

func decimals(cur string) int {
	switch cur {
	case "KWD", "BHD", "OMR", "JOD", "IQD", "LYD", "TND":
		return 3
	case "JPY", "KRW":
		return 0
	}
	return 2
}

func amount(minor int64, cur string, trim bool) string {
	d := decimals(cur)
	neg := minor < 0
	if neg {
		minor = -minor
	}
	div := int64(math.Pow10(d))
	whole := strconv.FormatInt(minor/div, 10)
	// thousands separators
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	s := b.String()
	if d > 0 {
		frac := fmt.Sprintf("%0*d", d, minor%div)
		if !trim || strings.Trim(frac, "0") != "" {
			s += "." + frac
		}
	}
	if neg {
		s = "-" + s
	}
	return s
}

func formatMoney(v any, cur string, withCode, trim, noSymbol bool) string {
	n := toInt(v)
	a := amount(n, cur, trim)
	if noSymbol {
		return a
	}
	sym, ok := currencySymbols[cur]
	out := cur + " " + a
	if ok {
		out = sym + a
		if withCode {
			out += " " + cur
		}
	}
	return out
}

// ---------- images ----------

var widths = []int{165, 240, 360, 533, 720, 940, 1066, 1440, 1920}

// imageURL resolves image_url: pre-generated widths when they fit, else a
// signed transform URL (crop / height / exact width).
func (st *state) imageURL(v any, kw map[string]any) string {
	v = unsafe(v)
	switch t := v.(type) {
	case string:
		if strings.HasPrefix(t, "http") || strings.HasPrefix(t, "/") {
			return t
		}
		return ""
	case *Obj:
		switch t.kind {
		case "product", "variant", "collection", "line_item":
			if img := firstImage(t); img != nil {
				return st.imageURL(img, kw)
			}
			return ""
		}
	}
	a, ok := assetOf(v)
	if !ok {
		return str(v)
	}
	w := int(toInt(kw["width"]))
	h := int(toInt(kw["height"]))
	crop := str(kw["crop"])
	if w == 0 && h == 0 {
		w = 1920
	}
	if h == 0 && crop == "" {
		// Smallest pre-generated webp at least w wide.
		best, bestW := "", 0
		for _, vv := range a.Variants {
			if vv.Format == "webp" && vv.Width >= w && (bestW == 0 || vv.Width < bestW) {
				best, bestW = vv.URL, vv.Width
			}
		}
		if best != "" {
			return best
		}
		if a.Width != nil && int(*a.Width) <= w {
			return a.URL
		}
	}
	if st.r.cfg.MediaBaseURL == "" {
		return a.URL
	}
	if w == 0 && a.Width != nil && a.Height != nil && *a.Height > 0 {
		w = h * int(*a.Width) / int(*a.Height)
	}
	t := mediaurl.Transform{Width: w, Height: h, Format: "webp"}
	switch crop {
	case "center", "centre":
		t.Crop = "c"
	case "top", "bottom", "left", "right", "region":
		t.Crop = "a"
	}
	if t.Crop != "" && t.Height == 0 {
		t.Height = w
	}
	return st.r.cfg.Signer.URL(st.r.cfg.MediaBaseURL, st.sc.ID, a.ID, t)
}

func firstImage(o *Obj) any {
	for _, k := range []string{"featured_image", "image", "featured_media"} {
		if v := o.Get(k); v != nil {
			return v
		}
	}
	return nil
}

// imageTag builds <img> with srcset and intrinsic size (CLS, specs 17 §7).
func (st *state) imageTag(src string, img any, kw map[string]any) string {
	a, hasAsset := assetOf(img)
	w, h := 0, 0
	if hasAsset && a.Width != nil && a.Height != nil {
		w, h = int(*a.Width), int(*a.Height)
	}
	if v := toInt(kw["width"]); v > 0 {
		if w > 0 {
			h = int(math.Round(float64(h) * float64(v) / float64(w)))
		}
		w = int(v)
	}
	if v := toInt(kw["height"]); v > 0 {
		h = int(v)
	}
	alt := ""
	if o, ok := img.(*Obj); ok {
		alt = o.Str("alt")
	}
	if v, ok := kw["alt"]; ok {
		alt = str(v)
	}
	var b strings.Builder
	b.WriteString(`<img src="` + esc(src) + `" alt="` + esc(alt) + `"`)
	if hasAsset && st != nil {
		var set []string
		max := 0
		if a.Width != nil {
			max = int(*a.Width)
		}
		ws := widths
		if v, ok := kw["widths"]; ok {
			ws = nil
			for _, p := range strings.Split(str(v), ",") {
				if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
					ws = append(ws, n)
				}
			}
		}
		if m := int(toInt(kw["__max"])); m > 0 && (max == 0 || m*2 < max) {
			max = m * 2 // up to 2x the displayed width
		}
		for _, x := range ws {
			if max > 0 && x > max {
				continue
			}
			set = append(set, st.imageURL(img, map[string]any{"width": x})+" "+strconv.Itoa(x)+"w")
		}
		if len(set) > 0 {
			b.WriteString(` srcset="` + esc(strings.Join(set, ", ")) + `"`)
		}
	}
	if w > 0 && h > 0 {
		fmt.Fprintf(&b, ` width="%d" height="%d"`, w, h)
	}
	preload, _ := kw["preload"].(bool)
	loading := str(kw["loading"])
	if loading == "" && !preload {
		loading = "lazy"
	}
	if loading != "" {
		b.WriteString(` loading="` + esc(loading) + `"`)
	}
	if preload || str(kw["fetchpriority"]) == "high" {
		b.WriteString(` fetchpriority="high"`)
	}
	for _, k := range []string{"sizes", "class", "id", "style", "data-media-id", "slot"} {
		if v, ok := kw[k]; ok {
			b.WriteString(` ` + k + `="` + esc(str(v)) + `"`)
		}
	}
	b.WriteString(">")
	_ = st
	return b.String()
}

// ---------- registration ----------

var handleRe = regexp.MustCompile(`[^\p{L}\p{N}]+`)

func handleize(s string) string {
	return strings.Trim(handleRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func addFilters(e *liquid.Engine) {
	reg := func(name string, fn any) {
		registeredFilters.Store(name, true)
		e.RegisterFilter(name, wrapFilter(fn))
	}
	addMediaFilters(reg)

	// --- translations ---
	reg("t", func(key any, st *state, args ...any) any {
		kw, _ := kwargs(args)
		k := str(key)
		if st == nil {
			return k
		}
		var v any
		var ok bool
		for _, lang := range []string{st.lang, st.c.defaultLang} {
			if v, ok = st.lookup(lang, k); ok {
				break
			}
		}
		// The merchant's own wording for this language (Translate › Theme texts).
		if st.translating() {
			if o, has := st.themeString(k); has {
				v, ok = o, true
			}
		}
		if !ok {
			return "translation missing: " + st.lang + "." + k
		}
		if m, isMap := v.(map[string]any); isMap { // pluralization
			pk := pluralKey(st.lang, toInt(kw["count"]), m)
			v = m[pk]
			if st.translating() {
				if o, has := st.themeString(k + "." + pk); has {
					v = o
				}
			}
		}
		s := str(v)
		for name, val := range kw {
			repl := str(val)
			if !strings.HasSuffix(k, "_html") {
				repl = esc(repl)
			}
			s = strings.ReplaceAll(s, "{{ "+name+" }}", repl)
			s = strings.ReplaceAll(s, "{{"+name+"}}", repl)
		}
		if strings.HasSuffix(k, "_html") || strings.HasSuffix(k, ".html") {
			return html(s)
		}
		return s
	})

	// --- money (minor units in, Sooquna-style strings out) ---
	money := func(code, trim, noSymbol bool) func(any, *state) string {
		return func(v any, st *state) string { return st.money(v, code, trim, noSymbol) }
	}
	reg("money", money(false, false, false))
	reg("money_with_currency", money(true, false, false))
	reg("money_without_trailing_zeros", money(false, true, false))
	reg("money_without_currency", money(false, false, true))

	// --- urls ---
	assetURL := func(v any, st *state) string {
		p := "assets/" + str(v)
		if st == nil {
			return ""
		}
		if st.appAssets != "" { // inside an app's block or embed
			return st.appAssets + str(v)
		}
		u := "/cdn/shop/t/" + st.c.id.String() + "/" + p
		if sha, ok := st.c.assets[p]; ok {
			u += "?v=" + sha[:12]
		}
		return u
	}
	reg("asset_url", assetURL)
	reg("asset_img_url", func(v any, st *state, _ ...any) string { return assetURL(v, st) })
	reg("global_asset_url", func(v any, st *state) string { return assetURL(v, st) })
	reg("sooquna_asset_url", func(v any, st *state) string { return assetURL(v, st) })
	reg("file_url", func(v any, st *state) string { return assetURL(v, st) })
	reg("file_img_url", func(v any, st *state, _ ...any) string { return assetURL(v, st) })
	// image_url returns the URL as an object that remembers its image, so
	// image_tag can add srcset and intrinsic size (as Sooquna's does).
	reg("image_url", func(v any, st *state, args ...any) any {
		kw, _ := kwargs(args)
		u := st.imageURL(v, kw)
		img := unsafe(v)
		if o, ok := img.(*Obj); ok && o.kind != "image" {
			img = firstImage(o)
		}
		return newObj("image_url", u, map[string]any{"__img": img, "__st": st, "__width": toInt(kw["width"]), "__height": toInt(kw["height"])})
	})
	// legacy img_url: '400x' / '400x300' / 'master'
	legacy := func(v any, st *state, args ...any) string {
		kw, pos := kwargs(args)
		if len(pos) > 0 {
			size := str(pos[0])
			if size != "master" && size != "original" {
				ws, hs, _ := strings.Cut(size, "x")
				kw["width"], _ = strconv.Atoi(ws)
				if hs != "" {
					kw["height"], _ = strconv.Atoi(hs)
				}
			}
		}
		return st.imageURL(v, kw)
	}
	reg("img_url", legacy)
	reg("product_img_url", legacy)
	reg("image_tag", func(src any, args ...any) any {
		kw, _ := kwargs(args)
		if o, ok := unsafe(src).(*Obj); ok && o.kind == "image_url" {
			st, _ := o.fields["__st"].(*state)
			if _, set := kw["width"]; !set && toInt(o.fields["__width"]) > 0 {
				kw["width"] = o.fields["__width"]
				kw["__max"] = o.fields["__width"]
			}
			if _, set := kw["height"]; !set && toInt(o.fields["__height"]) > 0 {
				kw["height"] = o.fields["__height"]
			}
			return html(st.imageTag(o.String(), o.fields["__img"], kw))
		}
		return html((*state)(nil).imageTag(str(src), src, kw))
	})
	reg("img_tag", func(src any, args ...any) any {
		_, pos := kwargs(args)
		alt := ""
		if len(pos) > 0 {
			alt = str(pos[0])
		}
		return html(`<img src="` + esc(str(src)) + `" alt="` + esc(alt) + `" loading="lazy">`)
	})
	reg("stylesheet_tag", func(v any, args ...any) any {
		kw, _ := kwargs(args)
		media := "all"
		if m := str(kw["media"]); m != "" {
			media = m
		}
		return html(`<link href="` + esc(str(v)) + `" rel="stylesheet" type="text/css" media="` + esc(media) + `">`)
	})
	reg("script_tag", func(v any) any { return html(`<script src="` + esc(str(v)) + `" defer></script>`) })
	reg("preload_tag", func(v any, args ...any) any {
		kw, _ := kwargs(args)
		as := str(kw["as"])
		return html(`<link href="` + esc(str(v)) + `" rel="preload" as="` + esc(as) + `"` + map[bool]string{true: " crossorigin", false: ""}[as == "font"] + `>`)
	})
	reg("link_to", func(text any, href any, args ...any) any {
		_, pos := kwargs(args)
		title := ""
		if len(pos) > 0 {
			title = ` title="` + esc(str(pos[0])) + `"`
		}
		return html(`<a href="` + esc(safeHref(str(href))) + `"` + title + `>` + esc(str(text)) + `</a>`)
	})
	reg("within", func(v any, st *state, coll any) string {
		u := str(v)
		if c, ok := unsafe(coll).(*Obj); ok && c.Str("url") != "" {
			return c.Str("url") + u
		}
		return u
	})
	reg("url_for_type", func(v any) string { return "/collections/types?q=" + url.QueryEscape(str(v)) })
	reg("url_for_vendor", func(v any) string { return "/collections/vendors?q=" + url.QueryEscape(str(v)) })
	reg("link_to_type", func(v any, _ *state) any {
		return html(`<a href="/collections/types?q=` + esc(url.QueryEscape(str(v))) + `">` + esc(str(v)) + `</a>`)
	})
	reg("link_to_vendor", func(v any, _ *state) any {
		return html(`<a href="/collections/vendors?q=` + esc(url.QueryEscape(str(v))) + `">` + esc(str(v)) + `</a>`)
	})
	reg("url_param_escape", func(v any) string { return url.QueryEscape(str(v)) })
	reg("url_escape", func(v any) string { return strings.ReplaceAll(url.PathEscape(str(v)), "%2F", "/") })
	reg("sort_by", func(u any, v any) string {
		return addQuery(str(u), "sort_by", str(v))
	})
	reg("handle", func(v any) string { return handleize(str(v)) })
	reg("handleize", func(v any) string { return handleize(str(v)) })

	// --- html ---
	reg("placeholder_svg_tag", func(v any, args ...any) any {
		_, pos := kwargs(args)
		class := ""
		if len(pos) > 0 {
			class = ` class="` + esc(str(pos[0])) + `"`
		}
		return html(`<svg` + class + ` xmlns="http://www.w3.org/2000/svg" viewBox="0 0 525 525" aria-hidden="true" preserveAspectRatio="xMidYMid slice">` +
			`<rect width="525" height="525" fill="currentColor" opacity=".08"/><path d="M190 310l50-60 40 45 30-30 55 70H180z" fill="currentColor" opacity=".25"/>` +
			`<circle cx="320" cy="200" r="22" fill="currentColor" opacity=".25"/></svg>`)
	})
	reg("time_tag", func(v any, st *state, args ...any) any {
		t, ok := parseTime(v)
		if !ok {
			return str(v)
		}
		_, pos := kwargs(args)
		format := "%b %d, %Y"
		if len(pos) > 0 {
			format = str(pos[0])
		}
		return html(`<time datetime="` + t.UTC().Format(time.RFC3339) + `">` + esc(st.dateString(t, format, "")) + `</time>`)
	})
	reg("date", func(v any, st *state, args ...any) string {
		t, ok := parseTime(v)
		if !ok {
			return str(v)
		}
		kw, pos := kwargs(args)
		format := "%b %d, %Y"
		if len(pos) > 0 {
			format = str(pos[0])
		}
		if f := str(kw["format"]); f != "" {
			format = map[string]string{"abbreviated_date": "%b %d, %Y", "basic": "%m/%d/%Y", "date": "%B %d, %Y", "on_date": "%B %d, %Y",
				"long": "%B %d, %Y at %I:%M %p", "short": "%d %b %H:%M"}[f]
		}
		return st.dateString(t, format, str(kw["calendar"]))
	})
	reg("json", func(v any) any {
		b, err := json.Marshal(unsafe(v))
		if err != nil {
			return html("null")
		}
		return html(safeJSON(b))
	})
	// escape and escape_once return trusted output: escaped once, not
	// again by autoescaping ({{ title | escape }} in attributes is common).
	reg("escape", func(v any) any { return html(esc(str(v))) })
	reg("escape_once", func(v any) any { return html(esc(htmlUnescape(str(v)))) })
	// newline_to_br adds <br /> to escaped text, or to trusted HTML as is
	// (unwrapped by hand: reg's wrapper would hide which it is).
	registeredFilters.Store("newline_to_br", true)
	e.RegisterFilter("newline_to_br", func(v any) any {
		_, trusted := v.(values.SafeValue)
		text := str(unsafe(v))
		if !trusted {
			text = esc(text)
		}
		return html(strings.ReplaceAll(text, "\n", "<br />\n"))
	})
	reg("highlight", func(v any, term any) any {
		s, t := esc(str(v)), esc(str(term))
		if t == "" {
			return html(s)
		}
		re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(t))
		return html(re.ReplaceAllStringFunc(s, func(m string) string { return `<strong class="highlight">` + m + `</strong>` }))
	})
	reg("weight_with_unit", func(v any, args ...any) string {
		g := float64(toInt(v))
		_, pos := kwargs(args)
		unit := "kg"
		if len(pos) > 0 && str(pos[0]) != "" {
			unit = str(pos[0])
		}
		switch unit {
		case "g":
			return fmt.Sprintf("%.0f g", g)
		case "lb":
			return fmt.Sprintf("%.2f lb", g/453.592)
		case "oz":
			return fmt.Sprintf("%.1f oz", g/28.3495)
		}
		return strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%.2f", g/1000), "0"), ".0") + " kg"
	})
	reg("format_address", func(v any, st *state) any {
		m, ok := unsafe(v).(map[string]any)
		if !ok {
			return ""
		}
		var lines []string
		for _, k := range []string{"name", "company", "address1", "address2", "regional", "city", "province", "zip", "country"} {
			s := str(m[k])
			if k == "regional" {
				s = regionalLine(m, st.lang)
			}
			if s != "" {
				lines = append(lines, esc(s))
			}
		}
		return html(strings.Join(lines, "<br>"))
	})
	reg("payment_type_svg_tag", func(v any, args ...any) any {
		label := map[string]string{"cod": "COD", "visa": "VISA", "master": "MC", "mastercard": "MC", "skipcash": "SkipCash", "apple_pay": "Pay",
			"mada": "mada", "american_express": "AMEX", "tabby": "tabby", "tamara": "tamara", "paylater": "PayLater"}[str(v)]
		if label == "" {
			label = str(v)
		}
		kw, _ := kwargs(args)
		class := esc(str(kw["class"]))
		return html(`<svg class="` + class + `" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 38 24" width="38" height="24" role="img" aria-label="` + esc(label) + `">` +
			`<rect x=".5" y=".5" width="37" height="23" rx="3" fill="#fff" stroke="#d4d4d4"/><text x="19" y="15.5" text-anchor="middle" font-family="system-ui,sans-serif" font-size="8" font-weight="700" fill="#222">` +
			esc(label) + `</text></svg>`)
	})
	reg("structured_data", func(v any, st *state) any {
		o, ok := unsafe(v).(*Obj)
		if !ok {
			return ""
		}
		var data map[string]any
		switch o.kind {
		case "product":
			var offers []any
			if vs, ok := o.Get("variants").([]any); ok {
				for _, vv := range vs {
					vo := vv.(*Obj)
					avail := "https://schema.org/OutOfStock"
					if a, _ := vo.Get("available").(bool); a {
						avail = "https://schema.org/InStock"
					}
					offers = append(offers, map[string]any{"@type": "Offer", "sku": vo.Str("sku"), "availability": avail,
						"price": amount(toInt(vo.Get("price")), st.sc.Currency, false), "priceCurrency": st.sc.Currency,
						"url": st.origin() + vo.Str("url")})
				}
			}
			data = map[string]any{"@context": "https://schema.org", "@type": "Product", "name": o.Str("title"), "brand": map[string]any{"@type": "Brand", "name": o.Str("vendor")},
				"description": stripTags(str(o.Get("description"))), "url": st.origin() + o.Str("url"), "offers": offers}
			if img := o.Get("featured_image"); img != nil {
				data["image"] = st.imageURL(img, map[string]any{"width": 1200})
			}
			// Review stars in search results (store feature "reviews").
			if r, ok := o.Get("rating").(float64); ok && r > 0 {
				data["aggregateRating"] = map[string]any{"@type": "AggregateRating", "ratingValue": r, "reviewCount": o.Get("rating_count"),
					"bestRating": 5, "worstRating": 1}
			}
		case "article":
			data = map[string]any{"@context": "https://schema.org", "@type": "Article", "headline": o.Str("title")}
		default:
			return ""
		}
		b, _ := json.Marshal(data)
		return html(`<script type="application/ld+json">` + safeJSON(b) + `</script>`)
	})

	// --- colors (hex in, hex/rgb out) ---
	// --- hashes (Sooquna's string filters) ---
	reg("md5", func(v any) string { h := md5.Sum([]byte(str(v))); return hex.EncodeToString(h[:]) })   //nolint:gosec // not for security
	reg("sha1", func(v any) string { h := sha1.Sum([]byte(str(v))); return hex.EncodeToString(h[:]) }) //nolint:gosec // not for security
	reg("sha256", func(v any) string { h := sha256.Sum256([]byte(str(v))); return hex.EncodeToString(h[:]) })

	reg("color_to_rgb", func(v any) string {
		r, g, b, ok := parseColor(str(v))
		if !ok {
			return str(v)
		}
		return fmt.Sprintf("rgb(%d, %d, %d)", r, g, b)
	})
	reg("color_brightness", func(v any) float64 {
		r, g, b, _ := parseColor(str(v))
		return math.Round((float64(r)*299+float64(g)*587+float64(b)*114)/1000*100) / 100
	})
	reg("color_modify", func(v any, prop any, val any) string {
		r, g, b, ok := parseColor(str(v))
		if !ok {
			return str(v)
		}
		n := toInt(val)
		switch str(prop) {
		case "red":
			r = int(n)
		case "green":
			g = int(n)
		case "blue":
			b = int(n)
		case "alpha":
			f, _ := strconv.ParseFloat(str(val), 64)
			return fmt.Sprintf("rgba(%d, %d, %d, %.2g)", r, g, b, f)
		}
		return toHex(r, g, b)
	})
	mix := func(v, other any, weight float64) string {
		r1, g1, b1, ok1 := parseColor(str(v))
		r2, g2, b2, ok2 := parseColor(str(other))
		if !ok1 || !ok2 {
			return str(v)
		}
		w := weight / 100
		m := func(a, b int) int { return int(math.Round(float64(a)*w + float64(b)*(1-w))) }
		return toHex(m(r1, r2), m(g1, g2), m(b1, b2))
	}
	reg("color_mix", func(v, other, weight any) string { return mix(v, other, float64(toInt(weight))) })
	reg("color_lighten", func(v, n any) string { return mix("#ffffff", v, float64(toInt(n))) })
	reg("color_darken", func(v, n any) string { return mix("#000000", v, float64(toInt(n))) })

	// --- fonts: the theme's own files (no external font service) ---
	reg("font_face", func(v any, st *state, _ ...any) any { return html("") })
	reg("font_url", func(v any, st *state) string { return "" })
	reg("font_modify", func(v any, _ ...any) any { return v })

	e.RegisterFilter("__loop", guardLoop)
	e.RegisterFilter("__captured", func(v any, st *state) any {
		if s, ok := v.(string); ok && st != nil && st.captured[s] {
			return html(s)
		}
		return v
	})

	// --- blank / empty (see preprocess) ---
	reg("__blank", func(v any) bool { return isEmpty(v, true) })
	reg("__empty", func(v any) bool { return isEmpty(v, false) })

	// --- misc compat ---
	reg("pluralize", func(n any, one, many any) string {
		if toInt(n) == 1 {
			return str(one)
		}
		return str(many)
	})
	reg("default_pagination", func(v any, _ ...any) any {
		p, ok := unsafe(v).(*Obj)
		if !ok {
			return ""
		}
		var b strings.Builder
		if prev, ok := p.Get("previous").(map[string]any); ok {
			b.WriteString(`<span class="prev"><a href="` + esc(str(prev["url"])) + `">&laquo;</a></span> `)
		}
		if parts, ok := p.Get("parts").([]any); ok {
			for _, pt := range parts {
				m := pt.(map[string]any)
				if l, _ := m["is_link"].(bool); l {
					b.WriteString(`<span class="page"><a href="` + esc(str(m["url"])) + `">` + esc(str(m["title"])) + `</a></span> `)
				} else {
					b.WriteString(`<span class="page current">` + esc(str(m["title"])) + `</span> `)
				}
			}
		}
		if next, ok := p.Get("next").(map[string]any); ok {
			b.WriteString(`<span class="next"><a href="` + esc(str(next["url"])) + `">&raquo;</a></span>`)
		}
		return html(b.String())
	})
	reg("sort_natural", func(v any, args ...any) []any { // keep stable natural order for objects too
		arr := toAnySlice(unsafe(v)) // split gives []string
		_, pos := kwargs(args)
		out := append([]any{}, arr...)
		key := ""
		if len(pos) > 0 {
			key = str(pos[0])
		}
		sort.SliceStable(out, func(i, j int) bool {
			return strings.ToLower(propStr(out[i], key)) < strings.ToLower(propStr(out[j], key))
		})
		return out
	})
}

// toAnySlice is v's items as []any (nil when v isn't a list).
func toAnySlice(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

func propStr(v any, key string) string {
	if key == "" {
		return str(v)
	}
	switch t := v.(type) {
	case *Obj:
		return str(t.Get(key))
	case map[string]any:
		return str(t[key])
	}
	return ""
}

func safeHref(u string) string {
	l := strings.ToLower(strings.TrimSpace(u))
	if strings.HasPrefix(l, "javascript:") || strings.HasPrefix(l, "data:") || strings.HasPrefix(l, "vbscript:") {
		return "#"
	}
	return u
}

func addQuery(u, k, v string) string {
	p, err := url.Parse(u)
	if err != nil {
		return u
	}
	q := p.Query()
	q.Set(k, v)
	p.RawQuery = q.Encode()
	return p.String()
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

func stripTags(s string) string {
	return strings.TrimSpace(htmlUnescape(tagRe.ReplaceAllString(s, " ")))
}

func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&#34;", `"`, "&quot;", `"`, "&#39;", "'").Replace(s)
}

func parseColor(s string) (r, g, b int, ok bool) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "#"))
	switch len(s) {
	case 3:
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	case 6:
	default:
		return 0, 0, 0, false
	}
	n, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	return int(n >> 16), int(n >> 8 & 0xff), int(n & 0xff), true
}

func toHex(r, g, b int) string {
	c := func(x int) int { return max(0, min(255, x)) }
	return fmt.Sprintf("#%02x%02x%02x", c(r), c(g), c(b))
}

func parseTime(v any) (time.Time, bool) {
	switch t := unsafe(v).(type) {
	case time.Time:
		return t, true
	case *time.Time:
		if t != nil {
			return *t, true
		}
	case string:
		if t == "now" || t == "today" {
			return time.Now(), true
		}
		for _, f := range []string{time.RFC3339Nano, time.RFC3339, time.DateOnly, time.DateTime} {
			if p, err := time.Parse(f, t); err == nil {
				return p, true
			}
		}
	case int64:
		return time.Unix(t, 0), true
	}
	return time.Time{}, false
}

func (st *state) inZone(t time.Time) time.Time {
	if st == nil {
		return t
	}
	if loc, err := time.LoadLocation(st.sc.Timezone); err == nil {
		return t.In(loc)
	}
	return t
}

// names reads month or day names from the catalog (date.month.1…12,
// date.day.0…6).
func names(lang, prefix string, from, to int) []string {
	out := make([]string, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, msgs.T(lang, fmt.Sprintf("%s%d", prefix, i)))
	}
	return out
}

// strftime implements the Ruby/Liquid date format directives themes use,
// with month and day names in the page's language (locales/<code>.json).
func strftime(t time.Time, f, lang string) string {
	months, days := names(lang, "date.month.", 1, 12), names(lang, "date.day.", 0, 6)
	abbr, _ := strconv.Atoi(msgs.T(lang, "date.abbreviate")) // letters in short names; 0: not shortened
	short := func(s string) string {
		if abbr <= 0 || len([]rune(s)) <= abbr {
			return s
		}
		return string([]rune(s)[:abbr])
	}
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		if f[i] != '%' || i == len(f)-1 {
			b.WriteByte(f[i])
			continue
		}
		i++
		switch f[i] {
		case 'Y':
			b.WriteString(strconv.Itoa(t.Year()))
		case 'y':
			fmt.Fprintf(&b, "%02d", t.Year()%100)
		case 'm':
			fmt.Fprintf(&b, "%02d", int(t.Month()))
		case 'B':
			b.WriteString(months[t.Month()-1])
		case 'b', 'h':
			b.WriteString(short(months[t.Month()-1]))
		case 'd':
			fmt.Fprintf(&b, "%02d", t.Day())
		case 'e', '-':
			if f[i] == '-' && i+1 < len(f) {
				i++
				switch f[i] {
				case 'd', 'e':
					b.WriteString(strconv.Itoa(t.Day()))
				case 'm':
					b.WriteString(strconv.Itoa(int(t.Month())))
				case 'H':
					b.WriteString(strconv.Itoa(t.Hour()))
				case 'I', 'l':
					b.WriteString(strconv.Itoa((t.Hour()+11)%12 + 1))
				}
				continue
			}
			b.WriteString(strconv.Itoa(t.Day()))
		case 'A':
			b.WriteString(days[t.Weekday()])
		case 'a':
			b.WriteString(short(days[t.Weekday()]))
		case 'H':
			fmt.Fprintf(&b, "%02d", t.Hour())
		case 'I':
			fmt.Fprintf(&b, "%02d", (t.Hour()+11)%12+1)
		case 'l':
			b.WriteString(strconv.Itoa((t.Hour()+11)%12 + 1))
		case 'M':
			fmt.Fprintf(&b, "%02d", t.Minute())
		case 'S':
			fmt.Fprintf(&b, "%02d", t.Second())
		case 'p':
			b.WriteString(msgs.T(lang, map[bool]string{true: "date.pm", false: "date.am"}[t.Hour() >= 12]))
		case 'Z':
			b.WriteString(t.Format("MST"))
		case 'z':
			b.WriteString(t.Format("-0700"))
		case 's':
			b.WriteString(strconv.FormatInt(t.Unix(), 10))
		case 'j':
			fmt.Fprintf(&b, "%03d", t.YearDay())
		case '%':
			b.WriteByte('%')
		default:
			b.WriteByte('%')
			b.WriteByte(f[i])
		}
	}
	return b.String()
}

// pluralKey picks the CLDR plural category for any language (zero, one,
// two, few, many, other), falling back to "other" when the theme's
// translation doesn't have that form. An explicit zero form is used for 0
// in every language (Sooquna's behaviour).
func pluralKey(lang string, n int64, m map[string]any) string {
	cat := "other"
	if _, ok := m["zero"]; ok && n == 0 {
		return "zero"
	}
	abs := n
	if abs < 0 {
		abs = -abs
	}
	switch plural.Cardinal.MatchPlural(language.Make(lang), int(abs), 0, 0, 0, 0) {
	case plural.Zero:
		cat = "zero"
	case plural.One:
		cat = "one"
	case plural.Two:
		cat = "two"
	case plural.Few:
		cat = "few"
	case plural.Many:
		cat = "many"
	case plural.Other:
	}
	if _, ok := m[cat]; ok {
		return cat
	}
	return "other"
}

var _ = uuid.Nil

// isEmpty: Sooquna's empty ("" / [] / {}) and blank (also nil, false and
// whitespace).
func isEmpty(v any, blank bool) bool {
	switch t := unsafe(v).(type) {
	case nil:
		return blank
	case string:
		if blank {
			return strings.TrimSpace(t) == ""
		}
		return t == ""
	case bool:
		return blank && !t
	case []any:
		return len(t) == 0
	case []string:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	case *Obj:
		if t == nil {
			return blank
		}
		if t.iter != nil {
			return len(t.list()) == 0
		}
		return t.kind == "image_url" && t.String() == ""
	}
	return false
}

// regionalLine is an address's regional fields ("Zone 56, Street 950,
// Building 12") from its extra values, in the page's language.
func regionalLine(m map[string]any, lang string) string {
	extra, _ := m["extra"].(map[string]any)
	if len(extra) == 0 {
		return ""
	}
	a := address.Address{CountryCode: str(m["country_code"]), Extra: map[string]string{}}
	for k, v := range extra {
		a.Extra[k] = str(v)
	}
	return a.RegionalLine(lang)
}

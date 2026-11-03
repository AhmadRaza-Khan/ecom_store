# Theme notes: Sahil, Sufra, Anbar and Dukkan

Notes for `new_themes.md`. **Scope:** **Sufra** was built first, by Ahmad's decision of 2026-10-23. Hareer was dropped because it overlaps Sahil (Sahil's manifest already targets fashion and lifestyle). **Anbar** was added on 2026-11-02 and **Dukkan** on 2026-11-03, each when Ahmad asked for the next theme. All four themes in the spec's scope are now done (Hareer dropped).

## 0. How the theme system works (from Sahil)

1. **Where Sahil lives.** `themes/sahil/` (about 130 files) has the following structure:
   - **Manifest and settings:** `theme.json`, `config/settings_schema.json` and `config/settings_data.json` (presets).
   - **Layouts:** `layout/theme.liquid` and `password.liquid`.
   - **Templates:** 15 JSON templates in `templates/`.
   - **Sections and blocks:** 38 sections (plus the header and footer groups) and 36 theme blocks.
   - **Snippets:** 22.
   - **Locales:** `en.default`, `ar`, the two `.schema` files and `ar.content.json`.
   - **Assets:** `base.css`, `theme.js`, feature scripts and self-hosted fonts.

   There are no preview images.
2. **Contract.** This is Online Store 2.0:
   - JSON templates and section groups; sections and blocks with a `{% schema %}`;
   - theme blocks (`@theme`) with `content_for 'blocks'`;
   - `capability` on sections, blocks and settings groups, to hide them while a store feature is off.

   The renderer is `internal/render`, and the spec is in `internal/theme/spec`. Settings are stored per installed theme copy, in `config/settings_data.json` and the template JSON files.
3. **Data.** Themes can use:
   - shop, product, variant, collection, cart, line item, customer, menus and pages;
   - metafields, tags, line-item properties, cart note and attributes;
   - `features.*` and `shop.enabled_payment_types`;
   - filters and predictive search.

   `variant.inventory_quantity` is only "available" (`internal/render/drops.go`), so low-stock counts aren't real numbers.
4. **Merchant controls.** Sahil offers:
   - logo; three colour schemes plus a brand colour; heading and body sizes;
   - layout (width, spacing, radius, buttons); product cards;
   - badges, wishlist, reviews, stock status, cart, social links, search;
   - presets: Sand, Night and Bloom.

   Sufra has the same controls, and more.
5. **Checkout** belongs to the platform. Themes style the cart and hand off to `/checkout`.
6. **Arabic and RTL.** `lang` and `dir` come from `request.locale`. Layouts use logical CSS properties throughout, and fonts are split by script so English pages never load Arabic files. The EN/عربي switch is the `language-links` snippet.
7. **Registration.** A theme is a folder embedded by `themes/embed.go`. `migrate up` loads it into the `library_*` tables. Merchants add it from **Online Store › Themes › Add theme**. New stores get the theme whose manifest says `"default": true` (Sahil).
8. **Switching themes.** Each installed theme is its own copy, with its own templates and settings. Switching doesn't move sections between themes. A section type a theme doesn't have isn't rendered.
9. **Assets.** Assets are plain files with no build step, served at `/cdn/shop/t/{theme}/assets/…`. There is no shared component library between themes.

   | Theme | `base.css` (gzipped) | `theme.js` (gzipped) | Fonts preloaded |
   |---|---|---|---|
   | Sahil | 10.0 KB | 7.3 KB | Geist latin 29 KB |
   | Sufra | 12.6 KB | 8.5 KB | Nunito Sans latin 31 KB, plus Cairo 31 KB on Arabic pages |
   | Anbar | 12.8 KB | 7.7 KB | Figtree latin 20 KB, plus Tajawal 9 KB on Arabic pages |
   | Dukkan | 12.6 KB | 8.0 KB (+ compare.js 1.8 KB when compare is on) | Archivo latin 35 KB, plus Noto Kufi Arabic 44 KB on Arabic pages |

10. **Platform features** that matter for theme design:

    | Feature | On the platform | How Sufra uses it |
    |---|---|---|
    | Compare-at price | Yes | Sale price and badge |
    | Bundles | No | Not used |
    | Gift message | Yes, at checkout (`features.gift_message`) | Cart hint |
    | Line-item properties | Yes | Special request block |
    | Delivery slots | Yes, chosen at checkout | Ordering steps text |
    | Store-wide minimum order | No | A minimum-order notice setting, as text only |
    | Reviews | Yes | Card stars |
    | Wishlist | Yes | Kept from Sahil |
    | Filters | Yes | Collection filters |
    | Predictive search | Yes | Header search field |
    | Multi-currency | No (one store currency) | — |
    | Pay later | Yes (`paylater`) | Not used |
    | WhatsApp | Theme setting and sections | Footer band, chat button |
    | Payment types | `shop.enabled_payment_types` | Payment icons, cash on delivery badge |

## 3. Differentiation axes

| Axis | Sahil | Sufra |
|---|---|---|
| Mood | Calm, image-led lifestyle | Warm, appetising, casual |
| Base | Sand cream, dark ink | Light cream `#FFF8EF`, white cards |
| Display type | System serif or sans (Iowan/Palatino, Geist) | Fraunces 600, soft serif / Lalezar in Arabic |
| Radius | 6px | 16px, pill buttons |
| Grid density | 4 per row, portrait 3:4 | 2 per row on phones, cards with quick add; menu rows |
| Image ratio | Portrait 3:4 | Square, or 4:3 / portrait as options |
| Header | Logo, nav, icon search that opens a panel | Logo, always-visible search field, delivery pill; navigation as pill links on a second row |
| Product card | Image (second image on hover), name, price, quick add | Image, name, a line of description, dietary icons, price, Add → − n + |
| PDP layout | Stacked full-height gallery, sticky info | Compact: square gallery beside options, note, quantity, add; labels and allergens below |
| Motion | Fades, slight image zoom | Snappy: card lift, button press, count bump, pop-in stepper and cart bar |
| Primary CTA | Solid dark, square-ish | Bright paprika, fully rounded |

Sufra differs from Sahil on all 11 axes; the spec asks for at least 6.

## Gaps and decisions (Sufra)

**Signature sections, all backed by real data:**
- **Menu.** A section with one collection per block, sticky chips and scroll tracking. It's also used by the `page.menu` template, and the collection page can show menu rows.
- **Dietary labels.** Driven by tags (`diet:*`, any letter case). The tag convention is in the theme settings and in the docs page `themes/sufra.md`.
- **Quick add stepper.** Uses the existing cart API (`/cart/add.js` and `/cart/change.js`). Several fast taps send one change.
- **Phone cart bar.** Its own section (`cart-bar`), re-rendered with the cart drawer through the section rendering API, so the total uses the server's money format in both languages.

**Gaps:**

| Item | Decision | Reason |
|---|---|---|
| Delivery pill | Text the merchant sets | The platform has no per-store ETA or zone data the theme can read. |
| Minimum order | A text notice in the cart, with no enforcement claimed | There's no store-wide minimum order. |
| Order ahead / delivery date | No theme UI | Delivery slots are chosen at checkout; the default "How ordering works" text points there. |
| Recoleta-style alternate font | Young Serif (OFL) + Tajawal | Recoleta isn't openly licensed. |
| Onboarding suggestion by business type | Not added | Onboarding doesn't read a manifest field for it, and `Manifest` has no such field. |

**Changes outside the theme folder:**
- `themes/embed.go` registers Sufra.
- `internal/render/theme_check_test.go` now checks every library theme.
- `internal/adminapi/sufra_test.go` is a new end-to-end test.
- `internal/sample` (demo data):
  - a **From our kitchen** collection, with Kunafa Tray, Saffron & Cardamom Cake, Fresh Luqaimat and Karak & Pastries;
  - `diet:*` tags on the grocery products;
  - two picture kinds, `tray` and `cake`.
- **Admin theme picker** (`web/admin/src/routes/online-store/Themes.tsx`): it shows real screenshots for library themes that have them (`public/theme-previews/`). Other themes keep the drawn card.
- **Marketing:**
  - the screenshots are exported to `web/marketing/public/themes/sufra/`;
  - there's a new docs page and changelog entry.

  The home page `StoreSwitcher` still shows Sahil's three styles: switching it to real themes is a marketing change for later.

No renderer, API, admin editor or checkout code changed.

## Anbar (oud, fragrance, bakhoor, beauty, gifting)

Built 2026-11-02 from Sahil's files, like Sufra: same contract, same settings surface plus more. Theme folder `themes/anbar`.

### Differentiation axes

| Axis | Sahil | Sufra | Anbar |
|---|---|---|---|
| Mood | Calm, image-led lifestyle | Warm, appetising, casual | Rich, dark, ceremonial |
| Base | Sand cream, dark ink | Light cream, white cards | Near-black `#14100D`, warm ivory text; light Pearl preset |
| Display type | System serif or sans | Fraunces / Lalezar | Bodoni Moda / Reem Kufi (alt: Cormorant / Amiri) |
| Radius | 6px | 16px, pill buttons | 2px |
| Grid density | 4 per row, portrait 3:4 | 2 per row on phones, quick add | 3 per row, products centred on a lighter tile |
| Image ratio | Portrait 3:4 | Square, 4:3 or portrait | Square (product on a tile), 4:5 option |
| Header | Logo, nav, icon search | Logo, search field, delivery pill | Logo centred over a centred menu row; transparent over the hero, gold rule on scroll |
| Product card | Image (hover image), name, price | Image, name, description, dietary icons, stepper | Centred: image on a tile, serif name, notes line, price, gold Gift badge |
| PDP layout | Stacked gallery, sticky info | Compact: gallery beside options | Centred gallery, centred details below, then scent notes and story bands |
| Motion | Fades, slight zoom | Snappy lifts and pops | Slow: hero settles, sections fade up (setting; off with reduced motion) |
| Primary CTA | Solid dark | Bright paprika, rounded | Gold-filled, letter-spaced (Latin) |

Anbar differs from Sahil and from Sufra on all 11 axes.

### Signature sections and data

- **Scent notes** (`scent-notes`): product metafields `fragrance.top`, `fragrance.heart`, `fragrance.base` (single line text). On product pages it shows that product; elsewhere a product picked in the settings. Hidden when empty (the editor shows a hint).
- **Notes line on cards:** `fragrance.heart`, else `fragrance.top` (theme setting).
- **Occasions** (`occasion-grid`): 2–4 tiles, each a title, caption and merchant-chosen collection.
- **Gift sets** (`gift-sets`): a collection's products as boxed sets; "what's inside" is the product description.
- **Gift badge:** products with the gift tag (theme setting, default `gift`).
- **Product story** (`product-story`): alternating bands; each can read a product metafield (`namespace.key`) instead of its text. The default product page reads `fragrance.how_to_use`.
- **Gift message hint** in the cart, only while the platform's `gift_message` feature is on.

### Gaps and decisions

| Item | Decision | Reason |
|---|---|---|
| Bundles / build-a-box | Not built; gift sets are a styled collection | No bundles on the platform. |
| Gift wrapping | Not offered | No gift-wrap option; the platform has a gift **message** at checkout, which the cart hint and default announcement point to. |
| Scent notes in Arabic | Shown as written | Metafields hold one value, not one per language. |
| Occasion data | Merchant-chosen collections | There's no occasion field; collections are the real data. |
| Default copy | No testimonials or claims in the home page | Sahil's sample testimonials were left out; announcement texts only promise platform features (gift message, cash on delivery). |
| Gold hairline in Pearl (2.2:1) | Kept, decorative only | Gold never carries text, focus rings or input borders on light grounds; text on gold passes (6.7:1). Every other text pair in all three presets passes AA (checked with a script). |

**Changes outside the theme folder:** `themes/embed.go`; `internal/adminapi/anbar_test.go` (end-to-end) and the library order in `sufra_test.go`; sample data (`fragrance.*` notes on the beauty products, with storefront-visible definitions); admin picker previews (`web/admin/public/theme-previews/anbar-*`); marketing (themes page section, docs page `docs/themes/anbar`, changelog, screenshots in `web/marketing/public/themes/anbar/`). No renderer, API, admin editor or checkout code changed.

**Fonts (all SIL Open Font License 1.1, Fontsource subsets):** Bodoni Moda (variable, latin), Figtree (variable, latin), Reem Kufi (variable, arabic), Tajawal 400/700 (arabic), Cormorant (variable, latin, alternate pairing), Amiri 400/700 (arabic, alternate pairing; 100 KB each, loaded only on Arabic pages with that pairing).

**Images:** no photographs ship; previews are screenshots of a local store seeded with the beauty sample data (generated art). Replace with real photography: the hero, "A house built on scent", the occasion tiles and the preview screenshots.

**Arabic:** `locales/ar.json` carries `anbar._review: NEEDS NATIVE REVIEW`; `ar.content.json` has the Arabic for every default template text.

## Dukkan (electronics, accessories, general retail, large catalogues)

Built 2026-11-03 from Sahil's files, like Sufra and Anbar: same contract, same settings surface plus more. Theme folder `themes/dukkan`.

### Differentiation axes

| Axis | Sahil | Sufra | Anbar | Dukkan |
|---|---|---|---|---|
| Mood | Calm, image-led | Warm, casual | Rich, dark, ceremonial | Crisp, efficient, informative |
| Base | Sand cream | Light cream | Near-black | Pure white and cool grey `#F4F5F7` |
| Display type | System serif or sans | Fraunces / Lalezar | Bodoni Moda / Reem Kufi | Archivo (Archivo Narrow figures) / Noto Kufi Arabic |
| Radius | 6px | 16px, pills | 2px | 8px |
| Grid density | 4 per row | 2 per row on phones | 3 per row | 4–5 per row, compact bordered cards |
| Image ratio | Portrait 3:4 | Square, 4:3 | Square on a tile | Square, product on light grey |
| Header | Logo, nav, icon search | Search field, delivery pill | Centred logo over menu row, transparent | Logo, wide search bar with suggestions, mega menu row |
| Product card | Image, name, price | Description, dietary icons, stepper | Notes line, gift badge | Title, 2–3 key specs, price, stock, rating if real, Compare tick |
| PDP layout | Stacked gallery, sticky info | Compact | Centred, story bands | Gallery and buy box, then tabs (Overview, Specs, In the box, Warranty) |
| Motion | Fades | Snappy | Slow reveals | Minimal, functional |
| Primary CTA | Solid dark | Paprika, rounded | Gold | Solid blue, high contrast |

Dukkan differs from each of the other three on all 11 axes.

### Signature parts and data

- **Spec table:** product metafield `specs.table` (multi-line text, one `Label: value` per line). Product tabs show it in full, cards show the first lines (theme setting, 0–4), compare lines products up by label. `specs.in_box` (multi-line) fills the In the box tab; `specs.warranty` (the existing electronics convention) fills the Warranty tab and adds a row.
- **Compare:** up to 3 products, picks kept in `localStorage` (wrapped in try/catch). Each product's `?view=compare` page (template `product.compare`, `layout: false`, the same mechanism as Sahil's quick view) gives its specs. Only products with a spec table get the tick. Theme setting to turn it off.
- **Mega menu:** from the store menu, 3 levels; an optional picture under one named top item (header settings).
- **Filters:** the platform's storefront filters, as a sidebar (desktop) and a bottom sheet (phones; Escape closes, focus returns); a setting switches back to Sahil's dropdowns.
- **Badges:** Deal from compare-at price, New from the publish date, low stock as in Sahil. Stock text on cards is availability only (in stock / sold out).
- **Installments line:** only when `tabby`, `tamara` or `paylater` is among the store's enabled payment types.
- **Payment row:** the store's enabled payment types (`shop.enabled_payment_types`).

### Gaps and decisions

| Item | Decision | Reason |
|---|---|---|
| Rating on cards | Shown only when the product has reviews (Sahil's behaviour) | No fake ratings. |
| "Best sellers" | A merchant-chosen collection (demo: Audio favourites) | There's no sales-rank collection to read. |
| Brand strip | Names (logos uploaded by the merchant); demo uses the sample's invented vendors | No real brand names. |
| Category tiles | 4 in the demo (the electronics sample has 4 collections); up to 12 | The spec's 8 needs collections the sample doesn't have. |
| In-stock green | `#157F4F` instead of the spec's `#1A8F5A` | `#1A8F5A` is 3.8:1 on the grey surface; `#157F4F` passes AA (4.6:1 and up) everywhere. |
| Specs in Arabic | Shown as written, each line in its own direction (`dir="auto"`) | Metafields hold one value; mixed English lines on Arabic pages stay readable. |
| Compare without specs | No tick | Nothing to compare. |

**Changes outside the theme folder:** `themes/embed.go`; `internal/adminapi/dukkan_test.go` (end-to-end) and the library order in `sufra_test.go`; `e2e/tests/theme-editor-dukkan.spec.ts` (drag and drop in the editor); sample data (`specs.table`, `specs.in_box` on 12 electronics products, storefront-visible definitions); admin picker previews; marketing (themes page section, docs page `docs/themes/dukkan`, changelog, screenshots in `web/marketing/public/themes/dukkan/`). No renderer, API, admin editor or checkout code changed, and Sahil, Sufra and Anbar are untouched.

**Fonts (SIL Open Font License 1.1, Fontsource):** Archivo (variable, latin), Archivo Narrow (variable, latin), Noto Kufi Arabic 400/700 (static: 44 KB each instead of the 124 KB variable file), Inter (variable, latin, alternate pairing) with IBM Plex Sans Arabic 400–600 (from Sahil).

**Arabic:** `locales/ar.json` carries `dukkan._review: NEEDS NATIVE REVIEW`; `ar.content.json` covers the default template text.

## Fonts (all self-hosted, SIL Open Font License 1.1)

| Font | Used for | Licence |
|---|---|---|
| Fraunces (variable weight, latin) | Headings | OFL 1.1 |
| Nunito Sans (variable weight, latin) | Body | OFL 1.1 |
| Lalezar (arabic) | Arabic headings | OFL 1.1 |
| Cairo (variable weight, arabic) | Arabic body | OFL 1.1 |
| Young Serif (latin) | Alternate pairing, headings | OFL 1.1 |
| Tajawal 400/700 (arabic) | Alternate pairing, Arabic | OFL 1.1 |

The files are the Fontsource subsets.

## Images

- The theme ships no photographs; empty image settings show placeholders.
- The demo products use the sample module's generated art (`internal/sample/art`), which we own.
- The admin and marketing previews are screenshots of a local seeded store (grocery data, generated art).

Replace with real photography: the hero banner, the "Cooked like at home" image, and the preview screenshots once a store with real food photos exists.

## Arabic

- `locales/ar.json` carries `sufra._review: NEEDS NATIVE REVIEW`, because the JSON format doesn't allow comments.
- `locales/ar.content.json` is the Arabic for the default template text. The Arabic was written by the developer, in Modern Standard Arabic.
- Plurals use the Arabic forms (one, two, few, many, other).

## Sahil bugs found (reported, not fixed here)

1. **Hero with no image is far too tall.** `.banner__media` is in the grid flow, so the placeholder SVG sets the banner's height and pushes the heading off screen. Fixed in Sufra's copy by positioning the media absolutely.
2. **The quantity box stretches full width** on product pages. `input[type="number"] { width: 100% }` outranks `.quantity__input`. Fixed in Sufra's copy.
3. **Cart lines hide any property containing `_`.** `cart-items.liquid` uses `contains '_'`; it should only hide names that start with `_`.
4. **Renderer: `strip_html` leaves entities in, then output escapes them.** Sahil's article excerpts show `&#39;`. Sufra works around it with `strip_html | truncatewords | escape_once`. A renderer fix would be to decode entities in `strip_html`.
5. **Platform: a theme published after a language was added has no translated sample text.** Default translations come from the live theme's `ar.content.json` only when a language is added. Workaround: `sooqunactl localize seed <store>`. Proposal: seed the published theme's content translations on publish.

6. **Sticky add-to-cart bar stays shown after a jump to the top** (Sahil and Sufra). It only re-checks when the main button enters or leaves view; a jump from below the button to above it never crosses it. Fixed in Anbar's copy (it also checks on scroll).
7. **Platform: `sooqunactl localize seed` doesn't refresh the page cache.** The translations it adds appear only after the cached pages expire (up to 5 minutes); it should bump the store's cache epoch like other storefront changes.
8. **Slideshow content stretches over the whole slide** (Sahil, probably Sufra and Anbar too). Since the hero fix gave `.banner__content` the banner's height, a slide (which has no position class) stretches its box: heading, text and button spread over the slide and the button grows tall. Fixed in Dukkan's copy (`align-items: center` on slides, `align-content: start` on the box); not changed in the other themes.

## Open items for Ahmad

- Native Arabic review of the Sufra strings and demo text.
- Real food photography for the demo and the previews, or approval of the generated art.
- Whether Sufra is free on every plan (it is now, like Sahil).
- Whether to fix Sahil bugs 1–3 and platform items 4–5.
- Hareer: dropped. Anbar and Dukkan: built.
- Native Arabic review of the Dukkan strings and demo text; real product photography.
- Whether to fix bug 8 in Sahil, Sufra and Anbar.
- Native Arabic review of the Anbar strings and demo text; real fragrance photography.
- Whether to fix Sahil/Sufra bug 6 and platform item 7.
- Measured performance: no Lighthouse run here. Sufra's CSS and JS are a little larger than Sahil's (see the sizes table in §0, item 9), which is within the spec's 50 KB budget but over its "no bigger than Sahil" target.

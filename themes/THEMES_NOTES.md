# Theme notes: Sahil and Sufra

Notes for `new_themes.md`. **Scope:** only **Sufra** is built, by Ahmad's decision of 2026-10-23. Hareer was dropped because it overlaps Sahil (Sahil's manifest already targets fashion and lifestyle), and Anbar and Dukkan are deferred.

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

## Open items for Ahmad

- Native Arabic review of the Sufra strings and demo text.
- Real food photography for the demo and the previews, or approval of the generated art.
- Whether Sufra is free on every plan (it is now, like Sahil).
- Whether to fix Sahil bugs 1–3 and platform items 4–5.
- Hareer: dropped. Anbar and Dukkan: build later if wanted.
- Measured performance: no Lighthouse run here. Sufra's CSS and JS are a little larger than Sahil's (see the sizes table in §0, item 9), which is within the spec's 50 KB budget but over its "no bigger than Sahil" target.

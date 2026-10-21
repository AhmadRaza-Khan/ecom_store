# Suqoona storefront themes — 4 new starter themes

You are adding **four new default storefront themes** to Suqoona, a store-builder platform for Gulf merchants (Qatar first). One theme already exists: **Sahil** (ساحل). The new themes must plug into the same theme system as Sahil, offer the same merchant controls, and look and feel clearly different. Each theme targets a different type of business.

The four themes:

| Theme | Arabic | For | One-line direction |
|---|---|---|---|
| **Hareer** | حرير ("silk") | Fashion, abaya, modest wear, jewellery | Editorial, quiet and image-led, with a serif display face and large photography |
| **Anbar** | عنبر ("amber") | Fragrance, oud, bakhoor, beauty, gifting | Dark luxury, with warm gold accents, slow motion and gift-focused merchandising |
| **Sufra** | سفرة ("dining spread") | Home kitchens, sweets, cafés, bakeries, groceries | Warm and friendly, menu-style browsing, fast add-to-cart, delivery-first |
| **Dukkan** | دكان ("shop") | Electronics, accessories, general retail, large catalogues | Dense and practical, with strong filters, spec tables and clear price/stock |

Sahil stays the general-purpose default. If §0 shows that Sahil already covers one of these directions closely, stop and propose a replacement direction (for example **Bayt** بيت, home & décor) instead of building a near-duplicate.

---

## 0. Read before writing any code

Study Sahil and the theme system end to end. Write the answers into `themes/THEMES_NOTES.md` (or next to wherever Sahil lives), then **stop for review**.

1. **Where Sahil lives** and its full file tree: manifest/config, layouts, templates, sections, blocks/snippets, styles, scripts, locales, assets, preview images.
2. **The theme contract.** How the storefront renderer discovers, loads and renders a theme. Cover the template types (home, collection, product, cart, search, page, blog/article if any, 404, customer account pages if themes own them), the section/block registry, and how section settings are declared (schema format) and stored per store.
3. **Data available to themes.** The product, variant, collection, cart, customer and store objects, plus metafields/custom fields, tags, line-item properties, menus and store settings. List what exists. **The new themes may only use data that exists.**
4. **Merchant controls.** What the editor lets merchants change in Sahil: colours, fonts, logo, section order, section settings, presets, and anything else. The new themes expose the same control surface or more, never less.
5. **Checkout ownership.** Is checkout rendered by the theme or by the platform? If the platform owns it, themes only style the cart and the handoff.
6. **Arabic/RTL.** How Sahil handles `lang`/`dir`, Arabic fonts, mirrored icons, and the EN/عربي switch. Note any RTL bugs you find in Sahil (report them; don't fix them here).
7. **Registration and seeding.** How a theme becomes selectable: registry entry, DB seed, theme picker thumbnails in admin, default demo content for new stores.
8. **Theme switching.** What happens to a store's saved sections and settings when the merchant switches themes. How unknown section types are handled.
9. **Build and performance.** How theme CSS/JS is built and served, the current performance numbers for Sahil (LCP, JS size, CSS size), and any shared component library between themes.
10. **Platform features that affect theme design.** Check whether each of these exists: discounts/compare-at prices, bundles, gift wrap/gift message, pre-orders or delivery-date selection, delivery zones/fees, minimum order value, product reviews, wishlist, product filtering API, search, multi-currency, installments (e.g. any BNPL), WhatsApp order button, COD/SkipCash/QNB badges at checkout.

Any feature a theme section below depends on that is **not** in this list gets dropped or degraded (see §1). Record each decision in `THEMES_NOTES.md` under **Gaps**.

---

## 1. Hard rules

- **Same contract as Sahil.** Each theme is a peer of Sahil: same folder shape, same manifest format, same schema format, same registry. **Do not change the storefront renderer, the API, the admin editor, or checkout.** If a theme cannot reach its design without an engine change, write the proposal in `THEMES_NOTES.md` and stop. Do not work around it with hacks.
- **Don't modify Sahil's behaviour or look.** You may extract shared primitives (price formatting, image component, cart drawer logic, RTL helpers) into a shared package **only if** that pattern already exists or you propose it at the §0 pause and it is approved. Sahil must render pixel-identical afterwards.
- **Really different, not recoloured.** Each new theme must differ from Sahil and from the others on at least **six** of the axes in §3. A palette swap on Sahil's layout fails review.
- **No copying other platforms' themes.** Do not reproduce other platforms' themes (Dawn, Horizon, etc.): their layouts, section names or demo copy, or any paid theme. Original layouts only.
- **No fabricated content in production paths.** Demo content (§5) is seed data for new stores and previews. It must use invented, Gulf-plausible products, never real brand names or real people. No fake reviews, ratings or "1,200 sold" counters unless the platform has a real reviews/sales feature and the number comes from data.
- **Degrade, don't invent.** If a section depends on a missing platform feature (e.g. bundles, delivery-date picker), either build it on existing data (tags, metafields, line-item properties) or leave it out. Never add fake UI that does nothing.
- **Tokens only.** All colours, radii, shadows, spacing and font stacks are CSS custom properties in each theme's token file, driven by theme settings. No raw hex values in sections or components.
- **RTL-first CSS.** Use logical properties everywhere (`margin-inline-start`, `inset-inline-end`, `text-align: start`, `padding-block`). Mirror directional icons in RTL. Every theme must look intentional in Arabic, not merely flipped.
- **No hardcoded copy.** Every string goes through the theme locale files (`en` and `ar`). Merchant-editable text comes from section settings.
- **Self-hosted fonts only.** No Google Fonts requests at runtime. All fonts must be OFL or similarly licensed; note the licence of each font in `THEMES_NOTES.md`.
- **Currency and format.** Prices render through the platform's money formatter (QAR by default, e.g. `QAR 245` / `245 ر.ق` in Arabic, per the platform's existing convention). Never hardcode a currency.

---

## 2. What a "starter theme" includes

Each of the four themes ships complete, at the same level as Sahil:

- Manifest/config with name (EN + AR), description, target business types, version, preview images
- Token file plus **3 colour presets** and **2 font pairings** selectable in the editor
- Layout: announcement bar, header, footer, cart drawer (or cart page, matching Sahil), mobile navigation
- Every template type Sahil implements, nothing missing
- The shared section types Sahil has (rich text, image with text, featured collection, image banner, FAQ, newsletter, etc.), restyled to the theme
- **Signature sections** unique to the theme (§4), each one data-backed
- A default home page composition (the section order a new store gets)
- Locale files `en` and `ar`, with Arabic marked `// NEEDS NATIVE REVIEW`
- Demo content seed (§5) and preview screenshots for the admin theme picker: desktop + mobile, EN + AR

---

## 3. Differentiation axes

Fill in this table for Sahil first in `THEMES_NOTES.md`, then make sure each new theme differs from Sahil and from the others on at least six rows.

| Axis | Hareer | Anbar | Sufra | Dukkan |
|---|---|---|---|---|
| Mood | Calm, editorial, modest | Rich, dark, ceremonial | Warm, appetising, casual | Crisp, efficient, informative |
| Base | Light ivory | Dark (with a light preset) | Light cream | Pure white + cool grey |
| Display type | High-contrast serif | Classic didone serif | Soft rounded serif | Grotesk sans |
| Radius | 0 (sharp) | 2px | 16px (soft, pill buttons) | 8px |
| Grid density | 2–3 per row, large images | 3 per row, centred product shots | 2 per row mobile, card with quick-add | 4–5 per row desktop, compact |
| Image ratio | 3:4 / 2:3 portrait, model shots | 1:1 or 4:5, product on dark ground | 1:1 / 4:3, food overhead | 1:1, product on white |
| Header | Centred logo, split nav, minimal icons | Centred logo, transparent over hero | Logo + persistent search + delivery pill | Logo + wide search bar + mega menu |
| Product card | Image swap on hover, name + price only | Image, notes line, price, gift badge | Image, short description, price, qty stepper | Image, title, key specs, price, stock, rating if real |
| PDP layout | Gallery stacked full height + sticky info | Centred gallery, story sections below | Compact: image, options, add, details | Gallery + buy box + spec table + tabs |
| Motion | Slow fades | Slow reveals, subtle parallax | Snappy, playful micro-interactions | Minimal, functional |
| Primary CTA | Outlined / text-forward | Gold-filled | Bright filled, rounded | Solid blue, high contrast |

---

## 4. The four themes

### 4.1 Hareer — حرير (fashion, abaya, modest wear, jewellery)

**Feeling:** a quiet fashion editorial. Plenty of whitespace, big portrait imagery, small precise type. Garments and materials take centre stage.

**Default tokens (preset "Ivory")**
| Token | Value |
|---|---|
| `--color-bg` | `#F7F4EE` |
| `--color-surface` | `#FFFFFF` |
| `--color-ink` | `#141414` |
| `--color-ink-muted` | `#6E675F` |
| `--color-line` | `#E4DDD2` |
| `--color-accent` | `#6B5B4B` (taupe) |
| `--color-sale` | `#8C2F2F` |
| `--radius` | `0` |

Other presets: **"Noir"** (black bg, ivory ink) and **"Sand"** (`#EDE4D6` bg).

**Type:** display Cormorant Garamond 500/600 + Arabic **Amiri**; body Jost 400/500 + Arabic **Noto Sans Arabic**. Alternate pairing: Playfair Display + Noto Naskh Arabic. Small caps-style eyebrows in Latin only. No uppercase or letter-spacing in Arabic.

**Layout signature**
- Header: centred wordmark, nav split left/right on desktop, icons as thin lines. Transparent over the hero, solid on scroll.
- Collection: 2 columns on mobile, 3 on desktop, with an optional editorial tile (image + quote) inserted every N products, set by the merchant.
- PDP: vertically stacked full-height gallery on desktop with sticky product info; swipe gallery on mobile. Below: Fabric & care / Delivery & returns as accordions.

**Default home composition:** full-bleed hero (image or video) → "New in" featured collection → split collection banners (2 up) → lookbook → image with text (brand story) → featured collection 2 → newsletter.

**Signature sections**
- **Lookbook:** a large image with shoppable hotspots linking to products. Uses product references from section settings.
- **Size guide drawer:** a merchant-editable table (rich text or a table block) opened from the PDP. Default content covers abaya lengths (e.g. 52–60) as demo text the merchant edits.
- **Editorial tile:** a quote/image block inside the product grid.
- **Notes for tailoring:** a text field on the PDP **only if** line-item properties exist (§0.10). Otherwise omit.

---

### 4.2 Anbar — عنبر (fragrance, oud, bakhoor, beauty, gifting)

**Feeling:** stepping into a dim, warm boutique. Dark grounds, gold detail, generous product photography, slow reveals. Built around gifting and occasions (Eid, Ramadan, weddings, National Day).

**Default tokens (preset "Night")**
| Token | Value |
|---|---|
| `--color-bg` | `#14100D` |
| `--color-surface` | `#1E1915` |
| `--color-ink` | `#F2E9DA` |
| `--color-ink-muted` | `#B3A694` |
| `--color-line` | `#3A3029` |
| `--color-accent` | `#C9A45C` (gold) |
| `--color-accent-ink` | `#14100D` (text on gold) |
| `--color-sale` | `#D98A7A` |
| `--radius` | `2px` |

Other presets: **"Pearl"** (light: `#FBF8F3` bg, `#2A211B` ink, same gold) and **"Rose"** (deep plum `#2B1620` bg).

Gold on dark must pass WCAG AA for text it carries. Use gold for accents and buttons; body text stays `--color-ink`.

**Type:** display Bodoni Moda 500 + Arabic **Reem Kufi**; body Figtree 400/500 + Arabic **Tajawal**. Alternate pairing: Cormorant + Amiri.

**Layout signature**
- Header: centred logo, transparent over a dark hero, with a thin gold rule under it on scroll.
- Collection: 3 per row on desktop, products centred on a slightly lighter surface tile, with a gentle hover lift.
- PDP: centred large gallery, then title, size/volume selector, price, add to cart; below come story sections (notes, how to use, ingredients) as full-width alternating bands.

**Default home composition:** dark hero with slow reveal → "Signature scents" featured collection → occasion collections grid (Eid / Ramadan / Wedding / Gifts) → scent notes spotlight → gift sets collection → image with text (house story) → newsletter.

**Signature sections**
- **Scent notes:** top/heart/base notes shown as three columns with optional icons. Driven by product metafields (`notes.top`, `notes.heart`, `notes.base`, or whatever the existing metafield convention is). Hidden when empty.
- **Occasion grid:** 2–4 collection tiles with large type, linked to merchant-chosen collections.
- **Gift sets:** a featured collection variant styled as boxed sets. True bundle-building is included **only if** bundles exist (§0.10).
- **Gift message / wrapping:** on the cart **only if** the platform supports cart notes, line-item properties or a gift-wrap product. Otherwise omit.

---

### 4.3 Sufra — سفرة (home kitchens, sweets, cafés, bakeries, groceries)

**Feeling:** a friendly menu you can order from in a few taps. Warm colours, rounded shapes, overhead food photos, and delivery information always visible. Optimised for mobile and repeat orders.

**Default tokens (preset "Saffron")**
| Token | Value |
|---|---|
| `--color-bg` | `#FFF8EF` |
| `--color-surface` | `#FFFFFF` |
| `--color-ink` | `#2A1E17` |
| `--color-ink-muted` | `#7A6A5D` |
| `--color-line` | `#F0E2D0` |
| `--color-primary` | `#D2572B` (paprika) |
| `--color-secondary` | `#2F6B4F` (herb) |
| `--color-highlight` | `#F6C445` (honey) |
| `--radius` | `16px` (buttons fully rounded) |

Other presets: **"Pistachio"** (green-led) and **"Date"** (deep brown `#3B2418` primary on cream).

**Type:** display Fraunces 600 (soft optical size) + Arabic **Lalezar** for headings; body Nunito Sans 400/600/700 + Arabic **Cairo**. Alternate pairing: Recoleta-style alternative (open licence) + Tajawal.

**Layout signature**
- Header: logo, a persistent search field on mobile, and a **delivery pill** ("Delivery in ~45 min · Al Sadd") whose text is merchant-set in theme settings unless the platform has real zone/ETA data.
- Category navigation: **sticky horizontal category chips** that scroll to sections on a single "menu" page (one collection per chip), menu-style.
- Product card: image, name, one-line description, price, plus an **inline quantity stepper / quick add** that adds straight to the cart without leaving the page.
- Sticky mini-cart bar on mobile showing item count and total.
- PDP: compact. Image, options (size, flavour, add-ons via variants), quantity, add; dietary info underneath.

**Default home composition:** hero with offer → category chips + menu-style product lists (3–4 collections) → "Today's specials" featured collection → how ordering works (3 steps, merchant-editable) → image with text (the kitchen's story) → FAQ (delivery areas, timing, allergens) → newsletter/WhatsApp.

**Signature sections**
- **Menu page:** multiple collections rendered as sections with sticky chips (template variant of collection or a page section, depending on what the contract allows).
- **Dietary badges:** vegetarian / contains nuts / gluten free / spicy, driven by product tags (e.g. `diet:vegetarian`). Document the tag convention for merchants.
- **Minimum order notice** in the cart: from a real platform setting if one exists, otherwise a theme setting shown as plain text (with no enforcement claimed).
- **Order ahead / delivery date:** **only if** the platform supports a delivery date or line-item properties. Otherwise omit.
- **WhatsApp button:** links to the store's WhatsApp number from store settings, if that field exists.

---

### 4.4 Dukkan — دكان (electronics, accessories, general retail, large catalogues)

**Feeling:** a well-organised shop for people who know what they want. Dense but readable grids, fast filtering, specs up front, and clear price, stock and delivery information. No decoration that slows down shopping.

**Default tokens (preset "Electric")**
| Token | Value |
|---|---|
| `--color-bg` | `#FFFFFF` |
| `--color-surface` | `#F4F5F7` |
| `--color-ink` | `#0F1720` |
| `--color-ink-muted` | `#5B6573` |
| `--color-line` | `#E3E6EA` |
| `--color-primary` | `#1F4FD8` |
| `--color-deal` | `#FFB020` (badges, deals) |
| `--color-success` | `#1A8F5A` (in stock) |
| `--color-danger` | `#C8312B` (sale price, low stock) |
| `--radius` | `8px` |

Other presets: **"Graphite"** (dark header and footer, white body) and **"Teal"** (`#0E7C86` primary).

**Type:** display and body Archivo 500/600/700 (Archivo Narrow for prices and specs) + Arabic **Noto Kufi Arabic**. Alternate pairing: Inter + IBM Plex Sans Arabic. Tabular numerals for all prices and specs.

**Layout signature**
- Header: logo, a **wide search bar** with predictive results (if the search API supports it), account/cart icons, then a second row with a **mega menu** built from the store menu (3 levels if menus support it).
- Collection: faceted filters (sidebar on desktop, bottom sheet on mobile) using the platform's filtering API, or tags/variant options if there is no API; sort; 4–5 per row on desktop, 2 on mobile; compact cards with 2–3 key specs from metafields.
- PDP: gallery left, buy box right (price, compare-at, stock status, variant pickers as chips, quantity, add to cart, buy now), then a **spec table** and tabs (Overview / Specs / What's in the box / Warranty).
- Badges: "Deal", "New", "Low stock" driven by real compare-at price, tags and inventory data only.

**Default home composition:** hero carousel (max 3 slides) → category tiles grid (8) → deals featured collection → brand strip (merchant-uploaded logos; demo uses invented names) → new arrivals → two promo banners → best sellers (by a merchant-chosen collection, not a fake sales rank) → trust row (delivery, warranty, payment methods; merchant-editable text).

**Signature sections**
- **Spec table:** rendered from product metafields (key/value list or the existing metafield convention). Hidden when empty.
- **Compare:** up to 3 products, stored client-side (wrap storage in try/catch), comparing spec metafields. Include it only if spec metafields exist.
- **Mega menu** with an optional featured-image column.
- **Payment methods row:** shows COD / SkipCash / QNB based on which providers the store has enabled, if themes can read that. Otherwise a merchant-editable list.
- **Installments badge:** **only if** a BNPL provider is integrated. Otherwise omit.

---

## 5. Demo content (seed data)

Each theme gets its own demo store content, used for new stores that pick it and for admin previews.

- **Language:** every product and collection has an EN and AR title and description, e.g. "Royal Oud 50ml · عود ملكي".
- **Currency:** QAR, with realistic Gulf prices.
- **Invented brand names and products only.** No real brands, no real people, no real store names.
- **Volume:** enough to fill every section of the default home page plus 2 full collections (around 16–24 products per theme), with variants where they make sense (abaya sizes/lengths, perfume volumes, cake sizes/flavours, phone colour/storage).
- **Metafields/tags** populated so signature sections render (scent notes, spec tables, dietary tags).
- **Images:** use only images we have rights to (generated or owned). Store them in the theme's demo assets folder, optimised (WebP/AVIF, max 1600px). List every image in `THEMES_NOTES.md` under "replace with real photography".
- Example sets:
  - Hareer: crepe abaya, linen kaftan, embroidered bisht-style coat, hijab set, pearl earrings
  - Anbar: oud oils, bakhoor, mabkhara, perfume sets, body mist, gift boxes
  - Sufra: kunafa tray, luqaimat box, date maamoul, saffron cake, karak and pastry bundle
  - Dukkan: wireless earbuds, power bank, phone cases, smart watch, USB-C hub

---

## 6. Engineering requirements

- **Performance:** each theme meets or beats Sahil's numbers from §0.9. Targets: mobile LCP < 2.5s on the home page and PDP, CLS < 0.05, theme JS ≤ Sahil's size (and under 50 KB gzipped if Sahil is under that), no render-blocking third-party requests. Lazy-load below-the-fold images; set width/height on every image.
- **Accessibility:** WCAG 2.1 AA contrast in every preset (check Anbar's gold and Sufra's paprika specifically), visible focus states, keyboard-operable menus, drawers and filters (Esc closes, focus returns), `prefers-reduced-motion` disables reveals and parallax.
- **Responsive:** test at 360, 768, 1024 and 1440px. No horizontal scroll.
- **RTL:** each template checked in `ar`. Arabic headings use the Arabic display font from the pairing; numbers follow the platform's existing digit convention.
- **Theme switching:** shared section types keep their settings when switching between Sahil and any new theme. Theme-specific sections must not break the page when the store switches away (follow the behaviour found in §0.8).
- **No dead settings:** every setting in the schema visibly changes something. No setting is left in for future use.

---

## 7. Registration and marketing tie-in

- Register all four themes in the theme registry/seed exactly as Sahil is registered. Add theme picker thumbnails (desktop + mobile).
- Each theme's manifest lists the business types it suits so the admin can suggest it during onboarding, **if** onboarding already reads that field. Don't build new onboarding UI.
- Export the preview screenshots (EN + AR) to a known path so the marketing site's theme switcher (`StoreSwitcher` on suqoona.com) can use the real themes instead of placeholder directions.

---

## 8. Execution order (stop at each ⏸ for review)

1. §0 discovery → `THEMES_NOTES.md` (Sahil contract, data, gaps, the Sahil column of the §3 table, any proposed shared extraction). ⏸
2. Build **Hareer** completely: tokens, presets, layout, all templates, shared + signature sections, locales, demo content, previews. ⏸ (deploy to a preview store)
3. Apply the review feedback to the shared approach, then build **Anbar**.
4. Build **Sufra**.
5. Build **Dukkan**. ⏸
6. Registration, picker thumbnails, marketing screenshots export.
7. QA pass across all five themes (§9), including a full Sahil regression check. ⏸

---

## 9. Acceptance checklist

- [ ] Four themes registered and selectable in admin alongside Sahil; Sahil is unchanged (visual regression check passes).
- [ ] Each theme differs from Sahil and the others on ≥ 6 axes in §3, recorded in `THEMES_NOTES.md`.
- [ ] No renderer, API, admin editor or checkout code changed (or any change was approved at a ⏸).
- [ ] Every template type Sahil supports exists in each new theme.
- [ ] Each theme has 3 colour presets and 2 font pairings that work in the editor.
- [ ] Every signature section uses real platform data; every gap is listed under **Gaps** with the decision made.
- [ ] No raw hex outside token files; no hardcoded strings outside locale files; logical CSS properties throughout.
- [ ] EN and AR render correctly on every template at 360/768/1024/1440px; Arabic files marked `// NEEDS NATIVE REVIEW`.
- [ ] Demo content is QAR-priced, bilingual, uses invented brands only, and fills every default home section.
- [ ] No fake reviews, ratings, sales counts or stock urgency that doesn't come from data.
- [ ] Performance and AA contrast targets met in every preset; reduced-motion respected.
- [ ] Switching between any two themes keeps shared section content and never produces a broken page.
- [ ] Preview screenshots (desktop/mobile, EN/AR) exported for admin and the marketing site.
- [ ] All fonts self-hosted, with licences listed.

---

## Open items for Ahmad (do not guess these)

- Confirm the four target business types, or swap one (e.g. Bayt for home & décor) if Sahil already covers it
- Whether any themes should be paid/premium or all free on every plan
- Approval of any engine or shared-package change proposed in §0
- Which platform features from §0.10 are on the roadmap soon enough to design for now
- Native review of the Arabic theme strings and demo content
- Real photography for demo stores, or approval of generated imagery
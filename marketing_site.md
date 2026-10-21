# Suqoona marketing site (suqoona.com) — build instructions

You are building the public marketing website for **Suqoona**, a store-builder platform for Gulf merchants (Qatar first). It lives at the root domain `suqoona.com`, the same way a platform's main site fronts its product. Its job is to explain the product and send merchants into the **signup and login flows that already exist in v1**.

A visual design was prototyped on Replit under the placeholder name "Velora Commerce". Its source is in `design/velora-reference/`; the frontend is in `artifacts/velora-commerce/`. Treat it as a **design reference, not code to ship**. Keep its colour palette, type system and layout language. Rebuild it properly inside our repo as Suqoona.

---

## 0. Read before writing any code

Find these in the existing repo and write the answers into `apps/marketing/NOTES.md`. Stop and ask if any are unclear.

1. **Auth entry points.** Find the exact URLs of the v1 signup and login pages: host, path, and any supported query params such as `redirect`, `plan`, `lang`. Every "Create your store" and "Log in" link on this site must point to them. Do not build new auth screens.
2. **Repo layout.** Find the monorepo structure, package manager, and whether an `apps/marketing` (Astro) app already exists from the v1 scaffold. If it exists, build there. If not, create it.
3. **Hosts.** Find how domains are configured: marketing on `suqoona.com`, plus the accounts, admin and storefront hosts. Use env vars for all of them; never hardcode.
4. **What actually ships in v1.** List the modules that are built and working: payment providers (COD, SkipCash, QNB status), shipping/delivery integrations, storefront themes, Arabic/RTL storefront support, custom domains, analytics, discounts, and so on. **The site may only claim features on this list.** Record each claim the site makes, and the code it maps to, in `apps/marketing/CLAIMS.md`.
5. **Admin UI tokens.** The merchant admin was re-skinned (brand `#8A1538`, Lucide icons). Product mockups on this site must look like *our* admin, not a generic dashboard.
6. **Deploy setup.** Find how the other apps deploy (DigitalOcean, CI workflow, reverse proxy). The marketing site must follow the same pattern.

---

## 1. Hard rules

- **No resemblance to other platforms.** Do not copy other platforms' copy, section names, page structure, green palette, illustrations or icon set. Avoid their stock phrasing ("Start for free", "The commerce platform behind everything you sell", "Be the next big thing"). The reference already avoids this, so keep it that way.
- **No Velora left anywhere.** Remove the name, the "V" mark, the "concept / fictional / illustrative / local demo" disclaimers, and the fictional brands (Vale Objects, Morrow Ritual, Still Form, Campaign Studio, Ledgerline…). `grep -ri "velora\|fictional\|illustrative\|concept" apps/marketing` must return nothing.
- **No fabricated proof.** Do not invent testimonials, merchant logos, case studies, "X merchants trust us", uptime %, or certifications. A proof section is added later, once real merchants exist.
- **Built in Qatar is a core message.** The site must say clearly, in several places (hero, a dedicated section, footer, about), that Suqoona is built in Qatar for Gulf merchants, with native compatibility for local services: **SkipCash** and **QNB** payment gateways, **cash on delivery**, and shipping with **Aramex** and **DHL** (plus any other local carriers confirmed in §0).
- **English with Arabic woven in.** The English site is not purely English. Arabic phrases appear as deliberate design accents throughout (§10a). This is part of the brand, not a translation layer.
- **Product mockups are allowed.** The hero cards, dashboard, editor, checkout and campaign UI are allowed as UI illustrations. Use realistic sample data in **QAR** with Gulf-plausible products, for example "Order #SQ-2048 · Oud gift set · Paid via SkipCash". Do not caption them "illustrative".
- **Do not touch** auth, admin, API business logic or the storefront renderer. The only backend change allowed is the contact endpoint in §9, and only if one doesn't exist.
- **Leave out the Replit tooling.** Do not carry over `@replit/*` vite plugins, `artifacts/api-server`, `artifacts/mockup-sandbox`, `lib/api-*`, `lib/db`, or the unused shadcn `components/ui/*` files.

---

## 2. Stack and location

- **Astro** (static output) in `apps/marketing`. This matches the v1 spec, and a marketing site needs server-rendered HTML for SEO; the reference is a client-only SPA whose HTML is empty until JS runs.
- Use **React islands only for the interactive bits**: store-theme switcher, editor demo, pricing monthly/annual toggle, mobile nav, FAQ accordion (or `<details>`, which needs no JS), and the contact form. Everything else is static `.astro` components.
- Styling: port the reference CSS into `src/styles/` as **tokens plus component styles**. Tailwind v4 is fine if the repo already uses it; otherwise use plain CSS with custom properties. Either way, **no raw hex values outside the token file**. The reference hardcodes roughly 80 hex values inline, so map every one of them to a token.
- Icons: `lucide` (same as the admin).
- Content: put plans, FAQ, feature lists and nav in typed data files (`src/content/*.ts`), or in Astro content collections for anything article-like later.

---

## 3. Brand

- **Name:** Suqoona. **Wordmark:** lowercase `suqoona`, Manrope 800, letter-spacing `-0.07em` (same treatment as the reference `.brand`).
- **Mark:** keep the reference's rounded square with one sharp bottom-left corner (`border-radius: 8px 8px 8px 2px`, primary fill). Use the Arabic letter **س** in white instead of "V". Export the mark as `public/favicon.svg`, plus 32px/180px PNGs and an OG image. The current favicon is Replit's orange default; delete it.
- The large ghost letter in the CTA panel (`.cta-panel:after`, currently `'V'`) becomes **س**.
- **Origin line:** "Built in Qatar · صُنع في قطر". Use it in the hero micro-note, the footer, and the About page. A small badge version (`.pill` with a maroon dot) can sit in the hero eyebrow row.
- **Voice:** calm, confident, specific. Short sentences. Be concrete about Gulf realities: QAR, cash on delivery, SkipCash, Arabic storefronts, delivery apps, WhatsApp. No hype words ("revolutionary", "seamless", "unleash"). Keep the reference's pattern of a sans headline with one *Playfair italic* phrase, but use it **once per section at most**.

---

## 4. Design tokens (keep these, they are our colours)

Taken directly from the reference `src/index.css`. Name them semantically.

| Token | Value | Use |
|---|---|---|
| `--brand` | `#8A1538` | Primary buttons, links, eyebrows, focus ring, selection |
| `--brand-deep` | `#4D0B22` | Headings, button hover, dark sections, announcement bar, active chips |
| `--brand-soft` | `#A13A5A` | Brand mark on dark (footer) |
| `--brand-on-dark` | `#E4B7C5` | Eyebrows/icons on `--brand-deep` backgrounds |
| `--bg` | `#FAF7F5` | Page background (warm cream) |
| `--surface` | `#FFFFFF` | Cards, forms, mockups |
| `--ink` | `#191719` | Body text |
| `--ink-muted` | `#706268` | Secondary text (variants in the reference: `#695B60`, `#74676B`; collapse into this one) |
| `--ink-subtle` | `#887A7F` | Micro notes, captions |
| `--line` | `#E8DFE0` | Rules, card borders (collapse `#EADFE2`, `#E5D8DC`, `#E6DADE` into this one) |
| `--line-strong` | `#DFD2D7` | Input borders |
| `--tint-1` | `#F1E3E7` | Feature panels, hero art base, icon chips |
| `--tint-2` | `#F0E2E6` | Alternating section band |
| `--tint-3` | `#F4E9E9` | Growth section band |
| `--tint-warm` | `#F3EBE7` | Warm section band |
| `--footer` | `#24151B` | Footer background |
| `--chart` | `linear-gradient(#BC7189, #8A1538)` | Chart bars in mockups |

- **Type:** display **Manrope** (600–800, tight tracking `-0.055em` on large headings); body **DM Sans** (400–700); accent **Playfair Display** italic 500 for the single emphasised phrase.
- **Shape:** buttons `border-radius: 4px`, min-height 48px; pills 999px; cards mostly square with 1px `--line` borders and soft maroon-tinted shadows (`0 18px 44px rgb(77 11 34 / 6%)`).
- **Layout:** container `min(1220px, 100% - 64px)` (36px gutters under 640px); section padding 112px (75px mobile); breakpoints 900px and 640px, as in the reference.
- **Light mode only.** Drop the reference's unused `.dark` token set.
- Self-host the fonts with `@fontsource/*` packages instead of the Google Fonts `@import`, so rendering isn't blocked by a third-party request.

---

## 5. Changes from the reference

| Reference | Suqoona version |
|---|---|
| Announcement bar: "A connected commerce platform concept…" | A real, dismissible message, e.g. "Now onboarding merchants in Qatar · Arabic & English storefronts". Content comes from config and the bar can be turned off. |
| Nav: Platform ▾ · Solutions ▾ · Industries ▾ · Resources ▾ · Pricing (close to other platforms' structure) | **Product ▾ · Who it's for ▾ · Pricing · Help**. Right side: language switch (EN / عربي), **Log in** (text link), **Create your store** (primary button). |
| 18 product pages, 8 solutions, 8 industries, 11 articles, ~20 core pages | The launch sitemap in §6. Build only pages for things that ship in v1. |
| Hero $ figures, "#VL-2048" | QAR figures, `#SQ-2048`, Gulf-relevant products |
| Integration directory with invented tools | Real local services by name: **SkipCash, QNB, Cash on delivery** (payments); **Aramex, DHL** (shipping), plus any others confirmed in §0. Store them in `src/content/integrations.ts` with a `status: 'live' \| 'coming-soon'` field that Ahmad sets. Coming-soon items show a small badge. Never show an integration as live unless it ships. |
| Fictional customer stories section | Remove. Replace with **"Built for how the Gulf buys"**: COD with order confirmation, local gateways, Arabic/RTL storefronts, delivery apps, WhatsApp order updates. Include each item only if it ships. |
| Resource/blog section on the home page | Remove for launch. Leave the route structure (`/blog`) ready but don't link it until there are posts. |
| FAQ about "is this a real service" | Real FAQ: fees, payment providers, payouts, custom domains, Arabic support, data location, cancellation. Answers come from facts confirmed in §0; leave `TODO(ahmad)` where unknown. |
| Forms that "validate locally and send nothing" | Real contact form (§9). Signup goes to the existing v1 flow; there is no "get started" form page. |
| Footer "© 2025 Velora concept" | `© {current year} Suqoona` plus real legal links. |

---

## 6. Launch sitemap

```
/                      Home
/features              All capabilities overview (anchor sections, not 18 thin pages)
/features/<slug>       Only for big shipped modules: online-store, checkout-payments,
                       orders-delivery, products-inventory, customers-marketing,
                       analytics (merge or drop any that don't ship)
/for/<slug>            Who it's for — 4 max, Gulf-relevant:
                       new-sellers (Instagram/WhatsApp sellers going online),
                       retail-brands, fashion-abaya, beauty-fragrance
                       (add food/home-kitchens only if delivery integration ships)
/pricing
/help                  FAQ + contact options (link to docs if /docs exists)
/contact
/about
/legal/privacy  /legal/terms  /legal/acceptable-use
/ar/...                Arabic mirror of everything above (§10)
```

Product pages reuse the reference's `ProductDetailPage` layout (page-top, feature split, signature demo, end CTA). The solution pages reuse `SolutionPage`. Port the matching demo components from `Demos.tsx` (`CheckoutDemo`, `OrdersDemo`, `InventoryDemo`, `EditorDemo`, `ThemeGalleryDemo`, `CustomerDemo`, `CampaignDemo`, `DashboardDemo`). Restyle them to match our admin and use QAR/Gulf sample data. Drop demos for unshipped modules (`PosDemo`, `B2BDemo`, `MarketDemo`, `AutomationDemo`, `DeveloperDocsDemo`) until those modules exist.

---

## 7. Home page (top to bottom)

Keep the reference's section rhythm, art direction and components. Rewrite the copy as Suqoona.

1. **Hero:** the arched photo art with floating cards (order card, revenue card, maroon tag).
   - Eyebrow row: pill `BUILT IN QATAR · صُنع في قطر`
   - Arabic kicker above the H1, in IBM Plex Sans Arabic in `--brand`: `متجرك، بلغتك` ("your store, in your language")
   - H1: `Your store,` *`ready for the Gulf.`*
   - Sub: "Launch an online store in Arabic and English, take payments through SkipCash, QNB or cash on delivery, ship with Aramex and DHL, and run it all from one place." (adjust to what ships and what is marked coming soon)
   - CTAs: **Create your store** → signup · **See pricing** → `/pricing` (secondary `.btn-light`)
   - Logo strip under the CTAs: muted text or wordmarks for "SkipCash · QNB · Aramex · DHL · Cash on delivery". Use official logos only according to each company's brand guidelines; otherwise use plain text names in `--ink-muted`.
   - Micro note: real trial/fee terms from config, followed by "Built in Qatar". If there's no trial, show only "Built in Qatar".
   - Floating cards: `NEW ORDER · #SQ-2048 · Oud gift set · Paid · SkipCash`; `TODAY · QAR 18,460 · Gross sales`; tag `Storefront · Orders · Delivery`.
2. **Storefront showcase:** the theme switcher (`StoreSwitcher`). If v1 has real themes, use their names and screenshots; otherwise show 3 directions (e.g. Fashion & abaya / Beauty & fragrance / Home). Headline pattern: `A storefront that` *`feels like yours.`*
3. **Operations (dark `--brand-deep` band):** five-item list plus rotated dashboard mockup: Storefront, Products & stock, Orders & delivery, Customers, Reports. The dashboard mockup must look like our admin.
4. **Editor demo band:** `EditorDemo` (sections + device switch). Remove the "changes are not saved" notice.
5. **Checkout:** `CheckoutDemo` with QAR totals and payment options **Cash on delivery** and **SkipCash** (QNB only if live). The address form should use Qatar fields (zone/street/building), not a US-style form.
6. **Built for how the Gulf buys:** replaces the channels and stories sections. A grid of 4–6 cards, each a shipped capability tied to a local reality: COD with confirmation, local gateways, Arabic RTL storefronts, delivery partners, WhatsApp notifications, custom domain. Reuse the `.integration-card` styling at larger size.
7. **Native local services (the Built-in-Qatar section).** Use the dark `--brand-deep` band again, or `--tint-1`.
   - Eyebrow: `MADE IN QATAR, FOR THE GULF`. Arabic accent line: `من قطر، لتجّار الخليج`
   - Heading: `Local services,` *`already connected.`*
   - Two grouped rows of `.integration-card`: **Payments**: SkipCash, QNB, Cash on delivery. **Shipping**: Aramex, DHL (plus any confirmed local carrier). Each card has the name, one line on what it does in Suqoona (e.g. "Accept cards and Apple Pay through your own SkipCash account"), and a status badge from `integrations.ts`.
   - One short paragraph explaining why this matters: merchants don't need workarounds or foreign gateways, and payouts go to their own local accounts. Keep it factual.
   - Link: "See all payment & shipping options" → `/features/checkout-payments`.
8. **Who it's for:** reuse `home-link-grid` with the 4 `/for/*` cards.
9. **FAQ:** the 5–6 most common questions, with a link to `/help`.
10. **CTA panel:** `--brand-deep`, ghost **س**. Headline: "Open your store this week." Button **Create your store** (`.btn-cream`) → signup. Secondary text link **Talk to us** → `/contact`.

Every section heading follows the reference pattern: eyebrow, then a Manrope heading with at most one Playfair italic phrase, then an intro line. **Write fresh copy.** Do not reuse the reference's lines ("Make room for what's next", "room to become"), because they belong to the Velora concept.

---

## 8. Header, footer, auth links

- Make the header sticky with cream blur, as in the reference. Mega-menu panels keep the reference's 4-column layout plus the feature card, with fewer links.
- Mobile: keep the reference drawer. Pin **Log in** and **Create your store** at the bottom of the drawer.
- Search: drop it (too few pages to need it).
- Build auth URLs in one helper from env:
  ```
  PUBLIC_ACCOUNTS_URL   e.g. https://accounts.suqoona.com   (use what v1 actually uses)
  PUBLIC_SIGNUP_PATH    e.g. /signup
  PUBLIC_LOGIN_PATH     e.g. /login
  PUBLIC_ADMIN_URL      e.g. https://admin.suqoona.com
  ```
  `signupUrl({ plan?, lang? })` and `loginUrl({ lang? })` append `plan` and `lang` only if v1 signup/login accept them (check in §0). Pricing-card CTAs pass `plan`.
- Logged-in state: don't build it. Static links are enough.
- Footer: keep the reference's 5-column dark footer with the brand blurb, columns Product / Who it's for / Company / Legal, a language switch, and the copyright line. Leave social links empty unless real accounts are provided.

---

## 9. Contact form

- Fields: name, email, phone (optional, with a +974 default), business type, message. Add a honeypot field and a submit-time check.
- Submit to an existing public endpoint if the API has one. If it doesn't, add **one** endpoint, `POST /v1/public/contact`, to the Go API. It validates, rate-limits by IP (e.g. 5/hour), and sends the message through the existing notification/SMTP2GO module to an address from env (`CONTACT_INBOX`). Don't add a DB table for this.
- Show inline success and error states styled like the reference `.form-card` and `.field`.

---

## 10a. Arabic accents on the English site

The English pages mix in Arabic on purpose. Do it with restraint:

- **Where:** one Arabic line per major section at most. It can be a kicker above the heading, a short line beside the eyebrow, or the ghost letter. Use Arabic for the section 7 accent line, the CTA panel (`افتح متجرك اليوم` above "Open your store this week."), the footer origin line, and the badge text on storefront and checkout mockups (Arabic product names in sample orders, e.g. "عود ملكي · Royal Oud").
- **Never** translate a full paragraph inline, and never put body text in both languages. Arabic accents are short (2–6 words) and must read naturally on their own.
- **Markup:** wrap each accent as `<span lang="ar" dir="rtl" class="ar-accent">…</span>` so screen readers switch voice and bidi stays correct inside LTR text. Keep accent strings in `src/i18n/accents.ts`, not inline.
- **Style:** `.ar-accent` uses IBM Plex Sans Arabic 600, `--brand` (or `--brand-on-dark` on dark bands), no letter-spacing, no uppercase, and a slightly larger size than the English eyebrow it sits next to.
- **Mockups:** the editor and storefront mockups show a store with an EN/عربي toggle. At least one storefront direction in the theme switcher renders in Arabic (RTL) to prove the capability visually.
- All accent strings are part of the native-review pass (§10).

## 10. Full Arabic site and RTL

- Use Astro i18n routing: `en` at `/`, `ar` at `/ar/`. All strings go in `src/i18n/{en,ar}.ts`; no hardcoded copy in components.
- `<html lang dir>` is set per locale. Use **logical CSS properties throughout** (`margin-inline-start`, `inset-inline-end`, `text-align: start`) so the RTL layout needs no overrides. Mirror directional icons (arrows) in RTL.
- Arabic fonts: **IBM Plex Sans Arabic** for body and display (weights 400–700). For the emphasised phrase, use a heavier weight in `--brand`, because Playfair has no Arabic glyphs. In `ar`, uppercase and letter-spacing on eyebrows are disabled.
- Draft the Arabic copy yourself and mark every Arabic file with `// NEEDS NATIVE REVIEW`. Until Ahmad confirms the review, `/ar/*` pages carry `noindex` and the language switch stays hidden behind `PUBLIC_ENABLE_AR=false`.

---

## 11. SEO, performance, accessibility

- Per-page `<title>`, meta description, canonical, OG/Twitter tags, `hreflang` en/ar/x-default, `sitemap.xml` (`@astrojs/sitemap`), `robots.txt`. Add Organization + WebSite JSON-LD on the home page.
- Images: run the reference JPGs through `astro:assets` (AVIF/WebP, width/height set, lazy below the fold). They are placeholders. List them in `NOTES.md` as "replace with Gulf photography", since they currently show Western editorial shoots.
- Targets: Lighthouse ≥ 95 performance, 100 accessibility and SEO on mobile for home and pricing. JS shipped on the home page under 60 KB gzipped.
- Accessibility: visible focus ring (`0 0 0 3px rgb(138 21 56 / 25%)`), keyboard-operable menus (Esc closes, focus returns), and `prefers-reduced-motion` respected (the reference already has the rule). Check contrast for `--ink-subtle` on `--bg`, and darken it if it fails AA at small sizes.

---

## 12. Pricing

- Port the reference pricing page: 3 cards with a featured middle card, monthly/annual toggle, and comparison table.
- **Plan names, prices (QAR) and features come from `src/content/plans.ts`. Do not invent numbers.** Fill the file with `TODO(ahmad)` placeholders and render a build-time error if any remain when `NODE_ENV=production`.
- If transaction fees differ by payment method (COD vs gateway), show them in a short table under the cards.
- The comparison table only lists capabilities from `CLAIMS.md`.

---

## 13. Deployment

- Static build served at `suqoona.com`, with `www.suqoona.com` 301-redirecting to the apex. Follow the existing reverse-proxy and CI pattern found in §0. Don't introduce a new hosting provider.
- Set long cache headers on hashed assets, `no-cache` on HTML, and add security headers (CSP allowing only self + required hosts, HSTS, X-Content-Type-Options, Referrer-Policy).
- Add a CI job: typecheck → build → link check (internal links plus the auth URLs return 200) → deploy on main.

---

## 14. Execution order (stop at each ⏸ for review)

1. §0 discovery, then write `NOTES.md` and `CLAIMS.md`. ⏸
2. Scaffold `apps/marketing`, tokens, fonts, base layout, header/footer, auth URL helper.
3. Home page, English. ⏸ (deploy a preview)
4. Pricing, features overview, product pages, `/for/*` pages, about, help, contact (plus the endpoint if needed), legal pages (structure + `TODO(ahmad)` text).
5. SEO, sitemap, OG images, performance pass.
6. Arabic copy + RTL pass behind the flag. ⏸
7. Production deploy config and CI.

---

## 15. Acceptance checklist

- [ ] No "Velora", "fictional", "illustrative", "concept" or "demo" strings remain; no Replit packages or plugins remain.
- [ ] Nothing a visitor sees could be mistaken for another platform: no green, no borrowed phrasing, no copied section structure.
- [ ] All colours come from the §4 tokens; there are no raw hex values in components.
- [ ] Every "Create your store" and "Log in" lands on the working v1 signup/login pages (checked in prod and preview).
- [ ] "Built in Qatar" appears in the hero, the local-services section, the footer, and About; SkipCash, QNB, Aramex and DHL are named, each with the correct live/coming-soon status.
- [ ] Arabic accents render with correct `lang`/`dir` and font, with no broken bidi inside English lines.
- [ ] Every feature claim maps to shipped code in `CLAIMS.md`; there are no testimonials, logos or stats that aren't real.
- [ ] Prices are in QAR and come only from `plans.ts`, with no TODOs in the production build.
- [ ] The site works at 360px, 768px and 1280px; the mobile drawer works; there is no horizontal scroll.
- [ ] RTL renders correctly at `/ar` with the flag on; nothing is mirrored wrongly.
- [ ] Lighthouse targets are met; the sitemap and hreflang are valid.
- [ ] The contact form delivers to `CONTACT_INBOX` and is rate-limited.

---

## Open items for Ahmad (do not guess these)

- Final plan names, QAR prices, trial length, transaction fees
- Status (live / coming soon) for each of SkipCash, QNB, COD, Aramex, DHL, and any other carriers to list
- Permission or brand-guideline check before using official partner logos (otherwise text names)
- Legal entity name and address for terms/privacy, and the legal text itself
- Contact inbox, phone/WhatsApp number, social accounts
- Native review of the Arabic copy
- Real photography (Gulf merchants and products) to replace the placeholder images
# sooquna.com: notes

The public website (module 04): `sooquna-specs/04_marketing_site.txt`, with
the design brief in `marketing_site.md`. Static Astro build, English at `/`,
Arabic at `/ar`. What the site claims, and the code behind each claim, is in
[CLAIMS.md](CLAIMS.md).

## Run it

```sh
make marketing-dev     # https://sooquna.test:8443 (Caddy) or http://localhost:4321
make marketing-check   # types, copy rules, claims, build, links
make marketing-build   # dist/ + build/headers.caddy
```

`make up` starts local Caddy, which serves `sooquna.test`. Prices come from
`fixtures/plans.json` in development; `PLANS_SOURCE=<url>` reads a running
API instead. Settings are listed in `.env.example`.

## §0 discovery

1. **Sign-up and sign-in.** No screens here. Both start at the admin's BFF,
   which runs OAuth against `accounts.sooquna.com`:
   - sign-up: `https://admin.sooquna.com/bff/login?signup=1&lang=<en|ar>&return_to=/?type=<merchant|partner>&plan=<key>&lang=<l>&utm_*=…`
     (OIDC `prompt=create` opens `/signup`);
   - sign-in: `https://admin.sooquna.com/bff/login?lang=<l>`.

   `src/lib/links.ts` builds both. `lang` becomes OIDC `ui_locales`, so
   the accounts pages open in that language. After sign-up the admin keeps
   `plan`, `type` and `utm_*` from `return_to`:
   - onboarding preselects merchant or partner;
   - UTM tags are stored in `signup_attribution`;
   - the first store starts its trial on the chosen plan.

   The site adds visitors' UTM tags (and a partner `?ref`) to every sign-up
   link in the browser.
2. **Repo layout.** Go monorepo, with front ends under `web/` using npm (`web/admin`). The
   site lives in `web/marketing`, not `apps/marketing`, to match.
3. **Hosts.** `sooquna.com` (this site), `accounts.`, `admin.`, `api.`
   `sooquna.com`, stores on `*.sooquna.store`. Locally `*.sooquna.test:8443`
   (`deploy/caddy/Caddyfile.dev`). Every URL comes from env (`src/lib/env.ts`).
4. **What ships.** See CLAIMS.md. Live payments: SkipCash, Sadad,
   MyFatoorah, Tap, PayLater, Tabby, Tamara, cash on delivery, bank
   transfer. Live shipping: Aramex, DHL Express, NBOX, own delivery zones
   with slots, and pickup. QNB and Snoonu are not built, so they show as
   "Coming soon".
5. **Admin look.** Mockups follow the redesigned admin:
   - brand `#8A1538` (identical to the site's `--brand`);
   - Lucide icons and the sidebar modules (Overview / Commerce / Growth);
   - store switcher, search and status chips.
6. **Deploy.** A droplet behind Caddy (`deploy/`). The site deploys as static
   files with `deploy/caddy/marketing.caddy` and `deploy/marketing/deploy.sh`
   (atomic release switch, keeps 5 releases). CI checks the site on every PR
   (`.github/workflows/ci.yml`, job `marketing`). Production builds and deploys
   come from `.github/workflows/marketing.yml`, which waits for the
   `MARKETING_DEPLOY` variable.

## Decisions

- **Name.** Sooquna / سوقنا / sooquna.com, the platform's name. The brief
  spells it "Suqoona".
- **Islands are Preact, not React.** Same component model at a fraction of
  the size: the home page loads about 17 KB of JS (gzip), against a 50 KB
  budget. Menus, the mobile drawer, the announcement bar and UTM tagging are
  small plain scripts. The FAQ uses `<details>`.
- **Plain CSS on tokens.** `src/styles/tokens.css` is the only file with
  colours (`tokens.ts` mirrors the few needed outside CSS). Logical
  properties throughout, so `/ar` needs no overrides.
- **`--ink-subtle` darkened** from `#887A7F` (3.8:1 on the cream background)
  to `#6E6066`, to pass AA on every tint. `--warning` was darkened for the
  same reason.
- **Prices come only from the API.** Plans are priced in USD. QAR, AED and
  SAR come from the fixed pegs, rounded, with a note. The monthly/yearly
  toggle appears only when the API returns yearly plans; there are none yet,
  and nothing is invented.
- **Contact form (`POST /public/v1/leads`, `internal/leads`).**
  - Checks: validation, honeypot, a minimum fill time, Turnstile (when
    configured), 5 messages an hour per IP and 3 per email address.
  - Delivery: queued as a River job and emailed to `CONTACT_INBOX`, with
    Reply-To set to the sender.
  - No database table and nothing in the ops console. The message lives
    only in the delivery job, deleted by River's retention.
  - CORS: only `/public/v1` is open to `MARKETING_URL`.
- **Plans from links are checked.** Store creation accepts only an active,
  public plan, so a link can't start a trial on the internal development
  plan. This applies both up front and in `billing.StartSubscription`.
- **Arabic.**
  - All pages are built in both languages.
  - With `PUBLIC_ENABLE_AR=false` (until the native review), Arabic pages
    are `noindex`, left out of the sitemap, carry no hreflang, and the
    language switch is hidden.
  - Arabic copy files are marked `// NEEDS NATIVE REVIEW`; the build checks
    the marker.
  - Arabic accents on English pages live in `src/i18n/accents.ts`.
- **Checkout mockup** uses the platform's standard address fields
  (address, city, country), not zone/street/building. The platform is
  global, and those are the fields it stores.
- **Pages left out.**
  - `/compare/*` (other platforms, Salla, Zid): an honest comparison needs verified
    competitor facts.
  - `/customers` (case studies) and `/careers`: nothing real to show yet.
  - `/docs`: module 33.
  - `/status`: a footer link appears when `PUBLIC_STATUS_URL` is set.
- **Blog.** A content collection (`src/content/blog/<lang>/*.md`). No pages
  are built until the first published post, and nothing links to `/blog`.
- **Rebuilds for price changes.** The deploy workflow runs daily and on
  demand. There is no hook from the ops console, which stays out of this
  module.
- **Security headers.**
  - `scripts/csp.mjs` hashes every inline script after the build and writes
    `build/headers.caddy`: CSP, HSTS, nosniff, Referrer-Policy and others.
  - Third parties are allowed only when configured (Turnstile, Cloudflare
    Web Analytics, GA4).
  - GA4 loads only after cookie consent.
- **Logo.** Everything comes from `brand/source/logo.jpeg` through
  `brand/build.py`:
  - recoloured onto `--brand` / `--brand-deep` and cut out;
  - mark, stacked and horizontal lockups, and on-dark versions;
  - favicons, app icons and the web manifest for this site, the admin and
    the sign-in pages.
- **Share images.** One per page and language, drawn at build time
  (`src/pages/og/`) with the lockup.
- **Left out of the Caddy site block:** the ops decoy import
  (`deploy/ops/caddy/ops-decoy.caddy`). It belongs to the ops console; add
  it on the server if wanted.

## Verified

- **Lighthouse (mobile), English:** `/`, `/pricing` and `/partners` score
  96–100 on performance and 100 on accessibility, best practices and SEO.
- **Lighthouse, Arabic:** the same pages score the same with
  `PUBLIC_ENABLE_AR=true`. With it off, SEO drops because the pages are
  `noindex` on purpose.
- **Layout and interactions:** no horizontal scroll on any page at 360, 768
  or 1280 px in either language. Menus (Esc closes and returns focus), the
  drawer, theme tabs, editor, checkout, currency switch, UTM tagging and
  form validation all work, with no console errors under the CSP.
- **Contact form, end to end:** CORS preflight, then 202, then the email in
  the inbox with Reply-To set to the sender.
- **Sign-up chain:** the link leads to `/signup?lang=ar`, rendered in Arabic.

## Open items for Sooquna (`TODO(ahmad)`)

Production builds and `deploy.sh` refuse to run while any placeholder is
left in the built pages.

- Public contact email and WhatsApp number (`src/content/site.ts`).
- Legal entity name, registered address and commercial registration (About).
- Legal text for terms, privacy, acceptable use and DPA. The cookie policy
  is written, because it describes the site as built.
- FAQ answers that depend on paid billing (module 29): trial end, plan
  changes, cancellation. Also the hosting region and data residency answer.
- When QNB and Snoonu ship, set them to `live` in
  `src/content/integrations.ts`, add their code to CLAIMS.md and to the
  check script's map.
- Permission to use partner logos. Until then, names are plain text.
- Native review of `src/i18n/ar.ts`, `accents.ts` and `storefront.ts`, then
  `PUBLIC_ENABLE_AR=true`.
- Social accounts, if any (`site.social`).
- **Photography.** Replace the placeholders in `src/assets/images/`
  (Western editorial shoots from the design study) with Gulf merchants and
  products:
  - `hero-editorial.jpg`: home hero;
  - `store-fashion.jpg`: fashion and Sand style;
  - `store-beauty.jpg`: beauty, fragrance and Night style;
  - `store-home.jpg`: home and lifestyle;
  - `store-retail.jpg`: retail shop.
- Production settings (GitHub `production` environment):
  - variables: `MARKETING_DEPLOY=true`, `PUBLIC_TURNSTILE_SITE_KEY`,
    `PUBLIC_CF_ANALYTICS_TOKEN` and optional `PUBLIC_GA4_ID`;
  - secrets: `MARKETING_SSH_*`;
  - API env: `MARKETING_URL` and `CONTACT_INBOX`, both required in
    production.

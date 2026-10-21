# Sooquna

Multi-tenant commerce platform: a modular monolith in Go. Specs live in [sooquna-specs/](sooquna-specs/);
start with `00_architecture_and_conventions.txt` and `00_build_order.txt`.

## Quick start

Requirements: Go (any recent version; the pinned toolchain downloads automatically), Docker,
Node 22+ (admin SPA), and libvips for the image pipeline (`sudo apt install libvips-dev`; ffmpeg optional, for video posters).

```sh
make dev        # start dependencies, run migrations, hot-reload api/storefront/worker + admin SPA
```

`make help` lists all targets.

| Service           | Local address                                            |
|-------------------|----------------------------------------------------------|
| api               | http://localhost:8081 (ops: 127.0.0.1:9081/metrics)      |
| storefront        | http://localhost:8080 (ops: 127.0.0.1:9080/metrics)      |
| worker            | ops only: 127.0.0.1:9082/metrics, /readyz                |
| Postgres 17       | localhost:55432, db `sooquna` (`make psql`)                 |
| Valkey 8          | localhost:56379                                          |
| Meilisearch       | http://localhost:57700                                   |
| S3 (R2 stand-in)  | http://localhost:58333, buckets `sooquna-assets`, `sooquna-private` |
| Mailpit           | http://localhost:58025                                   |
| Gotenberg         | http://localhost:53000                                   |
| Accounts (login)  | https://accounts.sooquna.test:8443 (signup, login, MFA, /account, OAuth/OIDC) |
| Admin             | https://admin.sooquna.test:8443 (React SPA from `make admin-dev`; BFF at /bff/*, API proxied at /api/*) |
| Admin API         | https://api.sooquna.test:8443/admin/v1/me (Bearer token) |
| Storefronts       | https://{handle}.sooquna.test:8443 |
| Media CDN         | https://cdn.sooquna.test:8443 (public files, `/t/...` image transforms) |
| S3 uploads        | https://s3.sooquna.test:8443 (presigned browser uploads) |
| Grafana (opt-in)  | http://localhost:3300 after `make obs-up`               |

Host ports are offset from the defaults so they don't collide with locally installed services.

### `*.test` hostnames

For the fixed hosts, `/etc/hosts` is enough:

```
127.0.0.1 accounts.sooquna.test admin.sooquna.test api.sooquna.test cdn.sooquna.test s3.sooquna.test demo.sooquna.test
```

Each storefront handle needs its own line, or use dnsmasq for a wildcard:
`echo 'address=/.test/127.0.0.1' | sudo tee /etc/dnsmasq.d/sooquna-test.conf`.

Trust Caddy's local CA in your browser (needed for passkeys; other pages work after clicking through
the warning):

```sh
docker compose -f deploy/compose/docker-compose.yml cp caddy:/data/caddy/pki/authorities/local/root.crt ./caddy-root.crt
```

Then import `caddy-root.crt` as a trusted authority:
- **Chrome:** Settings → Privacy and security → Security → Manage certificates → Authorities.
- **Firefox:** Settings → Certificates → View Certificates → Authorities.

## Identity & OAuth (module 01)

- `accounts`, `api` and `admin` hosts are all served by `cmd/api`, routed by Host.
- `make .env` generates local `ENCRYPTION_KEYS` and `OAUTH_HMAC_SECRETS`. In production they come
  from the secret manager.
- Signing keys: `go run ./cmd/sooqunactl keys rotate` (every 90 days); `keys list` shows them. Locally
  the first key is created automatically.
- Turnstile is skipped locally when `TURNSTILE_SECRET` is empty; it is required in staging and production.
- Google/Apple sign-in turn on when their `GOOGLE_*` / `APPLE_*` variables are set.

## Authorization & audit (module 03)

- Every Admin API route is registered through `authz.Router` with a `Decl` (permission,
  `AnyMember` or `Authenticated`). `TestRouteCoverage` fails for any route without one.
- Services call `authz.Require(ctx, perm)` / `RequireOn(ctx, perm, locationID)` themselves, not only
  the router. Repositories use `authz.LocationScope(ctx)` for location-scoped staff.
- Mutating store routes must write `audit.Write(ctx, tx, …)` in the same transaction; a successful
  mutating request without one is logged as an error.
- Permissions are cached for 5 minutes under a per-store version number (epoch); call
  `authz.Service.Invalidate` after any membership or role change.

## Files & media (module 24)

- Uploads go straight from the browser to storage: `POST …/files/uploads` returns a presigned PUT
  to a private staging key; `POST …/files/uploads/{id}/complete` checks size and magic bytes.
- `internal/media` (no cgo) holds the service and API; `internal/media/mediaproc` holds the libvips
  pipeline and the `/t/…` transform handler, so only `storefront` and `worker` need libvips.
- Images: EXIF/GPS stripped, auto-rotated, sRGB, WebP widths immediately, AVIF in a follow-up job.

## Merchant journey (phase 1: modules 05, 06, 07, 23, 29)

Open https://admin.sooquna.test:8443: sign up (or "Create account" sends `prompt=create`), answer the
onboarding questions (merchant or partner), create a store in the 3-step wizard and watch it provision
live (SSE). The store lands in a 14-day trial; the admin has Home with the setup guide and Settings
(General, Plan, Users & permissions, Notifications with email log, Files, Activity log, Store status).
Partners get a dashboard at `/partners/{org}`: development stores, collaborator requests and transfers
to clients (the client accepts at `/transfers/accept`). The UI is English/Arabic with full RTL.

- `internal/partner`: organizations, onboarding, chooser, collaborator requests, transfers.
- `internal/store`: handles, creation, resumable provisioning (`store.provision` job), setup guide, launch.
- `internal/billing`: plans (`GET /public/v1/plans`), trials, trial reminders. Charging arrives in phase 4.
- `internal/notify`: message log + outbox, suppressions, SMTP2GO webhook (`SMTP2GO_WEBHOOK_TOKEN`), in-app notifications.
- `internal/shell`: event stream (`/stores/{id}/events/stream?ticket=`), saved views, bulk jobs.
- `web/admin`: Vite + React 19 + TanStack Router/Query + Tailwind v4.
- `web/marketing`: sooquna.com, static Astro + Preact islands (`make marketing-dev`; notes and claims in `web/marketing/NOTES.md`, `CLAIMS.md`).

## Catalog (phase 2: module 08)

Admin → Products: list with tabs, filters, sort, bulk actions (≤50 synchronous; "select all matching"
runs as a background job), product editor (options and variant matrix, media, rich-text description,
SEO, category, collections, tags, metafields), collections (manual, and smart with conditions kept up to
date by domain events), Settings → Custom data (metafield definitions, metaobjects), and CSV
import/export in the standard product CSV layout (exports from other platforms import unchanged).

- `internal/catalog`: products, variants, media, collections and rules, metafields/metaobjects, CSV.
- `internal/outbox`: domain events written in the same transaction as the change; the worker fans them
  out to subscribers on the `events` queue (`EVENT_WORKERS`).
- Taxonomy: the open product taxonomy (MIT, ~14.6k categories) is embedded and loaded by
  `migrate up`. It has no Arabic edition: the top two levels are translated in
  `internal/catalog/taxonomy/names_ar.json`; deeper levels fall back to English.
- Money in the API is decimal strings in the store currency (`"12.50"`), stored as minor units.
- Platform parity: new variants take `inventory_tracked` and `inventory_quantities`
  (`[{location_id, available}]`, needs `inventory.adjust` and location access) like `productCreate`;
  the index returns the usual inventory column (`tracked_variants`, `total_inventory`) and category,
  and sorts by inventory, type and vendor; bulk `add_to_collections` / `remove_from_collections`;
  smart conditions include product category (with subcategories) and inventory stock (kept current
  by `inventory_level.updated` events). Variants have their own page (`/products/:id/variants/:id`).

## Inventory (phase 2: module 09)

Admin → Products → Inventory: quantities per location (edit inline), state breakdown and adjustment
history, low/out-of-stock filters, CSV import/export (SKU or barcode + location). Also Transfers,
Purchase orders (suppliers, receiving with weighted-average cost, PDF via Gotenberg), Stock counts
(barcode scanner or camera), and Settings → Locations / Inventory.

- `internal/inventory`: every quantity change goes through `Engine.Apply` (sorted row locks, no
  oversell for "deny" variants, levels + ledger in one transaction). The checkout/order flow
  (Reserve → Commit → Fulfil, Release, CancelCommitted, Restock) and the Valkey `HotGuard` are ready
  for modules 11 and 13. A nightly job verifies ledger sums against levels.
- `internal/idempotency`: `Idempotency-Key` handling for stock-moving POSTs (replays the stored
  response for 24h).
- Existing stores got a "Main location" and inventory items for existing variants in the migration;
  new stores get theirs during provisioning.

## Customers (phase 2: module 10)

Admin → Customers: list with segment tabs, search (name, email, phone digits), tag/subscription/
account filters; customer page with stats, timeline and staff comments, contact, addresses (per-country
forms: Qatar zone/street/building, KSA national address, UAE emirate, ...), marketing consent with
history, tags, notes, tax exemption, metafields, duplicates + merge, data export and erasure.
Also Segments (query language with a live count and a condition builder), Privacy requests, CSV
import/export (standard columns) and Settings → Customer accounts.

- `internal/customers`: customers, addresses, consents (append-only history), timeline, merge
  (the merged id keeps resolving), erasure (row kept for orders, personal data removed), privacy
  requests, CSV jobs, and the storefront account realm (email code or password, `__sooquna_cs` session
  cookie, invites, resets) at `https://{store}/account/api/*` on the storefront binary.
- `internal/customers/segmentql`: the segment language (`number_of_orders >= 3 AND
  last_order_date > -90d`) parsed to an AST and compiled to parameterized SQL; fuzzed
  (`go test ./internal/customers/segmentql -fuzz FuzzCompile`). Large segments are snapshotted
  nightly. `SOOQUNA_PERF=1 go test ./internal/customers -run TestSegmentPerformance` checks the 2s
  budget on 1M customers (takes a few minutes).
- `internal/platform/phone` (E.164 via libphonenumber) and `internal/platform/address` (country
  schemas, validation, printing) are shared with checkout and shipping later.
- Orders arrive with module 13: order stats, `products_purchased(...)` and abandoned checkouts in
  segments, and the account order pages stay empty until then.
- Staff without `customers.view_pii` see masked emails, phones and addresses; exports of more than
  1,000 customers and erasure need a recent two-step sign-in.

## Taxes (phase 2: module 15, calculation part)

Admin → Settings → Taxes and duties: countries where the store collects tax (with VAT/TRN number),
a custom rate per country or region, overrides for products, collections and shipping (e.g.
zero-rated items), calculation settings (prices include tax, tax on shipping, rounding per line or
per invoice, storefront display), and a tax calculator that runs real products through the engine.

- `internal/tax`: `Config.Calculate` is a pure engine (inclusive and exclusive pricing, order
  discounts spread before tax, shipping tax, half-up rounding to the currency's minor unit,
  per-invoice rounding that still adds up per line). `Service.Calculate(ctx, tx, at, input)` loads
  the store's configuration and is what checkout (11) and orders (13) call; results are tax lines
  `{title, rate, amount, jurisdiction, source}`.
- Default rates live in the global `tax_rates` table with `effective_from/to` (KSA 5% → 15% in
  2020, Bahrain 5% → 10% in 2022, Qatar and Kuwait 0%): a rate change is a row, not a release.
  New stores collect in their home country when it has VAT.
- Invoices, credit notes, ZATCA e-invoicing and VAT reports are phase 4.

## Discounts (phase 2: module 16, discounts)

Admin → Discounts, modelled on established e-commerce platforms: list with status tabs (active / scheduled / expired), search
and filters; "Create discount" → amount off products, buy X get Y, amount off order, or free shipping;
editor with method (discount code or automatic), value, applies-to pickers, minimum requirements,
customer eligibility (segments or customers), usage limits, combinations, active dates in the store
time zone, a live summary, and a codes manager (add, generate up to 100,000, export CSV).

- `internal/pricing`: the discount engine (pure). Evaluates every candidate on the cart, then picks
  the best valid combination (most savings; ties to the earliest created) and returns per-line
  allocations in exact minor units. Property-tested: allocations never exceed a line and always add
  up. Checkout (11) will extend this package.
- `internal/discounts`: the admin resource, code lookup, `Evaluate(ctx, tx, cart)` (automatic
  discounts + entered codes, with dates, limits, once-per-customer and eligibility checked) and
  `Redeem(ctx, tx, …)` for orders (13): a conditional update so concurrent checkouts never exceed a
  usage limit (tested: 1,000 concurrent redemptions, limit 100 → exactly 100).
- Gift cards and store credit (also module 16) are payment methods at checkout; they come with
  checkout and payments (11/12).

## Shipping (phase 2: module 14, rates + local delivery)

Settings → Shipping and delivery, modelled on established e-commerce platforms: the General profile (every product not in
another profile) and custom profiles (their own products and rates), each shipping from location
groups to zones (countries, or chosen regions: emirates, governorates, Qatar municipalities; "Rest
of world") with flat, price-based or weight-based rates (free over an amount, transit time, delivery
promise). Local delivery per location: a map pin, areas by distance, drawn on the map (Leaflet +
OpenStreetMap tiles) or by Qatar zone numbers / postal codes, each with price, minimum order and
free-over, plus a delivery calendar (time slots with capacity, same-day cut-off, lead days, blackout
dates). Pickup in store per location, saved packages, and "Test your rates" (products + an address →
what checkout would offer).

- `internal/shipping/engine.go` (pure): picks each profile's location group (from where the cart is
  stocked) and its most specific zone (region > country > rest of world), filters rates by the
  profile's subtotal/weight, and combines profiles the usual way (same-named rates added up,
  otherwise the cheapest of each as one "Shipping" rate). Local delivery comes from the closest
  location whose area covers the address; pickup lists pickup locations nearest first. Every option
  has a stable handle that checkout (11) stores and re-checks when the order is placed.
- Geometry (radius, polygon) is computed in Go: PostGIS isn't a trusted extension (installing it
  needs a superuser, also on managed Postgres) and a location has only a few areas.
- `Service.Calculate(ctx, tx, …)`, `SlotsIn`, `BookSlot` / `ConfirmSlot` / `ReleaseSlot` are for
  checkout (11). Slot capacity is a guarded update (tested: 40 concurrent bookings of a 5-place
  slot → exactly 5); unconfirmed holds expire (`shipping.expire_slot_holds`, every minute).
- The setup guide's "Set up shipping" step and the launch check pass once there's a rate, local
  delivery or pickup. Courier accounts, labels and tracking (Snoonu, Aramex) are phase 4.

## Cart & checkout (phase 2: module 11)

On the store domain (`cmd/storefront`), modelled on established e-commerce platforms:

- Cart: a server-side cart behind the `cart` cookie with the standard Liquid-platform AJAX API — `GET /cart.js`,
  `POST /cart/add.js` (JSON or a product form; one item or `items[]`), `/cart/change.js`,
  `/cart/update.js` (quantities, note, attributes, `discount`), `/cart/clear.js` — returning
  the standard shapes (minor units, `key`, `final_line_price`, `{status, message, description}`
  errors). Same variant + properties merge into one line; adding beyond stock is refused, changes
  are capped at what's available. A signed-in buyer's carts are merged across devices. A plain
  `/cart` page stands in until the theme's cart template (17).
- Checkout: `/checkout` opens `/checkouts/{token}`, our own one-page, server-rendered page (not
  theme Liquid): contact, ship or pick up, the country's address form, rates/local delivery with
  time slots/pickup from shipping (14), payment methods (12), billing address, tip, note, terms,
  and the order summary with discount codes. Every change re-prices on the server and swaps the
  re-rendered parts (one set of Go templates; ~10 KB of JS); strict CSP, English/Arabic RTL,
  branding from Settings > Checkout (logo, accent colour, corner radius).
- `internal/checkout/price.go` is the one pricing pipeline for cart and checkout: base prices →
  product and order discounts (16) → shipping → shipping discounts → taxes (15) → tip → total.
- "Pay now" re-validates everything and requires the price signature the buyer saw: a changed
  price, stock, rate or discount blocks payment and shows the new totals. It then reserves stock
  (09) and the delivery slot (14) and starts the payment. Order creation is idempotent per
  checkout (tested: 10 concurrent "Pay now" → one order).
- Payments (12) and orders (13) plug in through `checkout.Payments` / `checkout.Orders`; until
  then "Pay now" stays disabled with a notice.
- Admin: Settings > Checkout and Orders > Abandoned checkouts (open, with contact details, idle
  for an hour — `checkout.sweep` every 5 minutes) with a recovery link. Recovery emails come with
  marketing (27).

## Payments (phase 2: module 12, COD + SkipCash)

Settings > Payments, modelled on established e-commerce platforms: payment providers (SkipCash: cards, Qatar, QAR) and
manual methods (cash on delivery with an optional fixed or % fee and min/max order totals).

- PCI: buyers pay on SkipCash's hosted page; card data never reaches us. Merchant credentials are
  envelope-encrypted (`ENCRYPTION_KEYS`, now also read by the storefront), shown masked, and
  changing them needs step-up. Development stores always run in test mode (SkipCash sandbox).
- `internal/payments/skipcash.go`: requests are signed exactly like SkipCash's reference
  (HMAC-SHA256, base64, ordered `Key=value` fields, empty ones left out — pinned by a test
  against the Node implementation).
- Flow: "Pay now" records a payment attempt (idempotent per checkout) and redirects to SkipCash.
  Three signals confirm it — the buyer's return (`/payments/skipcash/return` on the store domain),
  the webhook (`POST /hooks/payments/skipcash/{store_id}` on the API host, stored raw first, 90-day
  retention) and the `payments.reconcile` job (every 2 minutes; unsettled after an hour = expired,
  stock and slot released). Each one asks SkipCash for the status (never trusting URL or webhook
  bodies) and checks the amount; the first completes the checkout, the rest are no-ops (tested:
  return + 3 duplicate webhooks + the job → one order).
- Cash on delivery places the order at once with a pending sale; the fee is a line in the checkout
  summary. `payment_transactions` is the append-only ledger orders (13) build on.
- Merchants paste the return and webhook URLs shown in Settings > Payments into the SkipCash portal.

## Orders & fulfillment (phase 2: module 13)

Orders, Drafts and the order page, modelled on established e-commerce platforms. An order is a frozen copy of what was
bought (prices, discounts, taxes, addresses) with three independent statuses: payment
(`pending` … `refunded`), fulfillment (`unfulfilled` … `on_hold`) and state (open, archived, cancelled).

- `internal/orders/create.go`: checkout (11) and draft orders share one insert. Numbers come from
  `store_settings.next_order_number` under a row lock (`#1001`, with the store's prefix/suffix);
  the buyer is found or created as a customer; discount uses are counted; lines ship from where
  checkout reserved stock; lines that don't ship are done at once. Buyer gets an order
  confirmation with the order table; staff with `orders.view` get a "New order" notification.
- Fulfillment orders (one per location) hold what's left to send. Fulfilling locks those rows, so
  concurrent requests never over-ship (tested: 12 parallel requests for 3 units → 3 succeed).
  Shipping takes tracking (Aramex, DHL, FedEx, Qatar Post, SMSA and UPS fill in the link); local
  delivery goes out for delivery → delivered; pickup is ready for pickup → picked up. Holds,
  cancelling a fulfillment (stock is committed again) and delivery status emails are included.
- Money: "Mark as paid" (cash on delivery collected, transfers) adds a sale to the ledger. Refunds
  have a dry run (`/refunds/calculate`) and take unshipped units first (released from committed),
  then returned ones (restocked at a chosen location). Per-unit shares are exact, so refunding every
  unit returns exactly what each line cost (tested on random drafts). SkipCash refunds are recorded
  as manual: the merchant returns the money in the SkipCash portal for now.
- Cancel (reason, refund, restock, notify) works before anything shipped; archive/unarchive, tags,
  notes, contact and shipping address edits (before fulfillment), staff comments and a timeline.
  Staff without `orders.view_all` only see orders their locations ship.
- Draft orders: products or custom items, item and order discounts (% or amount), a custom
  shipping rate, tax exemption, live totals; completing one commits stock and creates the order
  as paid or payment pending. "Duplicate" turns an order back into a draft.
- Admin: Orders index (tabs incl. COD to collect, search by number/customer/SKU/product),
  order page, fulfil and refund pages, a printable packing slip, Drafts, and the customer's orders.
- Not yet: order editing, returns, draft invoices / payment links, gateway refunds.

## Themes & storefront rendering (phase 3: module 18, first theme)

Online Store 2.0-style themes, rendered by the storefront (`cmd/storefront`).

- **Format** (`internal/theme/themepkg`): `layout/`, `templates/` (JSON or Liquid, `product.<suffix>.json`),
  `sections/` with `{% schema %}` and section groups (`header-group.json`), nestable theme `blocks/`,
  `snippets/`, `custom_pages/` (served at `/custom/<name>`), `assets/`, `config/settings_{schema,data}.json`,
  `locales/`. The theme check runs on upload, publish and every file save, with file + line errors.
- **Storage** (`internal/theme`): first-party themes live in `/themes/<key>` and are loaded into
  read-only `library_*` tables by `make migrate`. A store's themes point at those blobs and only store
  files it changes (`theme_blobs`, with `theme_file_versions` history). New stores get the default theme
  at provisioning; older stores on their first storefront visit. Admin: Online Store > Themes (publish,
  preview link, duplicate, rename, download/upload .zip, delete; at most 20 themes).
- **Liquid** (`internal/render`, osteele/liquid + our tags/filters): output is escaped by default and
  `safe`/`raw` output can't bypass it (sanitized rich text and our HTML filters are trusted). Tags:
  `render` (isolated, theme snippets only; no `include`), `section`, `sections`, `content_for 'blocks'`,
  `form`, `paginate`, `style`/`stylesheet`/`javascript`, `layout`, `liquid`, `echo`. Filters include money,
  `t` (with Arabic plural rules), `image_url`/`image_tag` (srcset, sizes, intrinsic size), `asset_url`
  (content-hashed), dates (store timezone, Arabic month names), `json`, colors, `structured_data`.
  `blank`/`empty` and keyword-only filter arguments are supported by a small preprocessor.
- **Routes**: `/`, `/products/{handle}` (+ `.js`), `/collections`, `/collections/{handle}` (sort, pagination),
  `/search` + `/search/suggest`, `/cart`, `/custom/{name}`, `/recommendations/products`, `/password`,
  `/robots.txt`, themed 404; `?sections=` / `?section_id=` return sections for cart drawers and filters;
  `/ar/...` serves the Arabic storefront (RTL). Stores are behind their password until launch; staff
  preview links (24 h) bypass it and show any theme with a preview bar and inline Liquid errors.
- **Sahil** (first theme): fashion/lifestyle, Arabic-first. 29 sections, 33 theme blocks, 3 presets
  (Sand, Night, Bloom), cart drawer, quick view, predictive search, sticky add to cart, variant swatches,
  size chart (custom page), COD badges, delivery estimate, WhatsApp button, countdown; vanilla JS only.
- Menus and pages come with module 21 (themes get a generated main menu until then).

## Storefront rendering (phase 3: module 17)

- **Page cache** (`internal/render/cache.go`): anonymous visitors without a cart get pages from Valkey
  (5 min, keyed by store cache epoch, status, language and normalized URL; tracking parameters ignored).
  Product, collection, inventory, location, theme, store and content events bump the store's epoch
  (`render.Subscribe`, worker); store settings and launch bump it directly. Shareable responses carry
  `Cache-Control: public, s-maxage=60` and `Cache-Tag: store-{id}`; personal ones `private, no-store`.
  Measured on a test store: rendered pages 17–30 ms p50, cache hits under 1 ms.
- **Render limits**: every loop goes through a guard (10,000 iterations per loop, 100,000 per page;
  over that the loop is cut short and the error recorded), 8 concurrent renders per store and process
  (then 503), a 4 s wall clock, 5 MB output, 200 sections, nesting depth 10.
- **Theme errors**: Liquid errors render as nothing on the live site (inline in previews) and are kept
  7 days per theme; Online Store > Themes lists them.
- **SEO**: `/sitemap.xml` index with products, collections and pages sitemaps (50,000 URLs per file,
  hreflang alternates, product images); `robots.txt` overridable with `templates/robots.txt.liquid`
  (`{{ robots.default }}`); stores behind their password aren't crawled; paginated canonicals;
  `X-Robots-Tag: noindex` on search, cart, password and 404.
- **Domains & headers**: other hosts 301 to the store's primary domain (path kept); CSP limits framing
  to the admin (theme editor), plugins and `<base>`; search is rate limited per visitor (60/min).
- Not yet: streaming the `<head>` early, a data (fragment) cache layer, CDN tag purges.

## Online store content (phase 3: module 21)

- **Admin** (the usual placement): Online Store > Pages and Preferences; Content > Menus (with URL
  redirects), Blog posts (blogs, comments) and Form submissions; Settings > Policies. API under
  `/admin/v1/stores/{id}/` — `pages`, `blogs`, `articles`, `comments`, `menus`, `link-targets`,
  `theme-templates`, `redirects` (+ CSV `import`/`export`), `policies/{kind}`,
  `online-store/preferences`, `form-submissions` (`internal/content`).
- **Pages and blog posts**: rich text sanitized on write (bluemonday; video iframes from YouTube, Vimeo and
  Google Maps only), Visible / Hidden / scheduled (`content.publish_scheduled` runs every minute),
  alternate theme templates and custom pages. Changing a page, blog, post, product or collection handle
  adds a 301 from the old URL.
- **Comments**: per blog — disabled, moderated, or auto-published. Honeypot and link heuristics send
  likely spam to the Spam tab; pending comments notify staff.
- **Menus**: up to 3 levels and 250 items. Items link by id (product, collection, page, blog, post),
  so handle changes follow; deleted targets are flagged in the editor and left out of the store. New
  stores get `main-menu` and `footer`; those two can't be deleted.
- **URL redirects**: unique per path (case-insensitive), loops refused, query strings carried over,
  optional "redirect even if the page exists". The CSV import reports bad rows and keeps the good ones.
- **Policies**: refund, privacy, terms, shipping, contact and legal are drafted from the store details
  (English or Arabic) and served at `/policies/{handle}`.
- **Preferences**: home page title and description, social sharing image, storefront password and
  message, spam filtering, blocked countries (`CF-IPCountry`).
- **Storefront**: `/pages/{handle}` (`contact` template posts to `/contact`; messages are stored
  and emailed to the store's contact email), `/blogs/{blog}`, `/tagged/{tag}`, `.atom` feed,
  `/blogs/{blog}/{post}` with comments, `/policies/{handle}`, and `/{type}/{handle}` for entries of
  renderable metaobject definitions (with `templates/metaobject/{type}`). Themes without page, blog or article
  templates get a plain built-in layout. Content events purge the page cache.
- Not yet: a theme update action (stores keep their installed copy of Sahil), translated page content,
  reCAPTCHA-style challenges.

## Domains & SSL (phase 3: module 22)

- **Settings > Domains** (`internal/domains`, API `/admin/v1/stores/{id}/domains`): the store's own
  `{handle}.sooquna.store` address plus connected custom domains, one primary. Other domains 301 to the
  primary (path and query kept) unless set not to redirect.
- **Connect**: the hostname is checked (valid, IDN → punycode, not ours, not on the brand/bank
  blocklist, at most 20 per store); connecting `example.com` adds `www.example.com` too. The admin
  shows the records to add — `A @ → INGRESS_IPV4` for apex domains, `CNAME → shops.{STOREFRONT_DOMAIN}`
  for subdomains, and a `TXT _sooquna-challenge` record when another store has the domain — next to what
  DNS currently answers.
- **Verification** (`domains.verify` job): every minute for 15 minutes, then every 15 minutes up to
  72 hours, or "Verify now". It accepts A/AAAA at the ingress or a CNAME chain ending at the target,
  explains Cloudflare's proxy (orange cloud), and checks that CAA allows Let's Encrypt. Once verified
  the host goes into `domains_index`, and `domains.warmup` makes the first HTTPS request so Caddy
  issues the certificate ("SSL pending" → "Connected", staff notified).
- **SSL**: Caddy on-demand TLS asks the storefront's `/internal/domain-check?domain=` first, which
  answers 200 only for hosts a live store serves (rate-limited per host). A `Provisioner` interface
  (`CaddyOnDemand` now; Cloudflare for SaaS later) wraps it.
- **Health** (`domains.monitor`, daily): DNS still pointing here and the certificate valid for 14+ days.
  DNS gone for 7 days → disconnected, staff notified, the primary falls back to the store address.
  Check logs are kept 30 days.
- **Store address**: renaming the handle is allowed every 30 days; the old address redirects, and stays
  reserved, for 90 days.
- **Local try-out**: `.env` has `INGRESS_IPV4=127.0.0.1` and `DOMAINS_WARMUP_INSECURE=true`, and with
  no `DOMAINS_DNS_SERVERS` the system resolver (which reads `/etc/hosts`) is used. Add e.g.
  `127.0.0.1 noor-shop.test www.noor-shop.test` to `/etc/hosts`, connect `noor-shop.test`, and open
  `https://noor-shop.test:8443`.
- Not yet: buying domains, the email sender domain (SPF/DKIM), Apple Pay domain registration (comes
  with Apple Pay, module 12), market domains (28), shared certificate storage across Caddy nodes (35).

## Search & filtering (phase 3: module 25)

- **Engine**: Meilisearch (`MEILI_URL`; `internal/platform/meili` is a small client). Shared indexes,
  always filtered by `store_id`: `sf_products`, `sf_content` (collections, pages, posts), `adm_products`,
  `adm_orders`, `adm_customers`, prefixed with `SEARCH_INDEX_PREFIX`. Without `MEILI_URL` (or if it's
  down) the storefront falls back to database search.
- **Arabic**: documents and queries are normalized the same way (no tashkeel or tatweel; أ إ آ → ا,
  ة → ه, ى → ي, Arabic-Indic digits → 0-9), so "عبايه" finds "عباية". Typo tolerance and prefix
  search come from Meilisearch. Ranking: an explicit sort first, then words, typo, proximity, attribute
  (title > tags > vendor > type > SKU > description), exactness, in stock first, merchant boost.
- **Synonyms** per store (Online Store > Search & discovery). Indexes are shared, so groups expand at
  index time: a product mentioning "عباية" also carries "abaya" and "abaaya". Saving a group reindexes
  the store.
- **Storefront**: `/search?q=&type=product,page,article&sort_by=` mixes pages and posts with products,
  with filters and sort; predictive search (`/search/suggest`, `/search/suggest.json`) returns
  products, collections, pages, posts and popular past searches. Searches are counted per day
  (`search_terms`): top and zero-result terms show in the admin.
- **Filters** (the standard `filter.v.availability`, `filter.v.price.gte/lte`, `filter.p.product_type`,
  `filter.p.vendor`, `filter.p.tag`, `filter.v.option.<name>`, `filter.p.m.<ns>.<key>`,
  `filter.p.t.category`) on collection and search pages, as `collection.filters` / `search.filters` with
  `url_to_add` / `url_to_remove`. Counts are disjunctive (a selected value doesn't hide its siblings).
  Collections without active filters still list from Postgres. Merchants choose filters in Search &
  discovery; stores that never chose get availability, price, product type, brand and their top
  options. Sahil shows them as dropdowns with pills.
- **Indexing**: product, variant, inventory, collection, page, post, order and customer events queue
  `search.index` (2 s later; idempotent). `search.reindex` rebuilds a store with no gap (new version,
  then older documents removed); `search.drift_check` samples products nightly and reindexes stores
  that drifted. Ops: `sooqunactl search setup`, `sooqunactl search reindex <store|all>`.
- **Admin**: Cmd+K / Ctrl+K searches products, orders and customers (`GET /search`) within the caller's
  permissions: without `customers.view_pii`, customers by name and orders by number or name only, with
  masked email and phone; location-limited staff see their locations' orders. `POST /search/token`
  issues a 15-minute tenant token with the store filter signed in (crafted filters can't widen it).
- Not yet: per-language documents and market prices (28), merchandising (pinned or buried products per
  query), click tracking (26), numeric range filters on metafields. Cached search pages aren't counted
  again while cached.

## Database

- Roles (`db/bootstrap/roles.sql`): `sooquna_owner` runs migrations, `sooquna_app` is used by the apps
  with RLS enforced, `sooquna_platform` is for global tables, `sooquna_readonly` is for read access.
- New migration: `make migration name=add_things` creates `db/migrations/YYYYMMDDHHMM_add_things.sql`.
- Migrations run through `cmd/migrate` (goose, then River's queue tables) with `lock_timeout=3s`.
  They are forward-only in staging and production.

## Multitenancy rules (specs 02)

Every store-owned table needs `store_id uuid NOT NULL`, indexes that start with `store_id`, and:

```sql
ALTER TABLE things ENABLE ROW LEVEL SECURITY;
ALTER TABLE things FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON things
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
```

Then add a fixture row to `internal/testutil/tenantfixtures`. The isolation suite finds every
tenant table automatically and fails for any table without a fixture. `make lint-rls`, which also
runs in CI, fails the build if the policy is missing or malformed.

In Go:
- Tenant queries run only inside `TenantDB.WithStore(ctx, storeID, func(tx db.TenantTx) error {...})`.
- Global tables are read through `PlatformDB`.
- Cache keys come from `cache.ForStore(id).Key(...)` or `cache.GlobalKey(...)`. A lint test rejects literal keys outside the `s:` and `g:` prefixes.
- Tenant jobs embed `jobs.Store` and use `jobs.InsertForStore` and `jobs.AddStoreWorker`.

## Tests

`make test` runs everything with `-race`. Integration tests start Postgres through testcontainers:
the schema is migrated once into a template database, and each test gets its own clone
(`internal/testutil/pgtest`). `make test-unit` skips them.

## Layout

```
cmd/{api,storefront,worker,migrate}   binaries
internal/platform/                    config, otel (logs/traces/PII scrubbing), httpx, db, cache,
                                      jobs (River), money, errs, ids, clock, boot
internal/testutil/pgtest              real-Postgres test databases
db/migrations, db/bootstrap           SQL
deploy/                               compose, Caddyfile, Dockerfile
```

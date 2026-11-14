# V2 readiness

What's in place for the V2 modules (`specs-v2/`, start with `00_v2_index_and_integration_map.txt`;
"ecom" there means Sooquna), and the rules for building them without affecting
running stores. Prepared 2026-11-04, before launch.

## Ready now

| Hook (specs-v2/00 §4) | Where | For |
|---|---|---|
| `cart_lines.selling_plan_id` (uuid, null) | migration `202611040065_v2_hooks` | 41 subscriptions, 52 pre-orders |
| `order_lines.selling_plan` (jsonb object, null): the plan as sold | same | 41, 52 |
| `order_lines.parent_line_id` (null, FK to `order_lines`, cascades) | same | 51 bundles |
| `products.combined_listing_role` (`parent` / `child`, null) | same | 64 combined listings |
| `orders.source`: `web`, `draft`, `api`, `pos`, `sample`, `app`, `marketplace_<x>`, `social_<x>` | same | 39, 43, 62, 63 |
| Pricing pipeline as stages: `checkout.PricingStage`, `Service.InsertPricingStage(after, stage)` | `internal/checkout/price.go` | 42, 43, 50, 51 |
| Buyer identities that can link across stores (`customer_identities`) | V1 | 40 |
| Pluggable notification channels (WhatsApp already one) | `internal/notify` | 58 |
| Organizations own stores | V1 | 65 |
| `model3d` media kind | V1 | 68 |
| Admin usable on phones | V1 | 44 stage A |
| One helper for every customer-facing store link: `storelinks` (shop vs hosted pages) | `internal/storelinks` | 69 headless kit |

Nothing reads or writes the new columns yet: every one is nullable with no
default, so they cost nothing on live stores until a module uses them.

### Using them

- **Selling plans.** Cart line keys are the variant plus a hash of the
  properties (`cart_lines.line_key`); when 41/52 arrive, the selling plan must
  go into that key too, so the same variant on and off a plan are two lines.
  The `selling_plans` table comes with those modules, and with it the
  foreign key from `cart_lines.selling_plan_id`.
- **Bundles.** The bundle is the parent order line; its components are lines
  with `parent_line_id` set. Fulfilment, refunds and stock work on component
  lines; order totals count the parent only. Pricing: insert a stage after
  `"lines"` that sets the bundle's price in both `PricingRun.Out.Lines` and
  `PricingRun.Cart.Lines` (the discount engine reads the latter).
  `TestPricingStageInsert` shows the pattern.
- **Pricing stages.** Built-in order: `lines` → `discounts` → `shipping` →
  `tax` → `totals`. B2B price lists and bundles go after `lines`, loyalty
  after `discounts`. Register stages while wiring the app (`internal/app`),
  never per request. A stage must give the same result for the same input:
  the checkout signature (`Breakdown.Signature`) depends on it.
- **Store links.** Every link to a store (emails, WhatsApp, feeds, the
  Storefront API, checkout, payment returns, the theme's own URLs and
  sitemaps, handle-change redirects) comes from `storelinks`. Shop pages
  (products, collections, pages, blogs, cart) and hosted pages (checkout,
  order status, invoices, payment returns, account, review and gift card
  pages, tracked links, feeds) have separate bases, both the store's
  storefront address today. `TestNoHandBuiltShopLinks` fails the build if a
  shop path is built by hand anywhere else. For 69: give `tenancy.StoreContext`
  the store's frontend address and use it as the shop base in
  `storelinks.For`; nothing else changes. WhatsApp's approved templates have
  one fixed base (the hosted one), so for a headless store the hosted address
  must redirect shop paths (`/products/…`) to the frontend.
- **Order sources.** Channel names are lower case, e.g. `marketplace_noon`,
  `marketplace_amazon_ae`, `social_meta`, `social_tiktok`; the database
  accepts any `marketplace_…` / `social_…` name, so a new channel needs no
  migration.

## Progress

### 58 WhatsApp commerce

| Part | State |
|---|---|
| a) Order, shipping, COD, refund, back-in-stock and abandoned-checkout messages (templates, approval, email fallback) | V1 |
| d) Shared inbox: inbound messages, conversations linked to customers by phone, replies inside the 24-hour window, the follow-up template outside it, notes, assignment, labels, open/waiting/closed, quick replies, away message with business hours, delivery ticks, live updates and typing presence, the customer sidebar (orders, left checkout) | Done 2026-11-14: `internal/inbox`, migration `202611140067_inbox`, admin People › Inbox. Store feature `whatsapp_inbox` (off by default); permissions `inbox.view`, `inbox.reply` (Support role has both) |
| b) COD confirmation with tap buttons (Confirm / Cancel / Change address) | Next |
| a) Missing templates: payment link, return updates, login code | To do |
| e) Catalog sync, WhatsApp carts to draft orders | To do |
| f) Order attribution from conversations | To do |
| g) Broadcasts with marketing templates | To do |
| Embedded Signup | To do; needs Meta Tech Provider approval for Sooquna |

Notes:
- Meta's `messages` webhook field carries both customer messages and delivery updates; stores already
  subscribed for delivery updates need nothing new.
- `conversation_messages` is partitioned monthly; the daily partition job (`audit.partitions`) now creates
  its months, and those of `inventory_adjustments`, which had none after the migration's first four.
- Erasing a customer deletes their conversations.

## Rules for building V2 without affecting running stores

1. **Every module ships off.** Register it as a store feature
   (`internal/features/registry.go`, not `DefaultEnabled`), gate its routes,
   jobs and theme sections on the feature (`capability` in theme schemas), and
   let merchants turn it on. Plan limits go through the same registry.
2. **Migrations only add.** New tables, nullable columns or columns with a
   constant default, new indexes (`CREATE INDEX` is fine at today's size; use
   `CONCURRENTLY` in a no-transaction migration once tables are large). To
   change or remove something: add the new shape, ship code that writes both,
   backfill, switch reads, then drop the old one in a later release
   (expand/contract). Widening a CHECK: add it `NOT VALID`, then `VALIDATE`
   (see `202611040065_v2_hooks.sql`). Never edit an applied migration.
3. **Every migration goes up, down and up** (CI's `migrations` job) and
   runs `make sqlc` when a table's columns change.
4. **Heavy background work gets its own queue.** Marketplace and social sync
   (62, 63), the 3D pipeline (68), Flow (55) and event destinations (67) each
   get a River queue with its own worker limit, the way `media`, `events` and
   `webhooks` do (`QueueX` constant in the package, an env var in
   `cmd/worker`), so they can never slow down emails, webhooks or checkout
   jobs.
5. **New tenant tables** follow the RLS template (`make lint-rls`) and are
   added to `storeexport` (or its `keptOnPurge` list).
6. **Cross-store reads** (65 org reporting, 40 marketplace) use the platform
   role, never the store role, and belong on a read replica once one exists
   (`docs/runbooks/deploy-digitalocean.md`, "Growing beyond one droplet").

## Deferred, and when to add it

| Hook | Add with | Why not now |
|---|---|---|
| `push_subscriptions` with a `platform` column | 44 stage A (wave 1) | Nothing sends push yet; create the table with the module, platform column included. |
| Shipping `RateModifier` hook | 43 functions / 46 platform rates (wave 4) | Same shape as the pricing stages; small. |
| Gateway card vaulting (`VaultPaymentMethod`) | 41 subscriptions (wave 4) | Gateways already use optional capability interfaces (`internal/payments/gateway.go`). Needs a gateway that can vault without a buyer OTP: SkipCash can't. |
| Theme `@app` blocks and `content_for 'app_embeds'` | 43 app platform (wave 4) | Renderer and editor work; no apps to embed yet. |
| Platform-wide search index | 40 shopper app / marketplace (wave 4) | The only cross-tenant module; it must sit above cells if those are ever built. |

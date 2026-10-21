# Module 39/32 — Storefront default features: discovery notes

Spec: `sooquna-specs/39_defaults.txt` (titled "MODULE 32" inside; build order lists it as 39).

## Corrections to the spec (decided earlier, they win)

- **Addresses are global, not Qatar-only.** The spec's "Qatar address fields (zone/street/building)"
  is superseded: every country uses address1/address2/city/state/zip/country
  (`internal/platform/address`, migration 0036). Features here use those fields.
- **Money is the store's currency, not hard-coded QAR.** Stores already carry a currency
  (`stores.currency`, markets in module 28). QAR is just the default for Qatar stores.

## §0 answers

### 1. Storefront renderer
- `internal/render` — Go Liquid renderer (osteele/liquid + our tags/filters), standard Liquid-platform style
  theme files. `renderer.go` mounts routes (`/`, `/products/{handle}`, `/collections/...`,
  `/search`, `/cart`, `/custom/{name}`, `/recommendations/products[.json]`, ...).
- Per page: `tenancy.FromContext` gives the store; the published theme is compiled once and
  cached (`compiled.go`, `cache.go`); `config/settings_data.json` gives theme settings;
  sections/blocks come from template JSON + section groups. Page cache in Redis
  (`r.pageKey`) — anything a feature adds to rendered HTML must be part of the cache key
  or be loaded client-side.
- Globals (`renderer.go` ~540–650): `shop`, `routes`, `customer`, `settings`, `localization`,
  `recommendations` etc. A `features` global slots in here.
- `content_for_header` (`state.go: header()`) is where the platform injects per-page
  head content — the right place for a feature's JS/CSS only when it's enabled.

### 2. Go API layout
- chi routers. Admin API: `internal/adminapi` mounts each module's `Routes`; handlers
  take `authz.Decl` permissions, write audit events, use `db.TenantDB.Tx` (RLS via
  `app.store_id`), optimistic `version` columns, `errs.*` problem responses.
- Storefront (public) API: `cmd/storefront` → `app.StorefrontRoutes`; store resolved from
  Host; modules add their own routes (cart API, checkout, `/account/api` in
  `customers/storefront.go` with CSRF header + Origin check + `ratelimit.Limiter`).
- Migrations: goose SQL in `db/migrations` (latest 0037); one table set per module;
  RLS `tenant_isolation` policy + FORCE RLS on every tenant table.
- Jobs: River (`internal/platform/jobs`), workers in `cmd/worker`; events via outbox
  (`bus.Subscribe(name, "order.*", ...)`).

### 3. Feature flags / per-store settings
- **No `feature_flags` table exists.** Per-store settings are one table per module
  (`store_settings`, `checkout_settings`, `online_store_prefs`, `invoice_settings`, ...).
- Plan gating exists: `plans.features jsonb` (e.g. `{"einvoicing": false}`) read through
  billing. This is the "platform-gated" hook.
- Super admin (module 31) is not built yet, so "superadmin locks a capability off"
  needs a column now and a UI later.
- **Proposal:** capabilities as a code registry (`internal/features`, static Go definitions —
  a `capabilities` table would duplicate code), plus a tenant table
  `store_features(store_id, capability_key, enabled, locked, enabled_by, enabled_at)`.
  Effective = plan allows ∧ not locked ∧ (row.enabled, or default_enabled when no row).

### 4. Theme editor ("visual studio") schema
- Compatible with other Liquid platforms: sections and theme blocks declare `{% schema %}` settings; global
  settings in `config/settings_schema.json` (groups: Logo, Colors, Typography, Layout,
  Product cards, Badges, Cart, Social media, Search); values in `settings_data.json`;
  drafts in `theme_editor_drafts`. Editor UI: `web/admin/src/routes/online-store/customize`.
- No app-embed / "@app" block support and no deep-link into a section from outside.
- **Proposal:** each capability is a theme setting group (`settings_schema.json` entries
  tagged with the capability key) + theme blocks/sections; the editor hides groups/blocks
  whose capability is off; add `?section=` / `?group=` deep-link to the Customize route.

### 5. Customer accounts
- Shoppers do have accounts (module 10): `customers`, `customer_sessions`
  (cookie `__sooquna_cs`), OTP/password login, `customer_accounts` = disabled/optional/required
  (default optional). JSON API at `/account/api/*` (me, orders, addresses).
- **Gap:** no themed account pages — `routes.account_url` etc. point to `/account*` but the
  storefront has no templates for them. Wishlist/reviews/reorder/order history need at least
  login + account pages. Guest identity = cart/checkout tokens only.

### 6. Notifications
- `internal/notify`: SMTP2GO email via River `notify.send`, per-type templates en/ar,
  `notification_settings`, idempotent sends, suppressions.
- `messages.channel` allows `email|whatsapp|sms`, but **only email is implemented** — no
  WhatsApp/SMS provider.

## Existing vs net-new

| Capability | Exists | Net-new |
|---|---|---|
| wishlist | — | all (table, API, block, guest localStorage merge) |
| product_search | `internal/search` (Meilisearch), facets, predictive search, `search_filters` | capability wrapper only |
| variants_display | `blocks/variant-picker.liquid`, variant data | swatches/per-variant image settings only |
| reviews | — | all (tables, moderation admin, block, verified buyer) |
| related_products | `/recommendations/products`, `sections/related-products.liquid` | recently-viewed (localStorage) |
| back_in_stock | — | all (table, endpoint, restock trigger off inventory events, email) |
| abandoned_cart | `checkouts.abandoned_at` marking, segment | recovery job + emails — **this is spec 27 §1, next in phase 4** |
| discounts_storefront | engine (16), code field in cart/checkout, automatic discounts | free-shipping bar block only |
| cod_confirmation | COD gateway | all (confirm step / OTP, order hold until confirmed) |
| whatsapp_share | `blocks/share.liquid`, `whatsapp-cta`, `whatsapp-button` | capability wrapper |
| order_notifications | email order updates (23) | WhatsApp/SMS channel — needs a provider |
| product_badges | `snippets/badges.liquid` (sale, sold out), `product-badges` block | new / bestseller / low-stock |
| announcement_bar | `sections/announcement-bar.liquid` (rotating) | schedule, dismissible |
| newsletter_capture | newsletter section/block, subscribes customer w/ consent | admin list view |
| stock_status | `blocks/inventory-status.liquid` (in/low/out on PDP) | listing cards |
| size_guide | `blocks/size-chart.liquid`, `custom_pages/size-guide.liquid` | per-category content |
| order_tracking | order status page by token (`/checkouts/{token}/thank-you`), courier tracking (14) | lookup page (order # + email) |
| returns_requests | refunds (13) | request queue (no returns tables yet) |
| reorder | — | needs account pages |
| gift_cards | `products.gift_card` flag only | spec 16 §4 not built |
| gift_message | checkout note | gift-message field |
| quick_view | `templates/product.quick-view.json` | capability wrapper |
| image_zoom | gallery opens full image in a new tab | in-page zoom |

## Open decisions (spec §6) — proposed defaults

1. **Shopper accounts:** yes (they exist). Build minimal themed account pages as part of
   wishlist/reviews; guest wishlist in localStorage merges on login.
2. **Search:** reuse Meilisearch (already built).
3. **Default ON/OFF:** ON for search, variants, related, discounts surface, share,
   badges, stock status, quick view, image zoom, announcement bar, newsletter,
   cod_confirmation (spec says default ON). OFF for wishlist, reviews, back_in_stock,
   gift_message, size_guide, returns, reorder. Gift cards gated to paid plans.
4. **WhatsApp:** no provider yet → WhatsApp parts ship as "share" links only; WhatsApp
   messaging waits for a provider choice (Meta Cloud API per-store number vs platform number).
5. **Abandoned cart:** do it as spec 27 §1 (next in build order) — 1h, 24h, 72h, stop on
   purchase or unsubscribe.

## Decisions (2026-10-16, user: "build what is best, no shortcomings"; WhatsApp = what established platforms use)

- **WhatsApp:** Meta WhatsApp Business Cloud API, each store connects its own number
  (phone number id + WABA id + token, encrypted; webhook for delivery status); business-initiated
  messages use Meta-approved templates mapped per notification type.
- **Customer accounts:** platform-hosted pages at `/account` (login by code or password, orders,
  order status + tracking + invoices, buy again, returns, addresses, profile, wishlist), styled
  like checkout with the store's brand — the "new customer accounts" model of established platforms, works with any
  theme. Order status page by token at `/orders/{token}`.
- Default ON/OFF and plan gating as proposed above; gift cards need the `gift_cards` plan feature.

## Combined build: specs 39 (defaults) + 26 (analytics) + 27 (marketing)

Packages:
- `internal/features` — capability registry, `store_features`, admin toggles + per-feature config,
  renderer `features` global, sections/blocks/settings groups tagged `"capability"` are skipped
  when off, editor hides them, `?feature=` deep link.
- `internal/account` — hosted customer account + order status + order lookup.
- `internal/engage` — wishlist, reviews (+ review requests), back-in-stock, COD confirmation,
  return requests, gift messages.
- `internal/giftcards` — spec 16 §4 (issue on purchase, redeem at checkout, ledger, admin).
- `internal/notify` — + WhatsApp channel (Meta Cloud API).
- `internal/analytics` — collector `/.sooquna/e` + <3KB script, sessions/visitors cookies,
  bot filtering, UTM; partitioned `analytics_events`; facts from order events; daily rollups
  (River); query layer; dashboard, report library, CSV export, scheduled email; live view
  (Redis + SSE); web vitals; customer-events bus + GA4 / Google Ads / Meta (pixel + CAPI) /
  TikTok / Snapchat integrations with event_id dedupe; consent.
- `internal/marketing` — abandoned checkout recovery (3 steps, discount, attribution, admin list,
  manual send/copy link), automations (flows: welcome, thank-you + review request, win-back,
  back-in-stock, abandoned), email campaigns (block builder, segments + consent, schedule,
  throttled send, one-click unsubscribe, results), product feeds (Google/Meta/TikTok/Snapchat),
  SEO tools (bulk SEO editor, alt-text audit, broken links), UTM link builder + marketing
  activity report, newsletter popup.

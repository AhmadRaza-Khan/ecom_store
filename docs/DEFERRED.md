# Deferred work

Things we decided not to build yet, kept in one list so they're picked up when a partner, provider or
module makes them possible. Every module adds its skipped items here; the module's own notes
(`docs/MODULE-<n>-NOTES.md`) have the reasoning.

Each item says what it waits for, and where the code is ready for it (the "seam").

## V1 specs: what's built and what's left (checked 2026-12-04)

The V1 specs (`sooquna-specs/01`–`39`) checked one by one against the code. Decisions taken since (redesign.md,
the V2 specs, owner requests) change some details, but the core is the same. Every V1 module is built; the
table says where something from its spec is still missing. The gaps follow, by area.

| Spec | Status | Left (details below) |
|---|---|---|
| 01 Auth, identity, OAuth | Built | — |
| 02 Multitenancy | Built | — |
| 03 Authorization, audit | Built, gaps | audit retention by plan |
| 04 Marketing site | Built | — |
| 05 Partners, orgs, chooser | Built, gaps | collaborator request code, dev-store inactivity archive |
| 06 Store creation | Built, gaps | live handle check, starter theme pick, logo in the wizard |
| 07 Admin shell | Built, gaps | shortcuts, switch store in Cmd+K, bulk editor grid, Brand settings, live visitors |
| 08 Products, collections, metafields | Built, gaps | "Migrate your store" importers |
| 09 Inventory, locations | Built, gaps | order routing rules |
| 10 Customers, segments, accounts | Built | — |
| 11 Cart, checkout | Built, gaps | express checkout buttons, address map pin |
| 12 Payments | Built, gaps | capture modes, disputes, risk, COD phone OTP, refund approval, Apple Pay domains |
| 13 Orders, fulfilment, returns | Built, gaps | comment mentions/attachments, draft stock hold |
| 14 Shipping, delivery | Built, gaps | Snoonu, SMSA, Quiqup/Careem, COD settlements, Aramex pickups |
| 15 Taxes, invoicing | Built, gaps | ZATCA and UAE e-invoicing adapters |
| 16 Discounts, gift cards | Built, gaps | tiered and volume discounts |
| 17 Storefront rendering | Built | — |
| 18 Theme architecture | Built | — |
| 19 Code editor | Built | — |
| 20 Visual editor | Built, gaps | dynamic sources (connect a setting to a metafield) |
| 21 Online store content | Built | — |
| 22 Domains, SSL | Built, gaps | buying domains in the admin (phase 2 in the spec) |
| 23 Notifications | Built, gaps | merchant-editable notification templates |
| 24 Files, media | Built, gaps | malware scan for customer downloads |
| 25 Search | Built | — |
| 26 Analytics | Built | — |
| 27 Marketing | Built, gaps | email overage billing |
| 28 Markets, localization | Built | — |
| 29 Platform billing | Built | — |
| 30 Admin API, webhooks | Built, gaps | generated SDKs |
| 31 Super admin (ops) | Built | screens for some ops API routes, see 43 below |
| 32 Seed data | Built | — |
| 33 Docs site | Built | — |
| 34 Security | Built, gaps | external pentest (owner, docs/PRE-LAUNCH.md) |
| 35 Infrastructure | Built, gaps | infrastructure as code |
| 36 Observability | Built, gaps | synthetic checkout monitor |
| 37 Testing | Built | — |
| 38 Phase 2 roadmap | Moved to the V2 specs (`specs-v2/`) | — |
| 39 Store features (defaults) | Built (now apps, specs-v2/43) | — |

### Left from V1

**Payments and checkout (11, 12)**
- **Capture modes**: capture at checkout only. Manual capture and capture at fulfilment, with the authorization window
  and reminders before it expires, wait on gateways that authorize separately (also "capture payment" in workflows, 55).
- **Disputes and chargebacks**: no dispute records, evidence upload or due dates. Waits on gateway dispute webhooks.
- **Risk score and rules**: no per-order risk score (AVS/CVV/3DS, IP vs shipping country, velocity, disposable email,
  VPN) and no auto-cancel or hold rules (also "hold if risk is high" in workflows, 55).
- **Refunds above a threshold need an owner or admin** (a setting): not built; `orders.refund` is enough.
- **COD phone OTP**: fee, minimum, maximum, a tag blocklist, a limit of open COD orders per phone and countries are
  built. Missing: a one-time code to the buyer's phone for COD orders above an amount. It waits on an SMS provider or
  an approved WhatsApp authentication template (the WhatsApp COD confirmation after ordering covers much of it). The
  seam is `codAllowed` in `internal/payments/flow.go`.
- **Apple Pay domain verification files** per merchant domain (`/.well-known/apple-developer-merchantid-domain-association`).
  Buyers use Apple Pay on the providers' own pages today.
- **Express checkout buttons** (Apple Pay, Google Pay) at the top of checkout.
- **Map pin on the checkout address** (drop a pin, reverse geocode, keep lat/lng for couriers).
- **Nightly sandbox tests of each gateway in CI** (each adapter has fixture tests today).

**Orders and fulfilment (13, 9)**
- **@mentions and file attachments in order comments.**
- **Draft orders holding stock** until a date.
- **Order routing rules**: orders go to the first location that fulfils online orders. Closest location, fewest split
  shipments and location ranking aren't offered (checkout functions can constrain locations, 43).

**Shipping (14)**
- **Snoonu** (the spec's first courier), **SMSA** and **Quiqup / Careem Box** adapters. Each waits on that courier's API
  access. Aramex, DHL Express and NBOX are built.
- **COD settlements from couriers** (`CODSettlements`) and **Aramex pickup scheduling** from the fulfil screen.
- **Driver map with ETA** on the tracking page (phase 2 in the spec).

**Taxes (15)**
- **ZATCA (Saudi FATOORA phase 2)** and **UAE Peppol** adapters for the `EInvoiceProvider` interface. ZATCA is needed
  before selling in Saudi Arabia; UAE when it's mandated.

**Discounts (16)**
- **Tiered and volume discounts** (spend 300 get 10%, 500 get 15%; quantity breaks). "Phase 1.5" in the spec.

**Notifications and marketing (23, 27)**
- **Merchant-editable notification templates**: Liquid subject and body, preview with sample data or a real order,
  send test email, reset to default, version history. Today merchants switch notifications on or off only. Also
  unblocks "AI notification text" (54) below.
- **Overage billing for marketing emails**: the monthly quota exists; sending past it isn't billed.

**Files (24)**
- **Malware scan (ClamAV)** for files customers download: digital product files (`product_files`, built 2026-12-04)
  are served as uploaded. The seam is the `digital` upload purpose in `internal/media/types.go` (scan before
  `status = 'ready'`).

**Admin, store setup and partners (3, 5, 6, 7)**
- **Audit log retention by plan** (90 days Basic, 1 year Grow, 3 years Advanced): every store keeps 3 years.
  `plans.limits.audit_retention_days` is ready.
- **Store wizard**: a live handle suggestion and availability check, a starter theme picker and a logo upload.
- **Admin shell**: keyboard shortcuts (`g o`, `g p`, `/`, `?`), "switch store" in Cmd+K, a spreadsheet-style bulk
  editor for products, variants and inventory, a Brand settings page (logo, colours, social links shared by themes
  and emails), and a live visitor count on Home.
- **Collaborator requests**: the optional "require a request code" setting on stores.
- **Development stores**: archive after 180 days without an admin login, with warning emails at 150 and 170 days.

**Catalog (8)**
- **"Migrate your store" importers**: Shopify (through its API), WooCommerce and Salla. Shopify CSV import is built.
  Later phase in the spec.

**Online store (20, 22)**
- **Dynamic sources** in the visual editor: connect a setting to a metafield of the current product.
- **Buying domains in the admin** through a registrar (phase 2 in the spec).

**Platform (30, 35, 36)**
- **Generated SDKs** (TypeScript, Python, PHP) from the OpenAPI document. "Phase 1.5" in the spec.
- **Infrastructure as code** (Terraform for Cloudflare and the cloud, Ansible for the servers). Deployment uses the
  scripts in `deploy/` today.
- **Synthetic checkout monitor** that alerts within 20 minutes of a broken checkout.

## Waiting on a partner or provider

### Marketplaces (62)

- **noon connector.** It waits for noon to onboard Sooquna as an integration partner (FBPI and the
  commercial APIs; contact automation@noon.com). The seam is the `Connector` interface: replace the `Noon`
  stub in `internal/marketplaces/connector.go`. The admin already shows noon as "needs a partnership". Owner
  item in `PRE-LAUNCH.md`.
- **Daraz connector.** The spec says "later". It needs the same partner access and the same seam.
- **Sooquna's public Amazon SP-API app ("Authorize on Amazon").** It waits for Amazon developer
  registration and its data protection review. The code is built: set `AMAZON_SPAPI_APP_ID`,
  `AMAZON_LWA_CLIENT_ID` and `AMAZON_LWA_CLIENT_SECRET`. Until then merchants self-authorize.
- **Amazon push notifications (SQS)** instead of polling orders every 3 minutes. It waits for an AWS
  account and queue per region. The seam is `marketplaces.Import`.
- **FBA inventory read-only sync** (show Amazon-warehouse stock). This needs the FBA Inventory API role,
  added to the Amazon adapter.
- **Cancel and refund from Sooquna to Amazon.** There's no MFN operation for them in the APIs we use;
  revisit if Amazon adds one or the Feeds API is adopted. For now they're done in Seller Central.
- **Bundle shipment confirmation**, when a bundle's component lines are fulfilled separately. It needs a
  parent-line mapping in `confirmShipments`.
- **Live check against Amazon's sandbox and production.** It waits for a real seller account. Owner item in
  `PRE-LAUNCH.md`.

### Social channels (63)

- **TikTok catalog API sync.** Waits for an approved TikTok for Business developer app (Business API
  catalog scopes). The seam is to add a `CatalogConnector` in `internal/marketplaces/catalog.go` and drop
  TikTok from `feedOnly`. Until then the scheduled feed (27) is used.
- **TikTok Shop order import** (like 62). TikTok Shop isn't available in the Gulf yet, and it needs a TikTok
  Shop partner app. The seam is the marketplace `Connector`.
- **Snapchat catalog API sync.** Waits for an approved Snap Marketing API app. Same seam as TikTok; feed
  until then.
- **"Login with Facebook" for catalogs** (Meta Business Login). Waits for Sooquna's Meta app review
  (`catalog_management`, `business_management`). Until then merchants paste a system user token.
- **"Sign in with Google" for Merchant Center.** Waits for Sooquna's verified Google OAuth app (scope
  `content`). Until then merchants add a service account.
- **Google Ads conversion linking.** Needs the Google Ads API (a developer token).
- **Per-market catalogs (28):** several languages and countries per channel (more data sources; Meta country
  and language overrides). Today there's one per connection.
- **Per-channel prices.** Only title and description overrides exist, because the channels require the
  landing page price to match.
- **Bulk fix links** from the issues list (for example, "add GTINs to these 30 variants" in one editor).
  Today each issue links to its own product or variant.

### Multi-store organizations (65)

- **Organization SSO** (SAML via crewjam/saml or OIDC, with JIT provisioning, plus `org_sso_configs`). It
  waits for an enterprise customer and their IdP to test against. The seam is sign-in in `internal/identity`
  (a domain lookup before password). Enforced MFA for the org is already built.

### Point of sale (39)

- **Card terminal integrations** (SoftPOS / Tap to Phone, paired terminals from local acquirers). Waits for an
  acquirer partnership. The seam is a `terminal` payment adapter; today the till records card payments taken on the
  merchant's own terminal, with the approval code (`card_present`).
- **Direct ESC/POS printing** over Bluetooth or LAN, and the cash drawer kick. Needs a native printer module in the POS
  app (a config plugin). Today receipts print through the system print dialog (AirPrint, Android print services).

### Payments

- **Charging a saved card again without the buyer** (`payments.PostPurchaseCharger`). It waits for a gateway
  with merchant-initiated charges (Tap's saved cards, Checkout.com, etc.). The seam is to implement
  `ChargeAgain` on the adapter. Post-purchase offers (61) and pre-order balances (52) then charge directly
  instead of sending the buyer to confirm.
- **SkipCash saved cards** need the merchant's SkipCash account to be on recurring payments (tokenization).
  SkipCash turns this on per account. The merchant sets Account type in Settings › Payments.
- **Automatic gateway refunds** (60, and everywhere else). Card and pay-later refunds are recorded, and
  staff issue them in the provider's portal. When providers' refund APIs are wired, only the refund alert
  (`tellStaff`, `order_customer_refund`) changes.
- **Holding a card authorization for weeks** (52's "pay later, authorize only"). None of our gateways
  supports long authorizations, so it's "nothing now, all later" instead.

### Theme CLI (47)

- [ ] **Package managers for the CLI (47)**: Homebrew tap, Scoop bucket and an npm wrapper (`npx sooquna`) need
      a public GitHub organisation/repository for the tap and bucket and an npm account for the `sooquna` package.
      The seam is `make cli` (archives + `SHA256SUMS` in `dist/cli`); each wrapper only downloads from
      `sooquna.com/cli/<version>/`.
- [ ] **Signed macOS and Windows binaries (47)**: Apple Developer ID notarization and a Windows code-signing
      certificate. Until then macOS asks to allow the binary once (or use the install script, which isn't quarantined).

### Theme store (47)

- [ ] **Automated Lighthouse and axe runs (47)**: the reviewer runs them on the demo stores and records the scores
      in the decision. The seam is `themestore.Decision` (`lighthouse_mobile`, `axe_serious`); a headless-Chrome
      runner (like the model service) can fill them before review.
- [ ] **Emails for theme store events (47)**: version approved/rejected to the partner, new version available to
      stores that have the theme, purchase receipt beyond the invoice. Today the dashboard, the Themes page badge and
      the invoice show them. The seam is `themestore.Decide` and the `purchased` hook (notify templates).
- [ ] **Automatic purchase refunds (47 → 29)**: SkipCash has no refund API; ops pays back in the portal and marks the
      refund paid. The seam is `billing.RefundPurchase` / `MarkRefundPaid`.
- [ ] **A themes.sooquna.com subdomain (47)**: the theme store is a section of /themes on the marketing site with no
      page per theme (themes are opened in the admin). The seam is the public `/public/v1/theme-store/listings/{handle}`.
- [ ] **License on a development store's transfer (47)**: a development store that installed a paid theme free and
      is transferred to a client must buy a license before publishing it; the transfer flow doesn't prompt for it yet.
      The seam is `licenseCheck` (`StoreContext.Development`).
- [ ] **Theme screenshots for partner listings (47)**: listing cards use the generic theme art; the partner uploads
      no screenshots yet. The seam is `ThemeArt` and listing media in `theme_store_listings`.

## Waiting on another module

- **Ops console fake-review tooling (31)**: a platform-wide abuse console for reviews (48).
- **Consolidated org billing (65 → 29)**: one invoice per period with a line per store. Today each store is
  billed on its own. The seam is `billing` invoices keyed by org.
- **Org-scoped API token (65 → 30, Plus plan)** for ERPs spanning stores. The seam is an `oauth` token
  whose principal carries the org, resolved per store like the org admin's `inStore`.
- **POS reports in Analytics (39 → 26)**: sales by POS location, staff and shift as Analytics reports. Today the
  admin's shift list and Z-reports. The seam is `orders.pos_location_id` / `staff_member_id` into `fact_orders`.
- **Invoice series per POS location (39 → 15)**: one series per store today (`invoices` numbering).
- **Discount codes at the till, and the `pos` channel in discount eligibility (39 → 16)**. Staff apply discounts
  directly today.
- **Loyalty at the till (39 → 50)**: earning works for POS orders; redeeming waits for discount codes at the till. Staff
  redeem on the customer page meanwhile. The seam is `loyalty.RedeemFor` and the POS cart pricing.
- **Loyalty messages on WhatsApp (50 → 58)**: points available, tier, expiry, referral and birthday messages are email
  only. The seam is `loyalty.email` (notify's `Phone`).
- **Merchant app monorepo (44 → 39)**: the shared `apps/merchant` + `apps/pos` layout with `packages/api-client`,
  `auth`, `i18n`, `ui`, `scanner` and `upload`, plus a generated API client. It waits for POS (39). The seams are the
  app's `src/lib/*` modules and `components/Scanner.tsx`, which map one to one onto those packages.
- **Marketing automations onto the workflow engine (27 → 55)**: the recipes become workflow templates and sends
  keep their attribution. Today the two engines run side by side. The seam is `flows.Templates` plus an
  `email_marketing` action that records sends like `marketing` does.
- **Workflow actions waiting on other modules (55)**: *capture payment* (a gateway with separate authorization and
  capture), *hold if risk is high* (a risk score), a *dispute opened* trigger (disputes), and WhatsApp to staff or a
  customer WhatsApp template (58). The seam is `flows.Actions` / `flows.Triggers` and `act()`.
- **Ops console org view (65 → 31)**: an organization's stores, members and sync state for support.
- **Org notifications (65 → 23)**, such as a digest of product sync conflicts.

- **GitLab and Bitbucket sync (47)**: only GitHub is connected. The seam is `themegit`'s use of `github.App`
  (Head, Files, Blob, Archive, Commit, MoveBranch, CreateBranch, PullRequest): another host implements the same calls.
- **Very large repositories (47)**: a repository whose tree GitHub truncates can't be connected. Reading the theme's
  folder tree by tree (non-recursive) would lift that; the seam is `github.App.Files`.
- **Unpaid apps bills (43)**: an apps bill more than 30 days overdue only blocks approving new app charges. No
  reminders beyond the issue email, no dunning, and apps aren't paused. The seam is `billing.OverdueAppsBills` and the
  dunning job of platform invoices.
- **App charge webhooks (43)**: apps read a charge's state from `GET /app/charges/{id}` after the return URL; there is
  no `app_subscriptions/update` webhook when a charge is approved, cancelled or ended by an uninstall. The seam is
  `SetChargeDecision` and `endCharges` in `internal/apps/charges.go`, sending through the app webhook dispatcher.
- **Developer emails on review decisions (43)**: a submission's decision shows in the partner dashboard only. The seam
  is `DecideSubmission` in `internal/apps/opsstore.go` and the platform notifier.
- **Yearly app plans (43)**: a yearly plan is billed monthly as 1/365 of its price a day, not up front for the year.
  The seam is `appBillLine` in `internal/apps/charges.go`.
- **Billing API in the generated reference (43)**: `/app/charges` routes are apps-only, so they aren't in
  `api/public-admin-2026-10.json` (its examples run with a store's own token, which can't charge). They are documented
  by hand at /docs/apps/billing. The seam is `appRouteTags` in `internal/apps/openapi.go` and an example runner with a
  partner app's token.
- **Ops console screens for the App Store (43 → 31)**: the review queue, listings, badge, revenue share, review
  moderation and the kill switch are ops API routes (`/app-store/…`) with no screens of their own, like the theme
  store's.
- **Admin UI extensions (43 §2 `admin_ui/<name>/`)**: admin action and block extensions in a sandboxed iframe are
  not built; apps add admin pages through manifest links (pass 2). The seam: a new bundle kind next to
  `checkoutFileRe` in `internal/apps/checkoutui.go` and a host in the admin like `apps.js`.
- **Checkout extension extras (43 §5)**: no buyer contact details in the snapshot (an app reads them through the Admin
  API), no metafields, no discount code or delivery-option actions, no per-extension translation files, and the
  mobile order summary (collapsed) hides the summary target until opened. The seams: `extensionData` and `act()` in
  `static/apps.js` with the `UpdateCheckout` field it sends.
- **App privacy webhooks (43 → privacy requests)**: apps can subscribe to `customers/redact` (sent when a customer's
  data is erased) and `shop/redact` is sent to the manifest's URL 48 hours after an uninstall. Still to do: (1)
  `customers/data_request` never fires — it listens for `privacy_request.created`, which is only an audit action; the
  outbox event is `customer.data_requested` (customer requests only; staff-created requests emit none). (2) The
  manifest's `[webhooks.privacy]` `customers_redact_url` and data-request URL aren't called; only subscriptions are.
  The seams: the topic table in `internal/apps/webhooks.go`, `newPrivacyRequest` in `internal/customers/privacy.go`,
  and `queueShopRedact`.

## Later phases in the specs (phase 2b)

- Reviews (48): **Q&A**.
- Customer self-service (60): **adding items** to an order.

## Product follow-ups

- **App locales (43)**: a version may ship `extensions/theme/locales/*.json`, but `| t` in app blocks and embeds looks
  up the theme's strings. The seam is the app layer in `render.withApps`: merge the app's locales under its handle.
- **Liquid answers from the app proxy (43)**: a `Content-Type: application/liquid` answer is served as it is, sandboxed;
  rendering it inside the theme's layout waits for a proxy rendering mode in `render`. The seam is `apps.httpProxy`.
- **Approving an app update without a new OAuth round trip (43)**: today **Review update** reruns the install consent
  (the app gets a new code). A store-side "approve" that only widens the scopes is the seam in `apps.Authorize`.
- **Function scaffolds in the CLI (43)**: `sooquna app init` makes theme extensions only. A
  `sooquna app generate function --target …` with Rust and JavaScript (Javy) templates waits on publishing those
  toolchains' starter repos. Functions are written by hand today ([Functions](/docs/apps/functions)).
- **Instruction counting for functions (43)**: the spec's 11M-instruction fuel limit is a wall-clock deadline (50 ms,
  target 5 ms) instead: wazero has no fuel metering. The seam is `functions.Runtime.Run` (a listener could count).
- **Validation in the cart page (43)**: `cart.validation` errors show at checkout and stop payment; the cart page
  doesn't show them yet. The seam is `checkout.Service.validate` with the cart's lines.
- **Function inputs not offered yet (43)**: cart attributes, selling plans, market and B2B company, and localized
  metafield values. The seam is `functions.InputSchema` and `checkout.Service.snapshot`.
- **Running functions in parallel (43)**: a target's functions run one after another (25 at most). A pool of module
  instances would run them at once if stores install many. The seam is `functions.Runtime.RunAll`.

- **Search ranking by rating** (48 → 25). Products keep `rating` and `rating_count` for when sort options
  are extended.
- **Photos in review imports** (48). Links in a CSV aren't fetched (hotlinking, unchecked).
- **A bundle component option picker** (51). The `bundle_components.option_mapping` column is ready.
- **The family's option in `product.options_with_values` (64)**: values with a `product_url`, as an opt-in for custom
  themes. First-party themes use `product.combined_listing`; the seam is `render.loader.combinedObj`.
- **Swatch images in the admin family editor (64)**: the API takes `swatch_asset_id`; the card sets colours only.
- **More GraphQL resources (56)**: the Admin GraphQL schema covers products, variants, inventory, collections,
  customers, orders (with lines), locations, metafields, webhooks and bulk operations. Draft orders, fulfillments,
  refunds, returns, discounts, gift cards, themes and the rest stay REST-only for now; add a loader next to
  `internal/gql/admin/loaders.go` and a type to `api/graphql/admin-2026-10.graphql`.
- **Paging nested connections in bulk queries (56)**: a bulk query pages through its top-level connection; nested
  connections return their first page (up to their `first`, 250 at most).
- **A persisted-query allowlist for the Storefront API (56)**: persisted queries are registered on first use; an
  allowlist mode (only known hashes) is the seam in `gql.PersistedCache`.
- **EventBridge partner event sources (67)**: `aws.partner/sooquna.com/...` sources need AWS Partner registration.
  Today merchants give their own bus and a role (the spec's alternative). The seam is `apps.destinations.putEvent`.
- **Azure Service Bus / Event Grid and Kafka (67)**: later in the spec. Add a case to `destinationType` and a
  sender next to `putEvent` / `publish`.
- **Batched publishing (67)**: each delivery is its own PutEvents / publish call (one job per webhook, like HTTPS).
  Batching per bus or topic would raise the ceiling past the webhook workers' rate.
- **Reprocessing a 3D model (68)**: a model uploaded while the model service was off keeps no optimized copy, poster
  or USDZ. A "Prepare again" action can queue `media.ProcessArgs` for it once more; today the merchant uploads it again.
- **3D models in the visual editor's media picker and metafields (68)**: models are product media only. The Files
  library lists them; `file_reference` metafields of kind model are a small step from `render.modelObj`.
- **HLS for long product videos (68)**: video files play as uploaded (progressive MP4). Transcoding to HLS is the
  existing phase 2 item in specs 24.
- **KTX2 textures from the model service (68)**: textures are WebP; KTX2 (Basis) would need the `toktx` binary in
  the image. The storefront already decodes KTX2 in uploaded models.
- **Several items per post-purchase offer** (61). `items` is stored as a list, with one entry today.
- **More org templates (65)**: shipping, tax and notification templates. Today it's policies only;
  `org_settings_templates.kind` is ready for more kinds.
- **Syncing collections, metafields and translations (65)**. Product sync covers product fields, photos and
  variants. The seam is `orgs.syncLink` and the field ownership map.
- **Merchant app (44)**: saved order views, editing an order's items and handling returns from the phone. Today these
  are web admin only, and the app links to the full admin.
- **Cross-store inventory and customer reports (65)**. Customers stay per store for privacy.
- **AI notification text (54)**: drafts for notification emails wait for merchant-editable notification templates (23).
  The seam is a `notification_text` entry in `ai.Features`.
- **AI image generation and upscaling (54)**: generated backgrounds and AI upscaling need an image model provider. Today
  background removal (self-hosted rembg), solid and gradient backgrounds, and a plain 2× enlarge. The seams are
  `ai.ImageProvider` and `editImage`.
- **Streaming assistant answers (54)**: answers arrive whole. The seam is the builder's job stream (`useJobStream`).
- **Assistant help search by meaning (54)**: word overlap over the embedded articles today (`searchHelp`).
- **Loyalty: other currencies (50)**: orders in a currency other than the store's don't earn points yet. The seam is
  `loyalty.earnOrder` (needs the order's store-currency value).
- **Loyalty: card and device fraud signals (50)**: referral checks use email, phone and address. The seam is
  `referralOrdered`.
- **Workflow run queue per store (55)**: a concurrency limit per store, so one busy store can't delay others'
  runs. Today run jobs share the default queue (3 attempts). The seam is `flows.RunArgs.InsertOpts`.
- **"Run workflow" on the order list (55)**: the list has no row selection yet; it's on the order page. The dialog
  is `components/RunWorkflow.tsx`.
- **A canvas view of a workflow (55)**: the editor is a step tree. A canvas (React Flow) can draw the same
  definition.
- **A staged search index swapped at a launch event's start** (57). Today search follows within seconds
  through the outbox.

- **QNB extras (12)**: QNB payments are confirmed by reading the gateway order on return and by the reconcile job;
  Mastercard Gateway webhook notifications (`X-Notification-Secret`) aren't used, and refunds are made in QNB's Merchant
  Administration like the other card providers (no refund API call). Saved cards (MPGS tokenization) aren't offered
  for QNB. The seams: a `webhooker` and `CardRepayer` on `QNB` in `internal/payments/qnb.go`.

# Module 43: app platform and App Store

Built ahead of the rest of Wave 4, at the owner's request (2026-12-05). Spec 43 only depends on V1 modules, so
nothing in 46, 41, 42, 53, 66 or 40 had to come first.

## Pass 1: Sooquna's own apps (done)

The owner asked for an **Apps** section in place of the old all-in-one Features page:

- The optional store features, the card and pay-later payment providers, and the couriers are now **apps**. All are
  made by Sooquna and are free.
- Merchants install them from the **App Store**.
- **Installed apps** lists only what the store has.
- The basics every store needs stay built in.

### What is an app and what is built in

- **Built-in features**, which stay under Storefront › Features: `product_search`, `variants_display`,
  `stock_status`, `discounts_storefront`, `order_notifications`, `order_tracking`. They're marked `BuiltIn` in
  `internal/features/registry.go`. They can be switched off but never uninstalled, and they're not listed in the
  App Store.
- **Built-in payments**, which stay under Settings › Payments: COD, bank transfer and manual payments.
- **Feature apps:** every other capability in the features registry.
- **Payment apps:** SkipCash, Sadad, MyFatoorah, Tap, PayLater, Tabby and Tamara.
- **Courier apps:** nbox, Aramex and DHL Express.
- **Not apps:** shipping zones and rates, local delivery and pickup. They're core shipping settings.

### Install state

- `store_apps` (`store_id`, `key`, `installed`) is read and written through `internal/storeapps`.
- A row exists once a store installs or uninstalls an app.
- Without a row, a feature app counts as installed if it is on by default. In other words, the default-on features
  come **pre-installed** on new stores: COD confirmation, abandoned cart, badges, announcement bar and the others.
  New stores therefore behave exactly as before.
- Payment and courier apps are never pre-installed.

The migration (`202612050098_store_apps.sql`) keeps existing stores unchanged. It marks as installed:

- every feature a store has switched on
- every payment provider or courier it has set up or switched on

### Decisions taken to avoid breakage

- **Turning on or setting up an app installs it.** That covers switching a feature on (`PUT /features/{key}`),
  saving a provider's credentials and connecting a courier. API clients, the AI assistant's proposals, existing
  tests and existing integrations need no install step.
- **Uninstalling switches the app off and keeps its data and options.** Reinstalling restores reviews, wishlists,
  settings and so on. Deleting a merchant's data on an uninstall click would be the real breakage.
- **An uninstalled payment provider keeps its encrypted credentials.** Refunds and payment checks for orders it
  already took keep working, as they did when a provider was simply switched off.
- **An uninstalled courier keeps its account.** Booked shipments keep tracking and can still be cancelled.
- **"Enabled" for features now also requires installed.** Themes, checkout, jobs and the storefront still ask the
  same question (`features.Set.On`), so none of their code changed.
- **Install and uninstall routes are split by kind** so each declares the permission of what it changes:
  - `POST /app-store/features/{key}/install|uninstall` needs settings.general.
  - `.../payments/...` needs settings.payments, which carries the router's step-up (recent second factor), the same
    as editing payment settings.
  - `.../couriers/...` needs settings.shipping.
  - `GET /app-store/apps` is open to every member, because the sidebar needs it.
- **The `astore.*` admin keys.** `apps.*` already belongs to Settings › Apps and API (custom apps, tokens and
  webhooks, V1 module 30). That page stays where it is, and Installed apps links to it as "Develop apps".
- **Links to app pages only show while the app is installed.** In the sidebar and the ⌘K palette (`app` on a nav
  link) this covers Reviews, Inbox (WhatsApp inbox), Gift cards, WhatsApp broadcasts and Post-purchase offers.
  The pages still open from a direct link and show a "not installed" banner linking to the App Store.
- **Recovered carts and Returns stay visible.** Staff use them without the buyer-facing apps.
- **Settings › Payments and Settings › Shipping › Couriers list only installed providers and couriers.** They also
  list one that is switched on but not installed, so it can still be turned off. Each page has an "Add a payment
  provider" or "Add a courier" button that opens the App Store category.
- **The old options links moved.** Links that opened a feature's options on the old page
  (`/storefront/features?options=abandoned_cart`) now go to `/apps?options=…`.

### Where things are

- **Backend:**
  - `internal/storeapps`: install state.
  - `internal/appstore`: the App Store list, install and uninstall, and routes.
  - `features.Install`/`Uninstall`, `payments.SetInstalled`, `couriers.SetInstalled`.
- **Admin:**
  - `src/lib/appstore.ts`
  - `src/routes/apps/Apps.tsx` (Installed apps, App Store, app page)
  - `src/locales/appstore.{en,ar}.ts`
  - The Features page now lists built-in features only.
- **Help:** `help/online-store/apps.mdx` (en and ar). `help/online-store/features.mdx` was updated.
- **Test:** `internal/adminapi/app_store_test.go`.

## Pass 2: apps from developers (done)

Partner organizations (V1 30) already had OAuth apps. Pass 2 gives them versions, extensions and the CLI.

### Versions

- A version is a zip: `sooquna.app.toml` plus `extensions/theme/{blocks,embeds,assets,locales}/…`
  (`internal/apps/bundle.go`). It's stored immutably in `app_versions`, `app_version_files` and `app_extensions`
  (platform tables, revoked from the app roles).
- The automated checks run on upload: files, manifest, scopes, webhooks, app proxy, admin links, theme extension,
  performance budget and secrets. A failure refuses the version, with `checks.<key>` field errors. Versions are
  semver and must be newer than every earlier one.
- **Release** makes a version current and copies its name, URL, redirect URLs, scopes and API version onto
  `partner_apps`. The `apps.upgrade` job then moves each store: if the store's approved scopes cover the new ones
  (`write_x` covers `read_x`), it moves at once (`apps.app_version_id`, manifest webhooks synced). Otherwise
  `apps.pending_version_id` is set and the merchant sees **Update waiting**.
- Approving an update reruns the install consent (`Authorize`). Install always puts the store on the current version.
- `partner_apps.handle` names the app in themes (`@app/<handle>/<block>`). It was backfilled for existing apps and
  can't change. `distribution` is `unlisted` (the link) or `custom` (one store, `custom_store_id`); `public` is
  refused until pass 5.

### Webhooks from the manifest

- `webhook_subscriptions.source = 'manifest'` marks them. `syncManifestWebhooks` makes them match the version the
  store runs; subscriptions the app made through the API (`source = 'api'`) are never touched.
- `shop/redact` is a new topic with no events. On uninstall, if the version names `privacy.shop_redact_url`, a
  subscription and a delivery scheduled 48 hours later are created. The delivery is dropped if the store has installed
  the app again by then.

### Storefront: app blocks, embeds, assets

- The renderer asks `render.AppSource` (the apps service) for the store's **app layer**
  (`themepkg.AppLayer`): app block files at `blocks/@app/<app>/<block>.liquid`, embed files at
  `embeds/@app/<app>/<embed>.liquid`, the embeds switched on, and each app's asset base.
- The theme and the layer are merged into a separate compiled theme, cached by theme version and layer key, with
  its own template caches (an app's files change between versions). A theme's own file always wins.
- App blocks render through `content_for 'blocks'` like theme blocks. While rendering an app's file, `asset_url`
  points at `/cdn/apps/<version>/assets/…` (immutable cache headers).
- Embeds render with their settings: head embeds at the end of `content_for_header`, body embeds before `</body>`.
  Without a `store_app_embeds` row, an embed follows its `default_on`.
- An app block whose app isn't installed renders nothing; in the editor's preview it shows a placeholder.
- `themepkg` validation accepts `@app/…` types in sections whose schema lists `{"type": "@app"}`, and skips their
  settings when the app isn't installed, so a theme with app blocks still saves after an uninstall.
- All four themes accept `@app` in the product page's main section and have a new **Apps** section.
- The editor state includes the installed apps' block schemas; the block picker lists them for `@app` containers.
- Installs, uninstalls, version moves and embed changes bump the store's page-cache epoch.

### Admin: pages, embeds, updates

- `GET /installed-apps` (every member: the sidebar needs it) lists partner apps with their version, admin links,
  blocks, embeds and a waiting update.
- `PUT /installed-apps/{id}/embeds/{handle}` needs `online_store.themes.customize` (it changes every page).
  Settings are checked against the embed's schema.
- `POST /installed-apps/{id}/session-token`: a one-minute HS256 JWT signed with the client secret
  (`iss`, `dest`, `aud` = client ID, `sub` = staff member, `store_id`, `store`, `exp`, `nbf`, `iat`, `jti`). It's
  hand-rolled (a few lines) rather than a new dependency.
- Embedded pages: `/store/{handle}/apps/x/{appId}?path=…` frames the app with `shop`, `store_id`, `embedded` and
  `id_token`. App Bridge (`web/admin/public/app-bridge.js`) speaks `postMessage`: session tokens, navigation (the
  app's path or an admin page), toasts and resize. The admin answers only the app's origin and frame. The admin CSP
  already allowed `frame-src https:`.
- Embedded apps appear in the sidebar under Apps. Installed apps has an **Apps from developers** card: open, admin
  links, embeds, blocks, review update and uninstall.

### App proxy

- `/apps/{subpath}/…` on the storefront goes to the version's `app_proxy.url` with `shop`, `store_id`,
  `path_prefix`, `timestamp`, `logged_in_customer_id` and `signature`. The signature is hex HMAC-SHA256 of the
  sorted `k=v` pairs, Shopify's scheme, so existing app code ports over. The platform sets those parameters and drops
  any the buyer sent.
- Requests go out through netsafe: public addresses only, no redirects followed, a 10s timeout, 5 MB each way and
  600 requests a minute per store.
- Cookies never pass in either direction. The answer runs under `Content-Security-Policy: sandbox`, so an app page
  can't act as the store on its own domain (storage, cart, checkout). This is stricter than Shopify; app blocks are
  the way to touch the cart.

### Partner dashboard and CLI

- Connected apps has a handle, a "who can install it" setting and a **Versions** panel: upload, checks, extensions,
  release, and the number of stores running each version or waiting to approve it.
- `sooquna app init|deploy [--release]|versions|release`. Deploy zips the manifest and `extensions/`, finds the app
  by the manifest's handle in the partner organization (`--org`/`SOOQUNA_ORG` when there are several), and uploads.
  The server runs the checks, which keeps the CLI binary free of the platform packages.

### Where things are

- **Backend:**
  - `internal/apps/{bundle,versions,themeapps,installed,proxy}.go`
  - `internal/render/apps.go`
  - `internal/theme/themepkg/applayer.go`
  - `internal/cli/app.go`
- **Migration:** `202612050099_app_versions.sql`
- **Admin:**
  - `src/lib/partnerapps.ts`
  - `src/routes/apps/{Embedded,PartnerApps}.tsx`
  - `src/routes/PartnerAppVersions.tsx`
- **Developer docs:** `/docs/apps/building-apps` and `/docs/apps/extensions`. The help article
  `online-store/apps` (en/ar) has a section on apps from developers.
- **Test:** `internal/adminapi/app_platform_test.go`

## Pass 3: functions (done)

WebAssembly functions an app version ships under `extensions/functions/<handle>/` (`function.wasm`,
`function.json`, `input.graphql`), run by checkout at six targets. Docs: `/docs/apps/functions`.

### Runtime (`internal/functions`)

- wazero (pure Go, compiler), WASI preview 1: JSON on stdin, the answer on stdout, stderr kept (4 KB) as logs.
  Modules must export `_start` (or `run`) and import only WASI. No FS, network, env; clock and random fixed.
- Limits: module 2 MB, memory 256 pages (16 MB: Go's wasip1 runtime needs a little more than the spec's 10 MB),
  input 128 KB, answer 64 KB. Target 5 ms; cut off at 50 ms through `WithCloseOnContextDone`, which interrupts loops.
  wazero has no fuel metering, so the spec's instruction limit is this deadline (DEFERRED).
- Compiled modules are cached by sha256 (256 at most).
- `input.go`: a GraphQL-like query (fields, nested selections, aliases, `metafield(namespace, key)`), checked against
  each target's `InputSchema` at upload and projected over the snapshot per function. `NeedOf` lets checkout load
  only what some function asks for (customer, tags, collections, metafields).
- `targets.go`: targets, input schemas, answer types with strict decoding (`DisallowUnknownFields`) and range checks,
  `SampleInput` for the benchmark. `RunAll` runs a target's functions in order; failures don't stop the others.
- `fntest`: hand-encoded modules (fixed answer, infinite loop, trap). Go's own wasip1 output is ~4.4 MB, over the cap.

### Apps side (`internal/apps/functions.go`)

- Upload: `checkFunctions` adds a **functions** check: files, target, `on_error` (`block` only for validation),
  settings ids, query against the schema, compile, and a run on the sample cart (timeout fails; error, bad answer
  or > 5 ms warns). Extensions of kind `function` keep the query, settings, `default_on`, `on_error` and module hash.
- Per store: `store_function_configs(app_id, handle, enabled, settings, priority)`; no row follows `default_on`.
  `PUT /installed-apps/{id}/functions/{handle}` (apps.manage), listed in `GET /installed-apps` as `functions`.
- `RunFunctions(ctx, tx, target, build)`: enabled functions of active, not switched-off apps, by priority then app
  and handle; modules cached per version and handle. `build` is called only when one is on.
- Developer log: `app_function_runs` (platform) for error, timeout, invalid_answer and slow runs, at most one per
  function, store and outcome a minute, without the input. `GET /partners/{org}/apps/{id}/function-runs`. The
  maintenance job deletes rows after 30 days.

### Checkout side (`internal/checkout/functions.go`)

- Pricing stage `functions` (after `preorders`, before `discounts`; bundles still run right after `lines`): cart
  transforms (expand into `Components` like bundles, update title or price via `setLinePrice`), then discount
  functions → `PricingRun.FunctionDiscounts` → `discounts.EvalInput.Extra`, weighed and combined with stored
  discounts by the pricing engine. Their IDs are `uuid.NewSHA1(appID, handle#i)`; `RedeemApplied` skips them
  (ErrNotFound). Cart and checkout share the stage, so prices match.
- `compute`: delivery customization on `rates.Options` before the chosen option is matched; payment customization
  after `payments.Methods`; validation last → `View.Validation`, blocker `validation`, refused at `/complete`
  (422 `checkout_invalid`) and shown above **Pay now** in the `pay` fragment.
- Fulfillment: `inventory.Engine.SetRouter(checkout.FulfillmentRouter())`; `Allocate` asks it only when the ctx
  carries `inventory.WithDestination` (checkout's `Reserve`), so POS, edits and drafts are untouched. Constraints
  intersect; one that leaves no location is ignored.
- Failures are skipped (fail-open); a validation function with `on_error = "block"` stops payment instead.

### Admin

- Installed apps: **Checkout functions** modal (switch, settings, run order).
- Partner dashboard › Versions: function extensions and a **Function errors** list.

### Where things are

- Migration `202612050100_app_functions.sql`
- `internal/functions/{runtime,input,targets}.go`, `fntest/`
- `internal/apps/functions.go`; `internal/checkout/functions.go`; `inventory/reservations.go` (router)
- Tests: `internal/functions/*_test.go`, `internal/adminapi/app_functions_test.go`

## Pass 4: checkout UI extensions and app pixels (done)

Spec §5 and §7 ("26 web pixels sandbox reuse"), and the §9 security test.

### Bundles (`internal/apps/checkoutui.go`)

- `extensions/checkout_ui/<handle>/{extension.js, extension.json}`: target (one of `checkout.UITargets`:
  `checkout.contact.before`, `checkout.shipping_options.after`, `checkout.summary`, `thank_you`, `order_status`),
  settings, `default_on`, `network_access`. Check **checkout_ui**: files, target, 64 KB, UTF-8, `network_access`
  needs `[app_proxy]` (fail); no `sooquna.extend`, or `document`/`window`/storage/`eval` in the code (warn). At most 10.
- `extensions/pixels/<handle>/{pixel.js, pixel.json}`: `purposes` (`analytics`, `marketing`), settings,
  `default_on`. Check **pixels**: files, 32 KB, UTF-8, purposes. At most 5.
- Extension kinds `checkout_ui` and `web_pixel`. The theme script budget now counts theme assets only.
- Per store: `store_app_extensions(app_id, kind, handle, enabled, settings)`; no row follows `default_on`.
  `PUT /installed-apps/{id}/checkout-extensions/{handle}` and `/pixels/{handle}` (apps.manage); listed in
  `GET /installed-apps` as `checkout_extensions` and `pixels`.

### Checkout side (`internal/checkout/extensions.go`, `static/apps.js`, `static/extension-worker.js`)

- `checkout.UIExtensions` (apps) lists the extensions on at the page's targets; `page.Apps` (`AppsPage`) is rendered
  as `<script type="application/json" id="sooquna-apps">` plus `/checkout-assets/apps.js`, with a slot per used
  target (`{{.Apps.Slot "…"}}`). The checkout summary moved into an inner `data-fragment="summary"` div so the slot
  survives redraws. The API response carries `apps` (the snapshot) for the extensions to redraw.
- Snapshot (`extensionData`): items, totals (minor units), delivery option, city/region/country/zip, attributes,
  signed-in flag. No email, phone, name or street. Order status uses `account.orderAppsData` (same shape under
  `order`).
- `apps.js`: one `Worker` per extension (`/checkout-assets/extension-worker.js`, served with
  `checkout.WorkerCSP` = `default-src 'none'; script-src 'self'`); the worker deletes network/storage globals, then
  `importScripts` the extension from `/cdn/apps/{version}/checkout/{handle}.js`. Remote UI: the worker posts a tree
  of whitelisted components with handler ids; the host builds DOM with `createElement`/`textContent` only, keeps
  same-type nodes (focus and typing survive), checks URLs (https or store paths), caps 500 nodes and 60 renders a
  second (then stops the worker).
- Actions: `setAttribute` / `addLine` go to checkout.js (`sooquna:checkout-patch`), which PATCHes with the
  buyer's other changes and redraws; `UpdateCheckout.Attributes` (null removes; 50 at most, as the cart) and
  `UpdateCheckout.AddLine` (refused when it can't be sold). Cart attributes now come to the checkout, and the order
  takes the checkout's attributes (`orders.attributes`, shown as Additional details).
- Backend calls: `POST /.sooquna/extensions/{app}/fetch` (apps), same-origin with `X-Sooquna-Checkout`; finds an
  extension that's on with `network_access`, checks the checkout or order token, and calls the app proxy URL +
  path through netsafe with `Authorization: Bearer` a session token (HS256, client secret, 1 minute; `aud`, store,
  `sub` customer, `checkout_id`/`order_id`, `extension`). 64 KB request, 256 KB text answer, 300 a minute a store.

### Pixels (`internal/analytics/script.go`)

- The sandbox page now registers each pixel with the consent it needs (`pixel({a,m})`); the host posts
  `{sooquna: event, consent}`. Custom pixels use their analytics/marketing flags (none = analytics). App pixels are
  wrapped with `analytics`, `settings`, `init`. `clientPixels` and the sandbox key include app pixels;
  `apps.SetPixelsChanged(an.PurgePixels)` drops the cached list.
- Checkout pages (`checkout.Pixels` = analytics) open the same sandbox and publish `checkout_started` and, once,
  `checkout_completed`, with consent from the cookie (no choice = no events unless the banner is `never`) and
  `context.url` without the checkout token.

### Tests

- `internal/adminapi/app_checkout_ui_test.go`: checks, install, page config and snapshot without contact details,
  worker CSP, attributes, add line, backend fetch with the token, sandbox, thank-you, order status, pixels off.
- `e2e/tests/checkout-extension-sandbox.spec.ts` (@smoke, self-contained): a hostile extension finds no DOM,
  window, fetch, XHR, WebSocket, importScripts, Worker, storage or eval; can't see card fields; non-components,
  handlers and `javascript:` URLs aren't drawn; the browser blocks a worker's network under the worker CSP. A second
  test covers components, a field that keeps its typing, and an attribute saved through checkout.js.

### Where things are

- Migration `202612050101_app_checkout_extensions.sql`
- `internal/apps/checkoutui.go`; `internal/checkout/extensions.go`, `static/apps.js`, `static/extension-worker.js`;
  `internal/account/orders.go` (`orderAppsData`); `internal/analytics/script.go`
- Admin: Installed apps › **Checkout extensions** and **Pixels** modals; partner version badges.
- Docs: `/docs/apps/checkout-extensions`, `/docs/apps/pixels`; help Apps (en/ar).

## Pass 5: App Store, app billing and the kill switch (done)

Spec 43 is complete with this pass.

### Listings and review (`internal/apps/listing.go`, `opsstore.go`)

- `app_listings` (one per app), `app_listing_images` (icon and screenshots stored in Postgres, served from
  `/public/v1/app-store/images/{id}` with an ETag and `default-src 'none'`), `app_listing_submissions`.
- Automated checks (`listingChecks`) run on every submission; a failed one stops it. `privacy_webhooks` fails when the
  app reads customers without `[webhooks.privacy]` redact URLs.
- Approval (`DecideSubmission`, ops) lists the app, sets `distribution = 'public'`, records the reviewed scopes in
  `app_listings.reviewed_scopes` and releases the submitted version (if any) through `release`.
- Public apps can't be created or switched to/from public in the partner API; a listed app can't release or save
  scopes beyond the reviewed ones (`409 scope_review_required`): the developer submits the draft version instead.
- Listing edits (text, images, plans) are live once listed; only access needs review.
- Withdraw: a pending submission is withdrawn; a listed app is delisted and goes back to unlisted.

### Reviews and the badge

- `app_reviews`: one per store and app, only by stores that installed it, store audit entries; developer replies;
  ops hides reviews (hidden ones still show to the developer).
- Built for Sooquna: `badgeCriteria` (rating ≥ 4.5 from ≥ 10 reviews, ≥ 50 installs, Arabic, embedded, released in
  the last 180 days, no failing function runs). Ops can't give it unless all are met. Badged apps sort first.

### App charges (`internal/apps/charges.go`)

- SkipCash recurring payments charge a fixed amount, so app charges aren't added to the plan's recurring charge:
  they go on a separate monthly **apps bill** (`platform_invoices.kind = 'apps'`), billed in arrears and prorated
  by the day (`appBillLine`), issued open and due in 14 days. The merchant pays it on SkipCash's page
  (`POST /billing/invoices/{id}/pay`, a purchase checkout with purpose `invoice`) or ops marks it paid.
- `app_charges` (recurring | usage | one_time; one active recurring per app; pending expire after 48 h; at most 20
  pending; trial once per store and app; development stores always test) and `app_usage_records` (idempotent,
  capped per calendar month).
- Approval page `/store/{handle}/apps/charges/{id}?token=` (billing.manage, constant-time token). A store with an
  apps bill more than 30 days overdue can't approve new charges.
- Uninstall and the kill switch call `endCharges`: plans and usage end that day (billed up to it), pending expire,
  approved one-time charges are still billed.
- `AppBillingJob` (worker, every 6 h, runs on start) bills each store once per month (`ErrAppsBilled` makes a
  rerun find the existing invoice).

### Revenue share and payouts

- `billing.OnInvoicePaid("apps", …)` books `partner_earnings` (source `app`, `gross_minor` and the developer's
  amount) for each charge line: 100% until the org's lifetime app revenue reaches `AppFeeFreeMinor` (QAR 3.64M ≈
  USD 1M), then `revenue_share_percent` (default 85; ops can change it per app). Payable 14 days + 1 after payment,
  so the existing ops payouts pick them up.
- Partner dashboard: **App earnings** card (`GET /admin/v1/partners/{org}/app-earnings`).

### Kill switch (ops, `PermTrustManage` + reauth + reason)

- App: `SetAppDisabled` sets `disabled_at` (installs, pages, blocks, embeds, functions, extensions, pixels and the
  proxy already honour it), then in every store revokes its tokens, disables its webhooks, ends its charges, bumps the
  storefront cache and purges pixels; the listing stops showing (the `listed` filter skips switched-off apps). Switching back on re-enables manifest webhooks; tokens
  stay revoked, so stores reconnect through OAuth.
- Version: `app_versions.disabled_at`; theme blocks and assets skip it; stores on it move back to the newest
  released version still on (with an `UpgradeArgs` job), and it can't be released again.

### Admin

- App Store: **Apps by developers** section (search, category, price, badge, sort); listing page
  `/apps/store/p/{handle}` (screenshots, video, about, pricing, data access, details, reviews with the store's own);
  charge approval `/apps/charges/{id}`; **Charges** on installed developer apps; Settings › Billing: **Apps** badge
  and **Pay** on open apps/manual invoices with return handling.
- Partner dashboard: **App Store listing** sheet (listing form, icon and screenshot upload, plans, checks, submit
  with an optional draft version, withdraw/unlist, history, merchant reviews with replies) and **App earnings**.

### Tests

- `internal/adminapi/app_store_test.go`: listing checks, submission and ops approval, scope re-review, reviews and
  replies, badge criteria, charges (approve, a new plan replacing the old, usage cap and idempotency), the billing
  run, paying the apps bill and partner earnings, the kill switch per app (tokens, charges) and per version, and the
  developer unlisting the app. Trial-once and ending charges on uninstall share `endCharges`/`SetChargeDecision` paths
  but have no case of their own.
- `internal/apps/charges_test.go`: `developerShare`, `appBillLine`.

### Where things are

- Migration `202612050102_app_store.sql`
- `internal/apps/listing.go`, `reviews.go`, `charges.go`, `opsstore.go`, `storehttp.go`; `internal/billing/apps.go`;
  `internal/ops/opsapi/appstore.go`
- Admin: `routes/apps/Listings.tsx`, `routes/PartnerAppListing.tsx`, `lib/applistings.ts`, `locales/applistings.*`
- Docs: `/docs/apps/app-store`, `/docs/apps/billing`; help Apps and Plans and billing (en/ar).

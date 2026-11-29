# V2 module 63: social commerce channels (build notes)

Spec: `specs-v2/63_social_commerce_channels.txt`. Deferred items are also listed in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202611290086_social_channels.sql`:
  - `channel_connections.channel` adds meta, google, tiktok and snapchat, plus `last_status_at`;
  - new table `channel_sync_issues`: one open issue per connection, variant and code, with severity and
    attribute, first and last seen, and resolved.
- **Catalog connectors** (`internal/marketplaces/catalog.go`): `CatalogConnector` has Prepare, Upsert,
  Delete and Statuses.
  - **Meta**: the Catalog Batch API on Graph v21.0 (the WhatsApp module's version), with a system user
    token.
    - Prepare reads the catalog (`GET /{catalog_id}?fields=id,name`).
    - Upsert and Delete post `POST /{catalog_id}/items_batch` with `item_type=PRODUCT_ITEM` and
      UPDATE/DELETE requests. Prices go as `"40.00 QAR"`, availability as `in stock` / `out of stock` /
      `available for order`, and `image[]` plus `image_link`. `validation_status` comes back per item.
    - Statuses read `GET /{catalog_id}/products?fields=retailer_id,review_status,errors`: approved means
      active, rejected means error, and HIGH-priority errors are errors.
  - **Google**: the Merchant API (products v1 and datasources v1, read from Google's discovery documents),
    which replaces the Content API for Shopping.
    - Auth: a service-account JWT (RS256, stdlib), with the token cached.
    - Prepare finds or creates Sooquna's API primary data source for the language and feed label (country).
    - Upsert inserts `productInputs` (price in `amountMicros`, `IN_STOCK`/`OUT_OF_STOCK`/`BACKORDER`,
      `NEW`, gtins, mpn, `identifierExists`, `itemGroupId`).
    - Delete removes `productInputs/{lang}~{label}~{offerId}`.
    - Statuses read products' `productStatus`: DISAPPROVED issues or disapproved-only countries mean error,
      approved countries mean active.
  - **TikTok and Snapchat** are feed channels (`feedOnly`): their catalog APIs need partner apps. The admin
    sends merchants to Marketing › Feeds (module 27), whose scheduled feeds both platforms fetch.
- **Catalog sync** (`social.go`, within the 62 sync):
  - Listings are keyed by variant id (no SKU needed) in the connection's one "default" catalog.
  - Price, stock and detail changes mark them through the 62 subscribers; the 20-second sync pushes up to
    1,000 at a time, in 500-item batches.
  - Items are built by marketing's feed mapping (`marketing.ChannelItems`), in the catalog's language, with
    out-of-stock variants included:
    - title and description overrides come from `social.<channel>` metafields;
    - links carry `utm_source=facebook|google`, `utm_medium=product_catalog` and
      `utm_campaign=sooquna_catalog`.
  - **Our own checks** become issues:
    - a missing photo or price is an error, and the item is held back;
    - a missing identifier, brand, description or category is a warning.
  - Products no longer on the online store are removed from the catalog.
  - Statuses are read every 15 minutes. Issues open and resolve to match: ours (`local:*`) and the
    channel's are kept apart.
  - `GET /channels/{id}/issues` gives each issue a fix path to the product, or to the variant for price and
    GTIN issues.
  - Catalog channels come with every plan, unlike marketplaces. Order import skips them.
- **Cart permalinks** (`internal/checkout/cart_api.go`):
  - `GET /cart/{variant}:{qty},…?discount=CODE` replaces the visitor's cart with those items, starts
    checkout, and redirects to `/checkouts/{token}?discount=CODE`, where the existing handler applies the
    code. `?to=cart` opens the cart instead, with the code on the cart.
  - Up to 50 lines.
  - The visit is tracked with the full URL, so its UTM tags attribute the sale.
- **Attribution report** `sales_by_social_network` (marketing category): orders by network (Instagram,
  Facebook, TikTok, Snapchat, WhatsApp, Google Shopping, X, YouTube, Pinterest), from the order's UTM source,
  else its session's referrer. Sessions were already classified by module 26 (including `fbclid`).
- **Admin**:
  - Settings › Sales channels gains Facebook & Instagram and Google, with connect steps (system user token;
    Google Cloud service account, Merchant Center access, site claim through Preferences' verification tags).
  - Each catalog's language and country are set on connect.
  - The panel shows what's sent, the listings with their review status, and **Problems to fix**.
  - TikTok and Snapchat cards link to feed setup.
  - A **Cart links** builder: products, quantities, discount code, source, cart or checkout, copy.
- **Help**: `help/sales-channels/social.mdx` and `cart-links.mdx` (English and Arabic); `/settings/channels`
  maps to social.
- **Tests** `TestSocialCatalogs`, against a fake Graph and Merchant API:
  - TikTok and Snapchat show as feed channels.
  - Connect: a refused Meta token is rejected; Google exchanges a signed JWT and creates its data source.
  - Publishing needs no SKU. The tee goes to Meta at "50.00 QAR", "in stock", with `utm_source=facebook`,
    and to Google at 50,000,000 micros, IN_STOCK, feed label QA.
  - The cap, without a photo, is held back, with a `local:missing_image` issue linking to its product.
  - Google's missing GTIN shows as an error with a variant fix link, and resolves after a fix and a status
    read; the listing is then active.
  - A price change reaches both catalogs in the next sync.
  - Taking the tee off deletes it at both.
  - A cart permalink with `INSTA10` opens checkout with the code applied and both lines in.
  - The report runs.

## Decisions

1. **Merchants bring their own access**, as with WhatsApp (memory) and Amazon: a Meta system user token for
   their catalog, and a Google service account added to their Merchant Center. Sooquna needs no Meta app
   review or Google OAuth verification for this. The OAuth flows ("Login with Facebook", "Sign in with
   Google") wait for Sooquna's own verified apps; see `DEFERRED.md`.
2. **TikTok and Snapchat use the scheduled feeds of module 27.** Their catalog APIs (TikTok Business API,
   Snap Marketing API) need approved developer apps. TikTok Shop order import isn't available in the Gulf,
   and needs a TikTok Shop partner app. Both are in `DEFERRED.md`.
3. **One catalog per channel**, in one language and country with the store's currency. Per-market catalogs
   (28), meaning several data sources or Meta country and language overrides, are deferred.
4. **Instagram product tagging and Shops checkout** happen in Meta's apps once the catalog is in. Product
   links bring buyers to our checkout; the cart permalink also serves Meta's checkout URL format.
5. **Google website claim** uses Preferences' existing verification tags (22 domains). Google Ads conversion
   linking is deferred (it needs the Ads API).
6. **Prices sync within seconds** (the 20-second sync), well inside the spec's 15 minutes; statuses are read
   every 15 minutes.
7. **Per-channel overrides** cover title and description (`social.<channel>` metafields). A per-channel price
   is deferred: Meta and Google require the landing page price to match, so a different catalog price would
   be disapproved.

## Needs native review

The Arabic strings in these files:
- `web/admin/src/locales/channels.ar.ts` (the new `ch.*` keys);
- the `an.report.sales_by_social_network` and `an.col.network` keys in `analytics.ar.ts`;
- `ar/help/sales-channels/social.mdx` and `cart-links.mdx`.

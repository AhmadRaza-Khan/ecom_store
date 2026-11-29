# V2 module 62: marketplace connect (build notes)

Spec: `specs-v2/62_marketplace_connect.txt`.

## Where things are

- **Migration** `202611290085_marketplaces.sql`:
  - `channel_connections`: encrypted credentials plus a masked hint, `marketplace_ids`, settings, status and sync
    times. One open connection per channel.
  - `channel_listings`: one row per variant and marketplace, with the push flags `needs_create`, `needs_push`
    and `removing`, the pushed price and quantity, and the marketplace's issues.
  - `channel_category_mappings`.
  - `channel_orders`, unique on `(store_id, connection_id, external_order_id)`. It holds the gross and fees in
    the marketplace currency, the item mapping, and shipment confirmations.
  - The publications channel check now allows `marketplace_<x>`.
  - Plan feature `marketplaces` on Grow, Advanced and Development.
  - Permission `channels.manage`, granted to roles with `settings.general`.
- **Connector model** (`internal/marketplaces/connector.go`): `Connector` has Check, Match, PutListing,
  PatchOffer, DeleteListing, ListingStatus, PullOrders, ConfirmShipment, OrderFees, ProductTypes and
  Requirements. It differs from the spec's interface in two ways:
  - `Check` validates the credentials, in place of the spec's `Connect`;
  - `PushInventory` and `PushPrices` are merged into one offer patch.
- **Amazon** (`amazon.go`). It was written from Amazon's OpenAPI models in
  `github.com/amzn/selling-partner-api-models`:
  - **Auth:** LWA refresh-token grant, with the token cached per credential and sent as `x-amz-access-token`.
  - **Endpoint:** the EU region, `sellingpartnerapi-eu.amazon.com`, which serves amazon.ae
    (`A2VIGQ35RCS4UG`, AED) and amazon.sa (`A17E79C6D8DWNP`, SAR). The sandbox host is selectable.
  - **Account:** Sellers `marketplaceParticipations`.
  - **Matching:** Catalog Items 2022-04-01 `searchCatalogItems` by EAN, UPC or GTIN.
  - **Listings Items 2021-08-01:**
    - `putListingsItem` is `LISTING_OFFER_ONLY` with `merchant_suggested_asin` when matched. Otherwise it is
      `LISTING` with the mapped product type and `item_name`, `brand`, `product_description`, the image,
      `externally_assigned_product_identifier`, and the mapped and per-product attributes.
    - `patchListingsItem` replaces `purchasable_offer` (`our_price` with `value_with_tax`) and
      `fulfillment_availability`.
    - `getListingsItem` reads summaries and issues: `BUYABLE` means live, and any ERROR issue means a problem.
    - `deleteListingsItem`.
  - **Categories:** Product Type Definitions 2020-09-01. It searches product types and reads the type's JSON
    schema link for its `required` attributes.
  - **Orders 2026-01-01:** `searchOrders` with `lastUpdatedAfter` and
    `includedData=BUYER,RECIPIENT,PROCEEDS,FULFILLMENT,PROMOTION`, paged. Amounts come from the `ITEM`,
    `SHIPPING` and `DISCOUNT` proceeds breakdowns. Status is `fulfillment.fulfillmentStatus`; `fulfilledBy`
    is MERCHANT or AMAZON. The v0 `getOrders` is marked deprecated in the model.
  - **Shipments:** Orders v0 `confirmShipment` (not deprecated, and not in 2026-01-01), with
    `packageReferenceId` (1, 2, … per order), `carrierCode` (Aramex, DHL, FedEx, UPS; otherwise "Other" with
    `carrierName`), tracking, ship date and `orderItems`.
  - **Fees:** Finances v0 `listFinancialEventsByOrderId`, summing Shipment, Order and ItemFee lists.
  - Listing calls are paced at about 5 a second.
- **Service** (`service.go`):
  - Connect: plan gate, required credentials, rates for every foreign currency, a credentials check, and the
    account must sell on the chosen marketplaces (sandbox exempt). Credentials are encrypted (AAD = store +
    connection).
  - Update rules (re-pushes every listing), pause, and disconnect (credentials deleted, publications removed,
    listings left on the merchant's account).
  - Optional "Authorize on Amazon" with Sooquna's app (`AMAZON_SPAPI_APP_ID`, …): the state is kept in
    Redis, and the code is exchanged at `/public/v1/channels/amazon/callback`.
- **Listings** (`listings.go`):
  - Publish takes products' variants, each needing a SKU (skipped otherwise, and said so). It adds a
    `marketplace_<x>` publication.
  - Also: unpublish, a listing's own price, retry, category mappings, and the product-type search and
    requirements.
- **Sync** (`sync.go`):
  - Subscribers:
    - `inventory_level.updated` marks the variant's listings, and bundles made of it;
    - `product.updated` marks them for the price;
    - `fulfillment.created` queues a shipment confirmation for merchant-fulfilled marketplace orders.
  - `marketplaces.sync` (every 20 s) sends removals, creations and offer patches, confirms shipments, and
    checks listings in review (every 2 min).
  - **Prices:** the store price × rate × (1 + markup), rounded in the marketplace's minor unit; a listing's
    own price wins.
  - **Quantity:** available (as on the storefront, bundles included) minus the buffer. Untracked variants get
    a fixed quantity; pre-orders get 0. FBA sends no quantity.
  - **Order import** (`marketplaces.import_orders`, every 3 min, with a 10-min overlap; then fees):
    - unshipped, partially shipped and shipped orders become store orders through
      `orders.CreateMarketplaceOrder`, once;
    - cancelled orders cancel the store order and restock it;
    - pending orders (not paid yet) wait.

    A failure keeps the sync window so the order is retried, and staff are notified.
  - Nightly reconcile re-pushes every live listing.
  - Errors: credentials or outages mark the connection and notify staff (once a day per kind). A listing's own
    refusal is recorded on it.
- **Orders** (`internal/orders/marketplace.go`):
  - Source `marketplace_amazon`; lines at the marketplace's price (`DraftLineInput.UnitPrice`, not settable
    through the API); shipping and promotions.
  - Paid and recorded as a `marketplace` transaction. No confirmation email (the marketplace mails its buyer).
  - Stock is committed from the same pool. If stock is short, the order is still placed and a timeline note
    says so (a savepoint around the commit).
  - FBA orders take no stock and come in fulfilled.
  - The order JSON has `channel` (channel, marketplace, external id, fulfilled by). The timeline says "Order
    placed on Amazon".
- **Invoices** (15): with the connection's `marketplace_invoices` on (the default), no store invoice is made for
  its orders.
- **Report** `marketplace_sales`: orders and store-currency total per marketplace, plus the marketplace's own
  gross, fees and net (in its currency, with "not settled yet" flagged).
- **Admin**:
  - **Settings › Sales channels**: Amazon connect with step-by-step guidance for self-authorization; noon as
    "needs a noon API partnership".
  - For a connected channel: status and counts, Sync now / Pause / Disconnect, rules (marketplaces, price
    rule, markup, exchange rates, buffer, untracked quantity, fulfilment, import, invoices, sandbox).
  - Listings: add products, filter, issues, own price, retry, take off.
  - Category mapping with a product-type search and required-attribute inputs.
  - Recent marketplace orders, with errors and fees.
  - The order page shows a banner for marketplace orders.
- **Help**: `help/sales-channels/amazon.mdx` (English and Arabic) in a new help section; `/settings/channels`
  maps to it.
- **Test** `TestAmazonMarketplace`, against a fake SP-API covering every call above:
  - Connect: a missing exchange rate and refused credentials are rejected; credentials are masked and
    encrypted.
  - Listing:
    - a SKU-less variant is skipped;
    - the barcode match goes offer-only on the ASIN at 111.10 AED (100 QAR × 1.01 + 10%) with quantity
      4 (5 minus a buffer of 1);
    - with no match and no category, the listing is an error;
    - after mapping, it goes as a new HAT listing with the mapped attribute;
    - both are live after review.
  - A store sale patches the quantity to 2.
  - An Amazon order:
    - is imported once over two imports, at 220.00 QAR (222.20 AED ÷ 1.01), paid;
    - sends no email and commits stock;
    - patches the quantity to 0.
  - The fulfilment with DHL tracking is confirmed once (carrier code DHL, `orderItemId` OI-1).
  - Fees of 15.00 AED are imported, and the report runs.
  - An Amazon cancellation cancels the store order and restocks it.
  - Taken off: a delete is sent.

Deferred items are also listed in `docs/DEFERRED.md`.

## Decisions

1. **noon isn't built.** Its API platform (FBPI and the commercial APIs) is documented only for partners noon
   onboards (contact automation@noon.com), so there's nothing public to build against. The channel shows with
   that explanation, behind the same `Connector` interface, and is in `PRE-LAUNCH.md` as an owner item. Daraz
   is "later" in the spec.
2. **Self-authorized credentials first; Sooquna's app optional.** As with WhatsApp, the merchant brings their
   own SP-API app (private developer, self-authorization), which needs no Amazon review of Sooquna. With the
   env vars set, "Authorize on Amazon" uses Sooquna's app instead.
3. **One currency per store.** Orders have no second currency, so a merchant-set exchange rate converts
   prices out and orders back. The marketplace's own amounts and fees stay in its currency in
   `channel_orders`, and the report shows both.
4. **Tax as configured in the store.** Imported lines carry the marketplace's tax-inclusive prices; our tax
   engine splits them as for any order. With tax-inclusive store pricing (usual in the Gulf), totals match
   Amazon's.
5. **Orders 2026-01-01 for reading, v0 for shipment confirmation.** Reading moves to 2026-01-01 because v0's
   getOrders is deprecated; 2026-01-01 has no write operations, so confirmation stays on v0.
6. **Polling, not SQS notifications.** Orders every 3 minutes meet "within 5 minutes" without an AWS queue per
   merchant. Stock pushes run every 20 seconds after the change, meeting "within 60 s".
7. **Cancellations and refunds started here aren't sent.** Amazon has no cancel or refund operation for MFN
   orders in these APIs (they're done in Seller Central). Its cancellations come in here, and the help and
   order banner say so.
8. **FBA: orders only.** With marketplace fulfilment, orders come in fulfilled and our stock isn't pushed.
   Reading FBA inventory (the FBA Inventory API) is left for later.
9. **Bundles:** a bundle listed as one SKU sells and restocks correctly. Confirming the shipment of a bundle
   whose component lines were fulfilled separately isn't matched (no tracking is sent for it).
10. **Untracked variants** are offered at a fixed quantity (default 10), and pre-orders at 0. Amazon pre-orders
    are a separate program.

## Needs native review

The Arabic strings in these files:
- `web/admin/src/locales/channels.ar.ts`;
- the `an.*marketplace*` keys in `analytics.ar.ts`;
- `ar/help/sales-channels/amazon.mdx`.

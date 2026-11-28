# V2 modules 49 (back-in-stock alerts) and 48 (product reviews): build notes

Specs: `specs-v2/49_back_in_stock.txt`, `specs-v2/48_product_reviews.txt`.

Both started as V1 store features (39) and are extended here to the V2 specs.

## 49 back-in-stock alerts

### Where things are

- **Migration** `202611280079_back_in_stock_alerts.sql`. The existing table `stock_notifications`
  keeps its name; the spec calls it `stock_alert_subscriptions`. It gains:
  - `status`: waiting, notified, converted or cancelled;
  - `token_hash`, for the alert's links;
  - `clicked_at`, `converted_order_id`, `converted_at` and `cancelled_at`.
- **Batches** (`internal/engage/stock.go`, `restocked` and `alertVariant`):
  - Each batch alerts `available × batch_multiplier` people (store feature field, default 3), oldest
    request first. Variants that don't track stock are capped at 500.
  - Later batches go out from the engage sweep (every 10 minutes, `rebatchStock`) once the last
    batch is `rebatch_hours` old (default 24) and stock is still above the minimum.
- **The alert**:
  - The email shows the price and a one-line summary.
  - **Shop now** is `/apps/back-in-stock/{token}`. It records the click, then goes to `/cart/add?…`,
    which adds the item, then to `/checkout`. That GET link is new in checkout (`httpAddLink`); it
    only redirects to paths on the same store.
  - The email footer has an **Unsubscribe** link (new `notify.Email.Unsubscribe`, rendered in the
    layout). GET only asks and POST cancels, because mail scanners follow links.
  - The WhatsApp button uses the same tracked link.
- **Conversions** (`stockConversions`, on `order.created`): the same contact (email or E.164 phone)
  and a variant in the order, alerted in the 7 days before the order.
- **Admin** (Storefront › Features › Back in stock insights):
  - **Clicked** and **Ordered** columns.
  - **Send now** per variant tells everyone waiting, whatever the stock, and is audited.
  - **Export CSV** needs `customers.view_pii`, is audited, and is protected against
    formula-injection.
  - The list takes a `?product_id=` filter for a product's own count.
- **Report** "Back-in-stock alerts": requests, alerted, clicked, ordered, conversion rate and sales.
- **Webhook** `back_in_stock_subscriptions/create`. It carries ids only, no contact details.
- **Tests**:
  - `TestBackInStockBatches`: FIFO batch size, click to checkout, unsubscribe, conversion, the next
    batch, send now, export and the report.
  - `TestBackInStockAndGiftMessages` is updated for the new links.

### Decisions

1. **"Location scope"**: availability is summed over all locations, as before. Locations that
   don't fulfil online orders hold no sellable stock in practice. A per-location rule waits for
   multi-location selling rules.
2. **Product image in the email**: the email layout has no line images, so the product name and
   price are shown instead.
3. **No Turnstile on the form**: storefront forms use a honeypot plus a per-visitor rate limit
   (8 a minute). Turnstile only guards platform sign-in.
4. **Pre-order hand-off waits for module 52**, which isn't built yet.

## 48 product reviews

### Where things are

- **Migration** `202611280080_reviews_v2.sql`:
  - `product_reviews` gains:
    - `kind` (product or store; store reviews have no product);
    - status `spam`;
    - `featured`;
    - `order_line_id`;
    - `spam_reasons`;
    - `reward_code`;
    - `published_at`;
    - `version`;
    - source `api`.
  - New table `review_media`, for photos and videos.
  - `review_requests` gains `phone` and `channel` (email or whatsapp).
  - Roles that had `products.view` or `products.edit` are given `reviews.view` or
    `reviews.moderate`.
- **Permissions**: `reviews.view` and `reviews.moderate`.
  - Given to the product manager, marketing and support roles. Admin gets them through All().
  - API scope `reviews`.
  - The review routes use them now instead of the products permissions.
- **Verified buyer** requires a fulfilled order line for the product, or a real order for a store
  review. Before, any order counted.
- **Spam** (`spamSignals`, `burst` in `internal/engage/reviews_v2.go`):
  - These signals mark a review spam: rude words (short English and Arabic list), contact details,
    8 or more of the same character in a row, all capitals, or 3 or more reviews from the same IP in
    24 hours.
  - Spam is kept for the merchant, never shown, not counted, and the writer just sees "pending".
  - A link alone holds a review for a person to check.
- **Photos and videos**:
  - The same `POST /apps/reviews`, as multipart: up to 5 files, images up to 10 MB, videos up to
    50 MB.
  - Stored under the new media purpose `review` (no SVG), as the platform.
  - Each photo is pending until approved. **Photos to check** in the admin lists them, with Show and
    Hide per photo; publishing a review also approves its waiting photos.
  - Shoppers only ever see approved photos that media processing has finished (sanitized).
- **Thank-you code** (`photo_reward_percent`):
  - Sent once a published review has an approved photo, whatever its rating.
  - It's a single-use percentage code from `discounts.IssueCode`, valid 60 days, sent as the new
    `review_reward` email.
- **Requests**:
  - Still scheduled on `order.fulfilled`, and re-timed to `request_delay_days` after the carrier
    reports delivery (`fulfillment_event.created` with status delivered).
  - Buyers with only a phone get it on WhatsApp (new template `review_request`).
  - The email has five one-tap stars (new `notify.Email.Choices`); the review page pre-selects the
    tapped rating.
- **Store reviews** (`store_reviews`): offered on the review page from the request link and through
  the API (`kind: "store"`). Liquid `shop.reviews` gives their summary and items.
- **Featured**: admin **Feature**. Featured reviews sort first on their product, and
  `shop.reviews.featured` holds up to 12, each with product title and URL. Each theme has a new
  **Featured reviews** section (sahil, anbar, dukkan, sufra).
- **Storefront filters**: `?reviews_rating=1–5` and `?reviews_photos=1` beside the existing sort
  and pages. All four themes' review sections have the filters, a photo field, the photo display,
  and multipart submit in `reviews.js`.
- **Name display** (`author_display`): full name, or first name and initial (the default).
- **CSV import** (`POST /reviews/import`, admin **Import CSV**):
  - Accepts Judge.me, Loox and Shopify Product Reviews exports, detected by their columns.
  - Products are matched by handle. Date, rating, reply and published or hidden state are kept.
  - Up to 20,000 rows; rows that don't match are reported. A repeat by the same reviewer is
    skipped.
- **Reports**: "Review volume and rating" (by period: reviews, published, average, % answered) and
  "Sales of reviewed products".
- **Webhooks**: `reviews/create` and `reviews/update`.
- **Google product ratings feed**:
  - Every Google product feed now also has `{token}.reviews.xml`, in Product Reviews schema 2.3.
  - It contains published product reviews of active products, with SKU and GTIN. Spam is never
    included.
  - Shown under the feed in Marketing › Feeds.
- **Admin Reviews page**:
  - Spam and Photos-to-check tabs.
  - Spam reasons, photos with Show and Hide, Feature, and the store review badge.
  - The reward code sent, and Import CSV.
  - The sidebar uses `reviews.view`.
- **Tests**: `TestReviewsV2` covers:
  - spam vs link;
  - a multipart photo: pending, approved, shown, reward;
  - featured;
  - the rating filter;
  - a store review;
  - the Judge.me import and an unknown format;
  - webhook events;
  - the ratings feed;
  - the reports.

  `TestWishlistAndReviews` is updated: verified only after fulfilment.

### Decisions

1. **Photos in imports aren't brought over.** Links in a CSV can't be checked the way uploads are,
   and they'd hotlink the old app's CDN.
2. **Q&A is phase 2b in the spec** and isn't built.
3. **Search ranking by rating (25) isn't built.** Products keep `rating` and `rating_count`, which
   the search index can use when its sort options are extended.
4. **Abuse reports (31)**: the same-IP burst marks reviews spam, and the admin can mark spam by
   hand. A platform-wide fake-review console belongs to the ops console, not this module.
5. **Uploads without a review**: photos are stored just before the review is saved. If saving
   fails (for example a duplicate review), they're deleted straight away.
6. **Existing custom roles**: the migration grants the review permissions to roles that had the
   matching products permissions, so nobody loses access.

## Fixed along the way

- **WhatsApp template labels**: the settings list was missing labels for module 60's
  `order_edited` and `order_action_code`; added, with `review_request`.
- **Test template count**: WhatsApp templates are now 36.

## Needs native review

The Arabic strings in these files:
- `internal/engage/locales/ar.json` (`stock_unsub.*`, `review_page.store`);
- `internal/notify/locales/ar.json` (`back_in_stock.body`, `review_reward.*`, `layout.unsubscribe`);
- `internal/notify/whatsapp/ar.json` (`review_request`);
- the four themes' `locales/ar.json` (`reviews.*`);
- the admin `engage.ar.ts`, `features.ar.ts`, `analytics.ar.ts`, `marketing.ar.ts` and
  `whatsapp.ar.ts` keys.

# V2 module 61: post-purchase upsell (build notes)

Spec: `specs-v2/61_post_purchase_upsell.txt`.

## Where things are

- **Database**: `db/migrations/202611270078_post_purchase_offers.sql`
  - `post_purchase_offers`: the offer. `items`, `discount` and `conditions` are stored as jsonb.
  - `post_purchase_offer_views`: every time an offer is shown, and how it ended:
    - `result` is `accepted | declined | expired | payment_failed | unavailable`;
    - a view is open while `result` is null, and only one can be open per order.
  - `orders.receipt_held_until`: the confirmation waits for the offer until then.
- **Store feature** `post_purchase_offers` (`internal/features/registry.go`): off by default.
  - Field `offer_minutes` (5–15, default 15) is how long the offer shows, and so the spec's "max
    delay" for the confirmation.
- **Checkout** (`internal/checkout`)
  - Hook `PostPurchase` (`hooks.go`).
  - `finish` calls `Pick` before the order is created, so the confirmation is held from the
    start. It calls `Show` once the order exists.
  - A failure in `Pick` is logged and never blocks the order.
  - The thank-you page redirects to `/checkouts/{token}/offer` while an offer is open. The page
    (`templates/offer.html`) is a plain form (no script) posting back to the same path.
  - The thank-you page shows "Added to your order", plus a notice when a charge failed or the offer
    ended or sold out.
- **Offers** (`internal/upsell`)
  - `upsell.go`: the admin CRUD, `/post-purchase-offers`, permissions `marketing.view` and
    `marketing.manage`, audited.
  - `flow.go`:
    - `Pick`: the rules.
    - `Offer`: the page data, with a preview of the exact amount, tax included.
    - `Respond`: accept, decline, or the downsell.
    - `Added`.
    - The `upsell.sweep` job, every minute.
- **Orders** (`internal/orders/postpurchase.go`)
  - `AddPostPurchase` and `PreviewPostPurchase` use the edit engine (`addLines` + `retax`).
    - The offer's discount is a product allocation "Post-purchase offer" plus a discount
      application of type `post_purchase`.
    - Timeline: "Added via post-purchase offer …".
    - Audit `order.edited` with source `post_purchase` and actor system `post_purchase`.
    - Events `order.edited` (data `source: post_purchase`, so the `orders/edited` webhook) and
      `order.updated`.
  - `RecordPostPurchasePayment`: a sale transaction, once per view.
  - `ReleaseReceipt`: sends the confirmation with the final total, then emits
    `order.receipt_released`.
- **Waiting while the offer shows**:
  - The confirmation email (`notifyPlaced`).
  - The COD confirmation (`engage`): skipped on `order.created`, sent on
    `order.receipt_released`.
  - The invoice (`invoices.Sync`): not issued while held. Issued invoices never change (V1 15 §2),
    so the line is added before the invoice exists.
- **Payments** (`internal/payments/postpurchase.go`)
  - The capability: interface `PostPurchaseCharger` (`ChargeAgain`) and `Service.CanChargeAgain`.
  - `ProviderView.post_purchase_charge` shows it in Settings › Payments' API.
  - `Service.ChargeAgain` finds the order's gateway sale and charges the same card with our
    idempotency key `ppo_<view id>`.
- **Admin**:
  - Marketing › "Post-purchase offers" (`routes/marketing/PostPurchaseOffers.tsx`): a list with
    results, and an editor with a preview. Also in the sidebar and the Marketing tabs.
  - The report "Post-purchase offers" (`post_purchase_offers`): views, accepted, acceptance rate,
    added revenue, and added per order (the AOV uplift).
- **Help**: `help/marketing/post-purchase-offers.mdx` (English and Arabic), linked from the admin
  page.
- **Tests**: `internal/adminapi/upsell_test.go` covers:
  - the admin;
  - COD accept: confirmation held then sent with the final total, and accepting twice adds once;
  - decline with downsell;
  - expiry through the sweep, and offers off;
  - card: one charge for only the added amount across a repeated answer, and a declined charge
    leaves the order unchanged.

## Decisions

1. **No store gateway charges a saved card yet**, so card offers don't show in production today.
   - SkipCash, Sadad, MyFatoorah and Tap are all hosted-page integrations here. None stores a card
     token we can charge from. The V2 index says the same for module 41: "needs a gateway with card
     vaulting".
   - The capability (`PostPurchaseCharger`) and the whole card path are built and tested with a
     charging fake. When a provider's saved-card or merchant-initiated API is added, implement
     `ChargeAgain` on its adapter and card buyers start seeing offers.
   - Pay later and redirect-only gateways don't show offers, as the spec says.
   - **Update (saved cards):** SkipCash on a recurring-payments account now shows offers to card
     buyers who saved their card, with a confirmation on SkipCash's page (`card_otp`). See
     `docs/SAVED-CARDS-NOTES.md`.
2. **Offers work today for cash on delivery and manual methods** (bank transfer, custom manual). The
   order total grows and the amount is collected with the rest.
3. **Accepting is idempotent per view.**
   - The view row is locked. Only an open view changes, and a repeat answer returns the first
     result.
   - For card orders, the provider also receives `ppo_<view id>` as its idempotency key.
   - The line is added and the card charged inside a savepoint: a declined charge rolls the line,
     the stock and the events back.
4. **Declined, expired or sold-out offers never block anything.**
   - The buyer goes on to the thank-you page.
   - The confirmation, COD confirmation and invoice go out at once.
   - If the buyer closed the page, the sweep sends them within a minute of the offer's end
     (`offer_minutes`, 15 at most).
5. **One item per offer.** The spec's `items` is stored as a list for later, but has one entry. The
   buyer picks one of the allowed options when there are several.
6. **No shipping change for the added item.** It ships with the order at the rate already paid.
   Re-rating shipping after payment would surprise the buyer, and card charges would then include a
   shipping difference. Taxes are recalculated.
7. **"Market" means the shipping country.** There is no markets module. The condition is a list of
   countries.
8. **The exclusions (subscriptions, pre-orders, B2B) don't apply yet**, because modules 41, 52 and
   42 aren't built. When they are, `Pick` should skip those orders.
9. **An order never sees an offer for a product it already contains**, and offers need stock for
   their quantity. A deleted offer leaves its views in the report as "—".
10. **A/B split**: offers sharing a test group divide checkouts between them by a hash of the
    checkout id, so a buyer reloading sees the same one. Priority then picks between groups and
    single offers.
11. **The confirmation email waits instead of being followed by an update.** The hold covers the
    whole time an offer can be accepted, so the "update email if already sent" branch is a fallback
    only: `AddPostPurchase` sends `order_edited` if the receipt was somehow already released.
12. **App checkout extensions (43) can't replace built-in offers yet**, because module 43 isn't
    built. The `checkout.PostPurchase` hook is where such an extension would plug in.

## Needs native review

The Arabic strings in these files:
- the `offer.*` keys in `internal/checkout/locales/ar.json`;
- the `ppo.*`, `mkt.offers` and `nav.post_purchase_offers` keys in `marketing.ar.ts`;
- the `feat.post_purchase_offers.*` keys in `features.ar.ts`;
- the new keys in `analytics.ar.ts`;
- `ar/help/marketing/post-purchase-offers.mdx`.

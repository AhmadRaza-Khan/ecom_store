# Saved cards with SkipCash (build notes)

These notes complete specs-v2/61 §2 (post-purchase offers for card buyers) and 52 §5 (pre-order
balances) for SkipCash. SkipCash can't charge a card on its own (no merchant-initiated charge), but
a payment created with a saved card's `tokenId` shows that card on its page, and the buyer only
confirms with their bank's code (https://dev.skipcash.app/doc/tokenization/).

## SkipCash's two account types

SkipCash has two kinds of merchant account, and the code keeps them apart:

- **One-time payments** (default). Every payment is a new card entry. SkipCash returns no token.
- **Recurring payments**. SkipCash also offers "Save card" on its page and returns `tokenId`.

The merchant says which kind they have under Settings › Payments › SkipCash › **Account type**
(`payment_providers.settings.account_type`: `one_time` or `recurring`). The admin explains each
option, says SkipCash turns it on per account, and says to ask the account manager. The help
article is `help/payments/skipcash.mdx`, with an "Account type" section in English and Arabic.

Sooquna's own subscription billing (spec 29) uses **Sooquna's** SkipCash recurring account, through
`skipcash_recurring.go`. It has nothing to do with the merchant's setting.

## Where things are

- **Migration** `202611280083_saved_cards.sql`:
  - `payment_attempts.card_token_enc`;
  - `payment_attempts.offer_view_id`, a fifth payment owner (the owner check is updated);
  - `post_purchase_offer_views.paying_variant_id` and `paying_at`.
- **Gateway** (`internal/payments/skipcash.go`):
  - `Status` reads `tokenId` ("NA" means none) into `StatusResult.CardToken`. The token stays out of
    `Raw`, so it is never in the attempt's session or the ledger.
  - `Create` sends `Payment.CardToken` as `tokenId`, which isn't part of the signature.
  - The `CardRepayer` capability is `RepaysSavedCards()`.
- **Payments** (`internal/payments/savedcards.go`):
  - `repaysCards` requires both the capability and a merchant account set to `recurring`.
  - `Confirm` keeps the token of a paid checkout, encrypted with the keyring. The AAD is the store
    and attempt. Draft payment links are excluded.
  - `HasSavedCard(attempt)` serves offer picking at checkout.
  - `SavedCardFor(order)` returns the order's first sale attempt that has a token, while the account
    still takes saved cards.
  - `Start` passes `PaymentRequest.CardToken` only to a provider that takes saved cards.
  - New owner `OfferViewID`, with the token prefix `ppo_`. `backTo` sends:
    - paid → thank-you page;
    - failed → `thank-you?offer=payment_failed`;
    - pending → the offer page, which shows "Confirming your payment…".
  - `OfferPayer` (`PayOffer`, `OfferPaymentFailed`) is wired with `pay.SetOffers(ups)`. Cancel and
    the 1-hour expiry call `OfferPaymentFailed`.
  - The provider view has `account_type`. `post_purchase_charge` is true for a recurring account.
- **Offers** (`internal/upsell/savedcard.go`):
  - Pay kind `card_otp`: the order's gateway can't charge again, but its card is saved.
  - Accepting:
    - previews the amount;
    - starts the payment in a savepoint (a failed start leaves no attempt behind);
    - marks the view as paying and keeps it open up to 30 more minutes, which also holds the
      confirmation;
    - redirects the buyer to SkipCash.
  - A second accept goes back to the same payment page.
  - `PayOffer` adds the chosen item once the payment confirms. It's idempotent on the attempt and
    on an accepted view. The amount must match what was paid.
  - If the item can't be added any more (sold out meanwhile, price changed, order closed), the
    payment is still recorded. The view becomes `unavailable`, and the order timeline gets
    "Refund this payment" for staff.
  - The confirmation is released after either outcome.
- **Pre-order balances** (`internal/preorders`): the Pay button sends the deposit's saved card when
  it was paid with the same provider.
- **Checkout pages**: the offer page has the `card_otp` text and a paying state (refreshes every
  5 s, with a "Continue to payment" button). There are 3 new locale keys in English and Arabic.
- **Store export**: `card_token_enc` is redacted.
- **Test** `TestSkipCashSavedCard`:
  - one-time account: no token kept and no offer;
  - recurring account: the token is kept encrypted, the offer shows with OTP text, and accepting
    redirects with `tokenId` and amount 30.00;
  - nothing is added before the payment confirms, and a second click doesn't create a new payment;
  - a pending return goes to the offer page;
  - once paid: added, order paid, one confirmation, and a repeat changes nothing;
  - a failed confirmation adds nothing, and the buyer is told.

## Decisions

1. **The merchant states the account type. We can't detect it.** SkipCash's API doesn't say whether
   tokenization is on. Choosing Recurring on a one-time account does no harm: no token ever comes
   back, so nothing changes.
2. **The item is added only after the payment confirms**, never before, so a buyer who abandons the
   bank code doesn't leave an unpaid line on a paid order.
3. **The money wins over a closed offer.** A payment that confirms after the offer closed (expired,
   declined, sold out) is recorded and flagged for a refund rather than lost.
4. **Tokens are per order payment, never per customer.** There's no "saved cards" wallet in the
   customer account. That would be module 41's job, if it wants one.

## Needs native review

The new Arabic strings in these files:
- `internal/checkout/locales/ar.json` (`offer.pay_card_otp`, `offer.paying`,
  `offer.continue_payment`);
- `web/admin/src/locales/payments.ar.ts` (`pay.account_type*`);
- the Arabic help articles `ar/help/payments/skipcash.mdx`,
  `ar/help/marketing/post-purchase-offers.mdx` and `ar/help/products/preorders.mdx`.

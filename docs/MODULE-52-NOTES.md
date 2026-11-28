# V2 module 52: pre-orders and deposits (build notes)

Spec: `specs-v2/52_preorders.txt`.

## Where things are

- **Migration** `202611280082_preorders.sql`. New tables:
  - `selling_plans`: the plan model that subscriptions (41) will extend. Category `pre_order` for
    now, with deposit type (full, percentage, fixed or later), deposit value, and when the balance
    is due (on fulfilment or on a date).
  - `preorder_settings`: per variant, with plan, max quantity, sold quantity, expected ship date,
    window, and `auto_switch`.
  - `preorder_holds`: what checkouts paying right now hold.
  - `order_balance_requests`.

  It also adds `fulfillment_orders.fulfill_at` and `payment_attempts.balance_request_id` (a fourth
  payment owner), plus the FK for the V1 hook `cart_lines.selling_plan_id`. SQL functions
  `preorder_active(variant)` and `preorder_remaining(variant)` give the maximum, less what's sold
  and held.
- **Availability** (`inventory.AvailabilityOf`, render data): a sold-out variant on an active
  pre-order sells up to what's left of its maximum (unlimited without one). `Availability.PreOrder`
  says so; the storefront shows it as available with `variant.preorder`.
- **Checkout** (`internal/checkout/preorder.go`):
  - Stage `preorders` (after `lines`) marks pre-order lines with their plan. When the store
    feature is off, the line isn't sold. With `separate_checkout`, a mixed cart is reported.
  - Stage `deposits` (after `totals`) splits each line into what's paid now and its balance.
    `Breakdown.BalanceLater` is excluded from `TotalDue`, so the gateway is charged the deposit plus
    shipping and everything not on pre-order. Gift cards pay what's due now.
  - The signature includes the balance.
  - At payment (`Complete`): pre-order lines hold no stock. Their quantity is held in
    `preorder_holds` with the variant's `preorder_settings` row locked, so two checkouts can't both
    take the last units. When the order is placed, holds become `sold_qty`. A failed payment
    releases them, and an expired one stops counting.
  - The checkout summary shows "Pre-order · ships around …", "Due today" and "Due when it ships".
- **Orders** (13):
  - Each pre-order line keeps a snapshot of its plan in `order_lines.selling_plan` (expected date,
    deposit, balance, and `released_at` once released).
  - Its fulfilment order is separate and on hold (`hold_reason = 'preorder'`, `fulfill_at` = the
    expected date). Items in stock in the same order ship normally.
  - The order's fulfilment status is `scheduled` while only pre-order holds remain.
  - Paid online, the order is `partially_paid`, and a balance request is created. It's due on
    release, or on the plan's date. Cash-on-delivery orders collect it all at the door.
  - The order JSON has `balance`.
- **Release** (`orders.ReleasePreorders`, run on `inventory_level.updated` through
  `preorders.Restocked`):
  - Waiting lines go oldest order first.
  - Each line's stock is committed (in a savepoint; the first line without enough stock stops the
    run) and marked released.
  - A fulfilment order's hold comes off once all its lines are released.
  - The balance request falls due.
  - With `auto_switch`, the variant goes back to normal sale once nobody is waiting and stock is
    there.
- **Balance collection** (`internal/preorders`):
  - Charged to the same card when the gateway can (`payments.PostPurchaseCharger`, from 61; a
    decline falls back to the link).
  - Otherwise the `balance_due` email and WhatsApp go out, linking to the order page. Its new
    "Pre-order" panel shows ship dates, the balance and **Pay**
    (`POST /apps/preorders/{token}/balance`), which starts a `bal_` payment.
  - Hourly sweep: balances due on a date that has come, and reminders every `reminder_days` (store
    feature field, default 3), 3 at most.
  - The admin's **Send payment link** (`POST /orders/{id}/balance-request`) asks now.
  - `payments.BalancePayer.PayBalance` records the payment once and marks the request paid. The
    order becomes `paid`.
- **Date change**: saving a new expected date updates waiting lines and their fulfilment orders,
  and sends `preorder_date_changed` to each waiting order once. The date is in the event id, so
  saving the same date again sends nothing.
- **Cancellations** give back the pre-order quantity and cancel the balance request.
- **Admin**:
  - A **Pre-order** card on the variant page, and on the product page for single-variant products.
    It sets payment, balance timing, ship date, maximum (with sold and waiting counts), window and
    auto-switch.
  - The order page has pre-order tags on lines and a **Pre-order balance** card.
  - Store feature **Pre-orders**: `separate_checkout` and `reminder_days`.
- **Themes** (all four): the buy button says **Pre-order** with "Ships around …", kept up to date
  on variant change. Liquid has `variant.preorder` (active, expected_ship_date, remaining), and
  `variant.selling_plan_allocations` carries the pre-order plan.
- **Notifications**:
  - `preorder_date_changed` and `balance_due`, by email and WhatsApp (templates now 40).
  - The order confirmation shows the ship date per line, plus "Paid now" and "To pay when it
    ships".
- **Report** "Pre-orders": units, waiting, deposits paid and balance to collect.
- **Help**: `help/products/preorders.mdx` (English and Arabic).
- **Test** `TestPreorders` covers:
  - 30% deposit plus shipping charged by Tap (fake), with the balance not charged;
  - the maximum held across two paying checkouts, so a third can't add;
  - `partially_paid` and `scheduled` with no stock committed;
  - the date change notifying once;
  - stock arriving releasing the order, committing its stock and sending the balance link;
  - the balance paid by link, leaving the order `paid`;
  - the report.

## Decisions

1. **The selling-plan model is created here, minimal.** Subscriptions (41) will add their billing
   fields to `selling_plans` (category `subscription`).
2. **"Pay later (authorize only)" becomes "Nothing now, all later".** Nothing is charged at checkout
   and the whole amount is asked for on release. None of our gateways supports holding a card
   authorisation for weeks, which the spec itself flags as a limit.
3. **Card balances are charged automatically only with a gateway that can charge again.** None
   can today (see module 61), so buyers get the payment link. When a provider adds it, the same
   code charges instead. With SkipCash on a recurring-payments account, the link opens with the
   deposit's saved card filled in (`docs/SAVED-CARDS-NOTES.md`).
4. **Shipping is paid at checkout** with the deposit. The balance is the pre-ordered items only
   (their price, discounts and tax).
5. **Bundles aren't pre-ordered.** A bundle's availability comes from its items.
6. **Quantity held at checkout** works like stock reservations: short-lived holds under a row lock.
   A failed or abandoned payment frees them.
7. **Mixed carts are allowed by default**, with the dates shown per line. `separate_checkout`
   refuses them.
8. **The payment link is the order page** (its token is already the secret). The
   `payment_link_token_hash` column is there for a standalone link if one is wanted later.

## Needs native review

The Arabic strings in these files:
- `internal/preorders/locales/ar.json`;
- the new keys in `internal/checkout/locales/ar.json`;
- `internal/notify/locales/ar.json` and `whatsapp/ar.json` (`preorder_date_changed`, `balance_due`);
- the four themes' `locales/ar.json`;
- the admin `catalog.ar.ts` (`pre.*`), `orders.ar.ts`, `features.ar.ts`, `analytics.ar.ts` and
  `whatsapp.ar.ts` keys;
- `ar/help/products/preorders.mdx`.

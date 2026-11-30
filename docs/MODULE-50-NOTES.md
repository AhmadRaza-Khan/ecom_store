# V2 module 50: loyalty and referrals (build notes)

Spec: `specs-v2/50_loyalty_referrals.txt`. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202611300091_loyalty.sql`: `loyalty_programs` (settings as JSON: earn rules with tier rules, rewards, tiers,
  expiry, referral, launcher), `loyalty_accounts` (available, pending, lifetime, tier, referral code, joined, activity),
  `loyalty_transactions` (the ledger, one row per balance change: `kind`, `bucket` available | pending, `source`,
  `source_key` for once-only grants, `available_at` for pending rows), `referrals`; `discount_codes.customer_id`
  (a code only its customer can use).
- **Permission** (03): `loyalty.manage` (program, adjustments, referrals; added to the marketing role; admin and store
  manager have it). Reading points needs `customers.view`. API scope `loyalty` (read: customers.view, write:
  loyalty.manage).
- **Package** `internal/loyalty`:
  - `program.go`: the settings, defaults and validation (each reward's discount is checked with the discounts rules).
  - `ledger.go`: accounts, `post` (writes a row and moves the balance in the same transaction; a `source_key` makes it
    once-only), the service.
  - `earn.go`: the event handlers (orders, fulfilments, refunds, reviews), earning, release scheduling, proportional
    reversal, tiers, buyer emails.
  - `redeem.go`: redemption into single-use bound codes; the checkout adapter (`checkout.Loyalty`).
  - `referral.go`: the friend's code, fraud checks on the friend's first order, the referrer's reward, review.
  - `sweep.go`: hourly: releases, birthdays, expiry reminders and expiry, tiers past their year, the 3 a.m. ledger check.
  - `buyer.go`, `templates/`, `locales/`: `/account/rewards` (inside the account pages) and `/r/{code}`.
  - `storefront.go`: Liquid `loyalty` and `customer.loyalty`, the rewards button.
  - `admin.go`: the admin API; `reports.go`: five reports.
- **Elsewhere**: `discounts.IssueReward` / `CheckReward` and the bound-code check in `Evaluate` (by the signed-in
  customer or the customer's email); `checkout` (`Loyalty` hook, `redeem_reward` update, the rewards block in the
  summary, the script inventory updated); `render.SetLoyalty`; `account.NavItem.Show`; `customers.EnsureByEmail`;
  segment fields `loyalty_points`, `loyalty_tier`; webhook topics `loyalty_transactions/create`,
  `loyalty_accounts/tier_changed`, `referrals/create`, `referrals/update`; five buyer emails.
- **Admin**: Growth › Rewards (`routes/marketing/Loyalty.tsx`: members, program, referrals), the Rewards card on the
  customer page (`routes/customers/LoyaltyCard.tsx`).
- **Help**: `marketing/loyalty` (English, Arabic).
- **Tests**: `internal/adminapi/loyalty_test.go` (pending then released after the return window, tier up, half refund
  reverses half, multiplier, staff adjust and redeem, the bound code, cancellation, ledger check, overview and reports,
  segments; sign-up bonus once, social once, redeem at checkout, the storefront button and Liquid; referrals: self
  blocked, same code again, reward after completion, same phone held then approved).

## Decisions

- **Ledger with buckets**: every change is a row in the bucket it changes; a release is two rows (pending −, available
  +). The nightly check compares the sums with the balances. Balances may go below zero when points already spent are
  taken back by a refund.
- **Earning**: on the first event that finds the order paid (orders paid at creation only announce "created");
  once per order. The base is the subtotal after discounts, with shipping and tax optional, in the store currency;
  orders in another currency don't earn yet.
- **Release**: when the order is fulfilled (or every shipment delivered; pickup counts as delivered) plus the return
  window. Refunds reverse the order's points in proportion to what's refunded (cumulative, so several refunds add up);
  bonuses stay unless the whole order goes.
- **Redemption = a bound discount code** (16), not a new pricing stage: the reward's discount is a template per reward
  (`system_key loyalty:<id>`), each redemption a single-use code for one customer. "At checkout" redeems and applies the
  code in one step. The code works for the signed-in customer or at a checkout with their email.
- **Joining**: the sign-up bonus is given the first time a signed-in customer opens Rewards (accounts also open on a
  first paid order, without the bonus).
- **Birthday**: the customer metafield `facts.birth_date` (shared with marketing's birthday flow), set once by the
  customer in Rewards.
- **Tiers**: up as soon as they qualify; renewed while they qualify; down only after their year. Exclusive tier
  discounts and free shipping are discounts limited to a tier segment (no separate engine).
- **Referral fraud**: self, same email, same phone (last 8 digits), same address as the referrer's addresses or orders;
  a monthly cap. Held referrals are approved or rejected by staff.
- **The button**: a web component in a shadow root (theme CSS can't break it), inline in `content_for_header`.

## Deferred (also in DEFERRED.md)

- Redeeming at the POS till (the till doesn't take discount codes yet; staff can redeem on the customer page).
- WhatsApp versions of the loyalty messages (58).
- Earning on orders in another currency (needs the order's store-currency value).
- Card and device signals for referral fraud.
- A theme block for "earn X points" on product pages (themes can use `loyalty` in Liquid today).

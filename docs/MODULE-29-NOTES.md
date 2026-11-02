# Module 29: platform billing (how Sooquna gets paid)

## Plans and trial

- Basic QAR 65, Grow QAR 170, Advanced QAR 950 a month (migration 202610280061); Enterprise by quote
  (website and admin link to the contact form; ops bills it by invoice, below).
- The free trial is 30 days (`billing.DefaultTrialDays`, decided 2026-11-01). No card to start.

## SkipCash recurring payments

Card tokens at SkipCash need the customer's OTP for every payment, so Sooquna can't charge a saved
card itself. Plans are collected with SkipCash **recurring payments** instead
(https://dev.skipcash.app/doc/recurring-payments/):

1. The merchant chooses a plan (Settings > Plan). We price it (`BuildQuote`: the plan, a promo code,
   unused time on the old plan, account credit, tax), save a draft invoice and a checkout, and create a
   recurring payment: `amount` = the plan price every month, `firstPaymentAmount` = what's due now,
   `startDate` = next month, `transactionId` = the checkout id, webhook `/hooks/billing/skipcash`.
2. The merchant pays on SkipCash's page and comes back to `?checkout=…`. The return page, the webhook
   and the hourly cycle all settle the checkout by asking SkipCash for the payment (never trusting a
   webhook body); the first to see it paid issues the invoice (numbered), records the payment, moves the
   subscription to the plan and reopens a trial or frozen store.
3. Each month SkipCash charges the card and calls the webhook with the RecurringSubscriptionId. A paid
   charge issues that period's invoice and advances the period; a failed one issues the invoice open
   (amount due) and starts dunning.

Because SkipCash charges a **fixed amount** every period, a plan change is a new recurring subscription
(the merchant pays on SkipCash's page again) and the old one is cancelled; promo codes and credits
lower the first payment only. Unused time that doesn't fit becomes account credit. Downgrades are
checked against the new plan's limits first.

## The cycle (hourly, `billing.cycle`)

- Checkouts: settle ones whose return and webhook went missing; expire after 24 h (draft invoices deleted).
- Retry cancelling replaced recurring subscriptions.
- Trials that ended without a plan: dunning from now (`BILLING_REQUIRE_PAYMENT_AFTER_TRIAL`).
- Charges that didn't arrive 48 h after the due date (SkipCash retries webhooks for a day): past due.
- Dunning: reminders on days 1, 3, 5, 7; frozen on day 14 (storefront password page, admin billing-only:
  `authz` refuses every other change); closed on day 60.
- Cancellation: SkipCash is told 48 h before the next charge; the store closes at period end. Until
  SkipCash is told, the merchant can resume.
- Daily usage snapshot (`usage_records`) for the meters' history.

## Invoices

`SQ-000001`… from one counter taken in the issuing transaction (no gaps). A trigger refuses any change
to an issued invoice's amounts, lines, number or recipient; refunds are recorded against it
(`refunded_minor`), mistakes are voided. PDFs are rendered on request (Gotenberg); `?format=html` is the
printable page. Partner earnings accrue on paid invoices and are reversed on refund.

## Ops console

- Billing > Revenue: collected (today, month, last month, year, all time), due for the rest of this month and
  all of next month (from every live schedule), MRR/ARR, outstanding, paying/trial/past-due/frozen counts, by
  plan, 12-month series, top stores, past-due stores with what they owe, charges to refund.
- Billing > Invoices / Payments / Webhooks; Billing > SkipCash: sandbox and production credentials
  (encrypted with the keyring, never shown again), the switch between them, a 1.00 QAR test payment, and
  the webhook URL. Environment variables are the fallback.
- Store > Billing: statement with running balance, invoices (mark paid, void, refund), payments,
  checkouts, credits, timeline, partner; issue a manual invoice; move a store to bank-transfer billing
  (Enterprise: invoiced a week before each period, due on its date).

## To verify with SkipCash (see PRE-LAUNCH)

`startDate` semantics and `firstPaymentAmount` below the recurring amount are documented loosely; the
code assumes the first charge happens on the payment page and the schedule's first charge is `startDate`.

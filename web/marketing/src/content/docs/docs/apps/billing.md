---
title: Billing API
description: Charge merchants for your app — subscriptions, usage and one-time charges the merchant approves, trials, test charges, the monthly apps bill, your revenue share and payouts.
updated: 2026-12-05
---

Your app charges a store through Sooquna: it asks for a charge, the merchant approves it in their admin, and Sooquna adds it to the store's monthly **apps bill**. You don't take card details or run your own billing, and the merchant sees every app's charges in one place.

Only apps from the partner dashboard can charge. A store's own custom apps can't.

## Kinds of charge

| `kind` | What the merchant approves | Billed |
|---|---|---|
| `recurring` | a plan: a price every `month` or `year`, with optional `trial_days` | in arrears each month, by the day it was active |
| `usage` | a monthly cap (`capped_amount_minor`) and `terms` saying what usage costs | the usage records you send, up to the cap |
| `one_time` | a price, once | on the next apps bill |

Amounts are in minor units (1 QAR = 100) in the store's billing currency. Leave `currency` out to use it.

A store has one active `recurring` charge per app. Approving a new one replaces the old one from that day, so plan changes are a new charge. A trial is given once per store and app.

## Ask for a charge

```http
POST /admin/api/2026-10/app/charges
X-Sooquna-Access-Token: …
```

```json
{
  "kind": "recurring",
  "name": "Pro",
  "price_minor": 4900,
  "interval": "month",
  "trial_days": 14,
  "return_url": "https://app.example.com/billing/done",
  "test": false
}
```

The answer is the charge, `pending`, with a `confirmation_url`. Send the merchant there, out of your frame if the app is embedded (`window.top.location`). The page shows the charge with your app's name and asks someone with billing permission to approve or decline it. Then Sooquna sends the merchant to your `return_url` with `?charge_id=…`. Read the charge to see what they chose:

```http
GET /admin/api/2026-10/app/charges/{id}
```

| `status` | |
|---|---|
| `pending` | waiting for the merchant. It expires after 48 hours |
| `active` | approved. `activated_at`, and `trial_ends_at` during a trial |
| `declined` | the merchant said no |
| `cancelled` | ended: by your app, by uninstalling or by a newer plan. `cancelled_at` |
| `expired` | not answered in time |

`GET /app/charges` lists the store's charges from your app. An app has at most 20 charges pending in a store.

A store whose apps bill is more than 30 days overdue can't approve new charges: approving answers `409 apps_bill_overdue` until it's paid.

## Usage

Ask for a `usage` charge once, with the most it may cost in a month:

```json
{ "kind": "usage", "name": "Messages", "capped_amount_minor": 20000,
  "terms": "QAR 0.10 for each WhatsApp message sent", "return_url": "https://app.example.com/billing/done" }
```

When it's active, record usage as it happens:

```http
POST /admin/api/2026-10/app/charges/{id}/usage
```

```json
{ "description": "312 messages, 3 December", "amount_minor": 3120, "idempotency_key": "2026-12-03" }
```

The same `idempotency_key` returns the record you already made (`200`) instead of a new one (`201`). A record that would take the month over the cap answers `422 usage_cap_reached`: ask the merchant to approve a new charge with a higher cap. `balance_used_minor` on the charge is this month's total. `GET …/usage` lists the records.

## Cancel

```http
POST /admin/api/2026-10/app/charges/{id}/cancel
```

A pending charge expires; an active plan or usage charge ends today and is billed up to today. An approved one-time charge can't be cancelled.

Uninstalling the app ends its charges the same way. One-time charges already approved are still billed.

## Test charges

Set `"test": true` while you build: the merchant approves it the same way, and it's never billed. Charges in development stores are always test charges.

## The apps bill

On the 1st of each month Sooquna bills each store, in arrears, for the month before:

- plans by the second they were active and out of trial (yearly plans as 1/365 of the price a day)
- usage records of the month
- one-time charges approved in the month

The store gets one apps bill, with a line per charge, under **Settings › Billing**. It's due in 14 days, and the merchant pays it there.

## Revenue share

When the merchant pays, your share goes to your partner organization's earnings:

- You keep **100%** until your organization's lifetime app revenue reaches **QAR 3,640,000** (about USD 1M).
- After that, you keep **85%** of each charge. Sooquna can agree a different share for an app.

Earnings are payable **14 days** after the merchant pays, and are paid with your other partner payouts. The partner dashboard shows each one under **App earnings**:

```http
GET /admin/v1/partners/{org}/app-earnings
```

## When Sooquna switches an app off

If Sooquna switches your app off (see [the App Store](/docs/apps/app-store#switched-off-by-sooquna)), its charges in every store end that day, and what they ran up to then is still billed.

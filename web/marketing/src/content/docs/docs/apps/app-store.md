---
title: The App Store
description: List a public app in Sooquna's App Store — the listing, images and plans, the automated checks, Sooquna's review, re-review when the app asks for more access, merchant reviews and replies, the Built for Sooquna badge, and the kill switch.
updated: 2026-12-05
---

An app is **unlisted** (anyone with its install link) or **custom** (one store) when you create it. To be found by every store, list it in the App Store: write the listing, pass the automated checks and Sooquna's review. A listed app's distribution is **public**.

Open your app in the partner dashboard and select **App Store listing**.

## The listing

| Field | |
|---|---|
| Tagline | one line on what the app does, up to 100 characters |
| Description | what it does and for whom, 100 to 5,000 characters. Say why it needs the access it asks for |
| Categories | up to 3: `marketing`, `conversion`, `sales_channels`, `orders_shipping`, `inventory`, `customer_support`, `store_design`, `reporting`, `finance`, `localization`, `productivity`, `social` |
| Languages | two-letter codes of the languages the app is in. List `ar` if it is in Arabic |
| Icon | square PNG, JPEG or WebP, at least 256 × 256, up to 512 KB |
| Screenshots | 1 to 8, at least 800 × 450, up to 2 MB each. Three or more is better |
| Video | a YouTube or Vimeo address (optional) |
| Support | a support email or page, at least one |
| Privacy policy | an https address |
| Plans | up to 6: name, `free`, `recurring` (monthly or yearly, with trial days), `one_time` or `usage`, a price and up to 10 features each |

Plans are what merchants read. They don't charge anyone: the app asks for each charge with the [Billing API](/docs/apps/billing), and the merchant approves it.

Once the app is listed, text, images and plans you save show in the App Store straight away. Access doesn't: see [Asking for more access](#asking-for-more-access).

The listing API is also in the partner API:

```http
GET  /admin/v1/partners/{org}/apps/{app}/listing
PUT  /admin/v1/partners/{org}/apps/{app}/listing
POST /admin/v1/partners/{org}/apps/{app}/listing/images?kind=icon|screenshot&alt=…   (the image is the body)
DELETE /admin/v1/partners/{org}/apps/{app}/listing/images/{image}
POST /admin/v1/partners/{org}/apps/{app}/listing/submit     {"message": "…", "version_id": null}
POST /admin/v1/partners/{org}/apps/{app}/listing/withdraw
```

## Automated checks

Every submission runs these checks. A failed one stops the submission; a warning doesn't.

| Check | Fails or warns when |
|---|---|
| `distribution` | the app is custom (one store) |
| `switched_off` | Sooquna switched the app off |
| `released_version` | no version is released |
| `app_url` | the app has no https address |
| `tagline`, `description`, `icon`, `screenshots`, `categories`, `languages`, `support`, `privacy`, `plans` | the listing lacks it |
| `privacy_webhooks` | the app reads customers (`read_customers`, `write_customers` or `read_customer_pii`) but `[webhooks.privacy]` has no `shop_redact_url` and `customers_redact_url` |
| `screenshot_count` (warning) | fewer than 3 screenshots |
| `arabic` (warning) | `ar` isn't one of its languages |
| `scopes` (warning) | it asks to change more than 6 kinds of data |

## Review

Sooquna installs the app on a test store and checks that:

- it installs, opens and works as the listing says
- the listing is accurate, with real screenshots and honest pricing
- it asks only for the access it needs, and handles customer data as its privacy policy says
- it works in Arabic and right to left, if Arabic is listed

Write in **Notes for the reviewer** how to try the app: a test account, the main features, why it needs its access. Sooquna approves the submission or sends it back with what to change. Approval lists the app.

One submission waits at a time. Withdraw it to change something and submit again.

## Asking for more access

The access Sooquna reviewed is recorded with the listing. A listed app can't release a version that asks for more: releasing it returns `409 scope_review_required`. Instead, upload the version without releasing it, then submit the listing **with that version**. When the review passes, Sooquna releases it, and stores approve the new access as with any [update that asks for more](/docs/apps/building-apps).

Asking for less access, or the same, needs no review.

## Reviews

Stores that installed the app rate it from 1 to 5 stars and can write a review, one per store. You can reply to each one under **Merchant reviews**:

```http
GET /admin/v1/partners/{org}/apps/{app}/reviews
PUT /admin/v1/partners/{org}/apps/{app}/reviews/{review}/reply   {"reply": "…"}
```

Sooquna hides reviews that break its rules. You still see them, marked hidden.

## Built for Sooquna

Sooquna gives the badge to apps that meet all of these, and takes it back when one stops being true:

- rated 4.5 or more, from at least 10 reviews
- installed by at least 50 stores
- in Arabic
- embedded in the admin
- a version released in the last 180 days
- no failing [functions](/docs/apps/functions)

Badged apps show first in the App Store, and merchants can filter by the badge.

## Leaving the App Store

Select **Remove from the App Store**. Stores that installed the app keep it; new stores can install it only from your install link. Listing it again needs a review.

## Switched off by Sooquna

If an app or one version of it harms stores or buyers, Sooquna switches it off:

- **The app**: it stops in every store at once. Its pages, blocks, embeds, functions, checkout extensions, pixels and app proxy stop, its access tokens are revoked, its webhooks stop and its charges end. The listing comes down. If Sooquna switches it back on, each store reconnects it through OAuth.
- **A version**: stores on it move back to the newest released version that is still on, and no store can move to it again.

The reason shows in your partner dashboard. Write to Sooquna's partner support to appeal.

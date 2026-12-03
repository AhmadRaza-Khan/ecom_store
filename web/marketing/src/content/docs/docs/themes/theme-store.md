---
title: Selling in the theme store
description: List a theme in the Sooquna theme store — the requirements, submitting versions, review, prices, revenue share, refunds and updates.
updated: 2026-12-03
---

The theme store lists Sooquna's themes and themes made by approved [partners](/partners). Stores filter by industry, features, catalog size and price, see your preview stores, and install your theme in one click. Paid themes are bought once per store; every update you publish is free to them.

## What a listing needs

In the partner dashboard, **Themes › New theme**:

- a **handle** — lowercase letters, digits and dashes, unique across the store and fixed once created (it's also the theme's library key);
- a **name**, a **tagline** and a description;
- a **price**: free, or 10 to 2,000 QAR;
- up to 5 **industries**, up to 12 **features** and the **catalog size** it suits;
- one or more **presets**, each with a **preview store** that belongs to your organization (a development store works) showing the theme with that preset;
- a **documentation** link and a **support email** (a support page is optional).

A listing stays a draft until Sooquna approves its first version.

## Submitting a version

**Submit version** uploads the theme as a `.zip` with a changelog. Only one version can be in review at a time; **Withdraw** takes it back.

The automated checks run straight away. A version that fails any of them is refused, with the reason for each:

| Check | Passes when |
|---|---|
| Theme check | the [theme check](/docs/best-practices/theme-check) finds no errors |
| theme.json | it has a `name` and a `version` like `1.2.0`, newer than every approved version |
| License | theme.json has a `license`, such as `"commercial"` or an SPDX id like `"MIT"` |
| Templates | `404`, `article`, `blog`, `cart`, `collection`, `index`, `list-collections`, `page`, `password`, `product` and `search` are all there (`.json` or `.liquid`) |
| Arabic | there's a `locales/ar.json` |
| Tracking | the theme loads no analytics or ad scripts itself (merchants add pixels with shoppers' consent) |
| Minified JavaScript | every minified `.js` file has a `//# sourceMappingURL=` |

Two checks only warn, for the reviewer to look at: more than 20 left/right CSS properties (use logical ones like `margin-inline-start` so layouts mirror in Arabic — see [RTL and Arabic](/docs/best-practices/rtl-arabic)) and scripts loaded from other sites.

## Review

A Sooquna reviewer then opens each preset's preview store and checks:

- **Lighthouse mobile performance of 85 or more**;
- **no serious or critical accessibility issues** (axe) — see the [accessibility checklist](/docs/best-practices/accessibility);
- **Arabic copy and the right-to-left layout** read right;
- every preview store works.

An approved version becomes the theme's latest: a draft listing is listed, and stores that have the theme see **Update available**. A rejected version comes back with the reviewer's notes in the dashboard; fix them and submit again (the same version number is fine).

## Prices, revenue share and payouts

Stores pay through a Sooquna invoice. You receive **80%** of each sale's price before tax (unless agreed otherwise), shown under **Sales** in the dashboard. A sale becomes payable 15 days after it, once the store's refund window has passed, and is paid with your monthly partner payout to the bank details on file.

**Refunds:** a store that never published your theme can get its money back within 14 days of buying it. The sale is then reversed and your share isn't paid.

Development stores install paid themes free, so you can build stores for clients; the client's store buys a license before publishing it.

## Updates

Stores update from **Update available** on their Themes page. They get a new copy of the theme on your latest version, unpublished; their settings and template JSON are kept. Where a merchant edited a code file you also changed, the copy takes your version and the merchant is told which files, so keep breaking changes to settings and section schemas to a minimum.

## Reviews and support

Stores that installed your theme can rate it and write a review; reply from the listing in the dashboard. Answer support requests at the email on your listing. Sooquna can delist a theme that breaks stores or the partner agreement; stores that have it keep it and its updates.

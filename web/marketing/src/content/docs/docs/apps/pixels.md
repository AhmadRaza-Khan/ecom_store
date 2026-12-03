---
title: Pixels
description: Send a store's customer events to your app's analytics or ad platform — pixel code that runs in Sooquna's customer events sandbox, the events, consent, settings and limits.
updated: 2026-12-03
---

A pixel gets the store's customer events (a page view, an item added to the cart, a checkout started, a purchase) and sends them where your app needs them. It runs in the same sandbox as the merchant's own [custom pixels](/help/marketing/tracking#custom-pixels): a hidden frame with no access to the store's pages, cookies or checkout. It gets events only when the buyer's consent allows it.

## The files

```text
extensions/
  pixels/
    my-tracker/
      pixel.js       the code
      pixel.json     what it is, its settings and the consent it needs
```

`pixel.json`:

```json
{
  "name": "Acme Analytics",
  "description": "Sends page views and purchases to Acme.",
  "default_on": true,
  "purposes": ["analytics"],
  "settings": [
    { "type": "text", "id": "account_id", "label": "Acme account ID" }
  ]
}
```

| Field | |
|---|---|
| `purposes` | the consent it needs: `"analytics"`, `"marketing"` or both. It gets events only when the buyer allows all of them |
| `settings` | settings the merchant fills in, such as an account ID. The pixel reads them as `settings` |
| `default_on` | on as soon as the store installs the app |
| `name`, `description` | what the merchant sees under **Apps › Installed apps › Pixels** |

A version has at most 5 pixels.

## The code

`pixel.js` runs once, with three values:

```js
analytics.subscribe("checkout_completed", (event) => {
  const d = event.data;
  fetch("https://collect.acme.example/purchase", {
    method: "POST",
    keepalive: true,
    body: JSON.stringify({ account: settings.account_id, order: d.order_id, value: d.value, currency: d.currency, at: event.timestamp }),
  });
});

analytics.subscribe("all_events", (event) => {
  // every event
});
```

| | |
|---|---|
| `analytics.subscribe(name, fn)` | calls `fn` for each event called `name`, or every event with `all_events` |
| `settings` | the pixel's settings as the merchant set them |
| `init` | `{ shop, app }`: the store's ID and your app's handle |

The pixel can make https requests and load https scripts and images. It can't reach the store's pages, cookies or storage.

## Events

Each event has `name`, `id`, `timestamp`, `data` and `context { url, title, referrer }`.

| Event | Where | `data` |
|---|---|---|
| `page_viewed` | every storefront page | |
| `product_viewed` | product pages | `product_id`, `variant_id`, `value`, `currency` |
| `collection_viewed` | collection pages | `collection_id` |
| `search_submitted` | search | `query` |
| `product_added_to_cart` | adding to the cart | `product_id`, `variant_id`, `quantity`, `value`, `currency` |
| `checkout_started` | checkout | `value`, `currency`, `item_count` |
| `checkout_completed` | the thank-you page, once per order | `order_id`, `value`, `currency`, `item_count` |

Amounts are integers in minor units. On checkout pages `context.url` is the step (`/checkout`, `/checkout/thank-you`), never the checkout's own address, which holds its secret token.

## Consent

Where the store asks visitors for consent, a pixel gets events only once the visitor allows its `purposes`. On checkout, a buyer who made no choice counts as declining, unless the store doesn't ask for consent at all.

## Limits and checks

| | |
|---|---|
| `pixel.js` | 32 KB, UTF-8 |
| Pixels in a version | 5 |

A version is refused when a pixel misses a file, is over its size or names no valid purpose. Turning a pixel off or changing its settings takes effect on the next page.

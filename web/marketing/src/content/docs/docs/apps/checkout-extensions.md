---
title: Checkout extensions
description: Add your app's content to checkout, the thank-you page and the order status page — JavaScript that runs in a Web Worker and draws Sooquna's components. Targets, components, the API, calling your backend with a session token, and limits.
updated: 2026-12-03
---

A checkout extension shows your app's content in checkout: a gift note, a delivery instruction, an offer, a survey on the thank-you page. Its JavaScript runs in a **Web Worker**, away from the page. It never sees the page: it describes what to show with Sooquna's components, and Sooquna draws them in the checkout's own style. It can't read card details, the buyer's typing or anything else on the page, so checkout keeps its card security as it is.

## The files

Each extension is a folder in the app's version:

```text
extensions/
  checkout_ui/
    gift-note/
      extension.js      the code
      extension.json    what it is and its settings
```

`extension.json`:

```json
{
  "name": "Gift note",
  "target": "checkout.shipping_options.after",
  "description": "Lets buyers add a note for the gift wrap.",
  "default_on": true,
  "network_access": false,
  "settings": [
    { "type": "text", "id": "heading", "label": "Heading", "default": "Add a gift note" }
  ]
}
```

| Field | |
|---|---|
| `target` | where it shows (see below) |
| `name`, `description` | what the merchant sees under **Apps › Installed apps › Checkout extensions** |
| `settings` | settings the merchant fills in, in the same format as [block settings](/docs/architecture/blocks). The extension reads them as `api.settings` |
| `default_on` | on as soon as the store installs the app. Otherwise the merchant turns it on |
| `network_access` | the extension calls your app's backend (see [Calling your backend](#calling-your-backend)) |

A version has at most 10 checkout extensions.

## Targets

| Target | Shows |
|---|---|
| `checkout.contact.before` | at the top of checkout, above the contact details |
| `checkout.shipping_options.after` | below the delivery options |
| `checkout.summary` | in the order summary, below the totals |
| `thank_you` | on the thank-you page, above the order details |
| `order_status` | on the order status page, above the shipments |

## The code

```js
sooquna.extend((api) => {
  const { Banner, BlockStack, TextField, Button, Text } = sooquna.ui;
  const saved = api.data.checkout.attributes.gift_note;
  return [
    BlockStack({ gap: "tight" },
      Text({ emphasis: "bold" }, api.settings.heading),
      TextField({ label: "Note", value: api.state.note ?? saved ?? "", maxLength: 200,
        onInput: (v) => { api.state.note = v; } }),
      Button({ onPress: () => api.setAttribute("gift_note", api.state.note) }, "Save note"),
      saved && Banner({ status: "success" }, "Your note is saved."),
    ),
  ];
});
```

`sooquna.extend` takes a function that returns what to show. Sooquna calls it again when the checkout changes (the buyer picks a delivery option, a discount applies) and after each of your handlers runs. Keep what the buyer typed in `api.state`, which lasts while the page is open. Call `api.update()` to draw again after something your code waited for.

## Components

Each component is `sooquna.ui.Name(props, ...children)`. Children are components or text. Event handlers are functions; they get the new value.

| Component | Props |
|---|---|
| `BlockStack` | `gap`: `none`, `tight`, `base`, `loose` |
| `InlineStack` | `gap`, `align`: `start`, `center`, `end`, `space-between` |
| `Heading` | text children |
| `Text` | `size`: `small`, `base`, `large`; `emphasis`: `bold`; `appearance`: `subdued`, `critical`, `success` |
| `Banner` | `status`: `info`, `success`, `warning`, `critical`; `title` |
| `Image` | `source` (https, or a path under `/cdn/`), `alt`, `width`, `fit`: `cover` |
| `Divider` | |
| `Link` | `to`: an https address or a path on the store. Opens in a new tab |
| `Button` | `kind`: `primary`, `secondary`, `plain`; `onPress`, `disabled`, `loading`, `accessibilityLabel` |
| `Checkbox` | `label`, `checked`, `onChange(checked)`, `disabled` |
| `TextField` | `label`, `value`, `type`: `text`, `email`, `number`, `tel`; `multiline`, `maxLength`, `required`, `error`, `onInput(value)`, `onChange(value)` |
| `Select` | `label`, `value`, `options`: `[{ value, label }]`, `onChange(value)` |
| `ProductOffer` | `variantId`, `title`, `price`, `compareAtPrice`, `image`, `buttonLabel`, `quantity`, `onAdd({ ok, error })`. Its button adds the item to the checkout |

Anything else isn't drawn. At most 500 components show at once, and an extension that draws more than 60 times a second is stopped.

## The API

| | |
|---|---|
| `api.data` | the checkout, or the order on the thank-you and order status pages (below) |
| `api.settings` | the extension's settings as the merchant set them |
| `api.target`, `api.locale` | where it shows; the buyer's language (`en`, `ar`, …) |
| `api.state` | an object of your own that lasts while the page is open |
| `api.update()` | draw again |
| `api.formatMoney(amount)` | `2000` → `QAR 20.00`, in the buyer's language |
| `api.setAttribute(key, value)` | saves a checkout attribute (`null` removes it). The order gets the checkout's attributes, and the merchant sees them on it. Returns a promise |
| `api.addLine(variantId, quantity)` | adds an item to the checkout. Refused if it can't be sold. Returns a promise |
| `api.fetch(path, options)` | calls your backend, with `network_access` (below) |

`setAttribute` and `addLine` work on checkout only, not after the order is placed. A checkout has at most 50 attributes, with names up to 100 characters and values up to 1,000.

### What `api.data` holds

**Amounts are integers in minor units** of the store's currency: `1250` is 12.50.

```text
shop { handle name }
locale
checkout {                                    checkout and thank-you pages
  status currency item_count requires_shipping
  lines { id quantity title variant_title product_id variant_id sku image unit_price total properties requires_shipping }
  subtotal discount_total shipping_total tax total discount_codes
  delivery_method shipping { handle title price }
  delivery_address { country_code province_code city zip }
  attributes buyer { signed_in }
}
order { id name }                             thank-you page
order {                                       order status page
  id name currency item_count lines { … } subtotal shipping_total tax total
  financial_status fulfillment_status cancelled delivery_method attributes processed_at
}
```

There's no email, phone, name or street address. When your app needs them, your backend reads the order through the [Admin API](/docs/api), with the scopes the merchant approved.

## Calling your backend

With `"network_access": true` and an [`[app_proxy]`](/docs/apps/extensions#app-proxy) in the manifest, `api.fetch` sends a request to your app proxy's URL plus the path:

```js
const res = await api.fetch("/offers?cart=" + api.data.checkout.item_count, { method: "GET" });
if (res.ok) {
  api.state.offer = await res.json();
  api.update();
}
```

Sooquna sends it from its servers with an `Authorization: Bearer <session token>` header. The token is a JWT signed with your app's client secret (HS256), valid for a minute:

| Claim | |
|---|---|
| `aud` | your app's client ID |
| `store_id`, `store`, `dest` | the store |
| `sub` | the signed-in customer's ID, or empty |
| `checkout_id` or `order_id` | the page's checkout or order |
| `extension` | the extension's handle |
| `exp`, `nbf`, `iat`, `jti` | when it's valid; its ID |

Check the signature, `aud` and `exp` before you answer. The buyer's cookies never reach you. Requests and answers are text up to 64 KB and 256 KB, and a store's extensions make at most 300 calls a minute. Your backend must answer within 10 seconds.

## No page, no network

An extension runs in a worker served with `default-src 'none'; script-src 'self'`. Before your code loads, Sooquna also removes `fetch`, `XMLHttpRequest`, `WebSocket`, `EventSource`, `indexedDB`, `caches`, `importScripts`, nested workers and `WebAssembly`, and `eval` doesn't run. There's no `document` or `window`. What the extension asks for (an attribute, an item, a backend call) is checked and done by Sooquna. An uploaded extension that names `document`, `window`, storage or `eval` gets a warning: it fails in checkout.

## Limits and checks

| | |
|---|---|
| `extension.js` | 64 KB, UTF-8 |
| Checkout extensions in a version | 10 |
| Components drawn at once | 500 |

A version is refused when an extension misses a file, names an unknown target, is over its size, or asks for `network_access` without an app proxy. An extension that never calls `sooquna.extend` gets a warning.

See also [Pixels](/docs/apps/pixels) for customer events, and [Functions](/docs/apps/functions) to change prices, delivery and payment options and checkout rules.

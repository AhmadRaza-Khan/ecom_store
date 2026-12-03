---
title: App extensions
description: What an app adds to a store — app blocks merchants place in their theme, app embeds on every page, pages inside the Sooquna admin with session tokens and App Bridge, and the app proxy on the store's own domain.
updated: 2026-12-03
---

An app version can add to the stores that run it, with no theme code to edit by hand. To change checkout itself (discounts, delivery and payment options, checkout rules), see [Functions](/docs/apps/functions); to add your content to checkout's pages, see [Checkout extensions](/docs/apps/checkout-extensions); for customer events, see [Pixels](/docs/apps/pixels). Each kind of extension is declared in the app's [manifest or extensions folder](/docs/apps/building-apps#the-manifest).

## App blocks

An app block is a Liquid file in `extensions/theme/blocks/`, with a schema like any [theme block](/docs/architecture/blocks):

```liquid
<div class="rp-stars" {{ block.sooquna_attributes }}>
  {{ block.settings.heading }} {{ closest.product.metafields.reviews.rating.value }}
</div>
<script src="{{ 'stars.js' | asset_url }}" defer></script>

{% schema %}
{
  "name": "Star rating",
  "settings": [
    { "type": "text", "id": "heading", "label": "Heading", "default": "Rated" }
  ]
}
{% endschema %}
```

Merchants add it in the theme editor to any section that accepts app blocks, and set its settings there. In a theme, a section accepts them by listing `@app` among its blocks:

```json
"blocks": [{ "type": "@theme" }, { "type": "@app" }]
```

All of Sooquna's themes accept app blocks in the product page's main section and in the **Apps** section, which can go on any page. In the template, the block's type is `@app/<app handle>/<block handle>`, and `{% content_for 'blocks' %}` renders it like any other block.

- `asset_url` in an app's Liquid points at the app's own `extensions/theme/assets/`, served from the store's domain at `/cdn/apps/<version>/assets/…` and cached for good (a new version has a new URL).
- The block renders with the version the store runs. A release changes it everywhere at once.
- If the store uninstalls the app, its blocks stay in the theme but render nothing (the theme editor marks them). Installing the app again brings them back.

## App embeds

An app embed is a Liquid file in `extensions/theme/embeds/`. It isn't placed: it goes on every page while the merchant has it on, before `</head>` or before `</body>`.

```liquid
<script src="{{ 'chat.js' | asset_url }}" data-color="{{ block.settings.color }}" defer></script>

{% schema %}
{
  "name": "Chat bubble",
  "target": "body",
  "default_on": true,
  "settings": [
    { "type": "color", "id": "color", "label": "Bubble color", "default": "#0f766e" }
  ]
}
{% endschema %}
```

`target` is `head` or `body`. With `default_on`, the embed is on as soon as the store installs the app. Merchants switch embeds on and off, and set their settings, under **Apps › Installed apps › App embeds**.

Keep embeds light: they load on every page. Scripts should be `defer` or `async`, and all of an app's JavaScript together must stay under 200 KB.

## Pages in the admin

With `embedded = true`, the app's pages open inside the Sooquna admin, in a frame, with the app's name in the sidebar under **Apps**. Each `[[admin.links]]` in the manifest adds a link to a path on your `app_url`.

Sooquna loads the page with these query parameters:

| Parameter | Value |
|---|---|
| `shop` | the store's handle |
| `store_id` | the store's ID |
| `embedded` | `1` |
| `id_token` | a session token |

### Session tokens

A session token is a JWT signed with HS256 and your **client secret**. It lasts one minute. Check the signature, `exp` and `nbf`, and that `aud` is your client ID, before trusting it:

| Claim | Value |
|---|---|
| `iss` | the store's admin, `https://admin.sooquna.com/store/<handle>` |
| `dest` | the store's address |
| `aud` | your client ID |
| `sub` | the staff member's ID |
| `store_id`, `store` | the store's ID and handle |
| `exp`, `nbf`, `iat`, `jti` | expiry, not before, issued at, a unique ID |

Use the token to know which store and staff member a request comes from. Your server then calls the Admin API with that store's access token. Don't use cookies for this: browsers block third-party cookies in frames.

### App Bridge

Load App Bridge from the admin to talk to it:

```html
<script src="https://admin.sooquna.com/app-bridge.js"></script>
<script>
  const res = await sooquna.fetch("/api/reviews");    // fetch with a fresh session token as Authorization: Bearer
  const token = await sooquna.idToken();               // or get a token yourself
  sooquna.toast("Saved");                              // a message in the admin
  sooquna.toast("Couldn't save", { error: true });
  sooquna.navigate("/settings");                       // your own page: kept in the admin's address
  sooquna.navigate({ admin: "/orders" });              // an admin page
  sooquna.resize();                                    // fit the frame to your page (also automatic)
</script>
```

App Bridge talks to the admin with `postMessage`. The admin answers only your app's origin, in its own frame.

## App proxy

An app proxy serves your pages from the store's own domain: with `subpath = "reviews-plus"`, `https://<store>/apps/reviews-plus/…` is fetched from your `app_proxy.url` plus the rest of the path. Use it for pages and JSON your storefront scripts need from your app.

Sooquna adds these query parameters (any the buyer sent with the same names are dropped):

| Parameter | Value |
|---|---|
| `shop`, `store_id` | the store's handle and ID |
| `path_prefix` | `/apps/<subpath>` |
| `timestamp` | Unix seconds |
| `logged_in_customer_id` | the signed-in customer's ID, or empty |
| `signature` | see below |

`signature` is the hex HMAC-SHA256, with your client secret, of the other parameters sorted by name, each written as `name=value` (several values joined with commas), with no separator between them. Check it and the timestamp (allow 5 minutes):

```js
import crypto from "node:crypto";

function verifyProxy(query, secret) {
  const { signature, ...rest } = query;
  const message = Object.keys(rest).sort()
    .map((k) => `${k}=${[].concat(rest[k]).join(",")}`).join("");
  const digest = crypto.createHmac("sha256", secret).update(message).digest("hex");
  const fresh = Math.abs(Date.now() / 1000 - Number(rest.timestamp)) < 300;
  return fresh && crypto.timingSafeEqual(Buffer.from(digest), Buffer.from(signature));
}
```

What passes through:

- Methods: `GET`, `POST`, `PUT`, `PATCH`, `DELETE` and `HEAD`, with bodies up to 5 MB.
- Request headers: `Accept`, `Accept-Language`, `Content-Type`, `User-Agent` and the cache validators, plus `X-Forwarded-Host` and `X-Sooquna-Shop`. **Cookies never reach your app.**
- Response headers: `Content-Type`, `Cache-Control`, `ETag`, `Last-Modified`, `Content-Language`, and `Location` when it's a path on the store or an https address. **Set-Cookie is dropped.**
- Your app has 10 seconds to answer. A store makes at most 600 proxy requests a minute.

Your pages run sandboxed (`Content-Security-Policy: sandbox`), so their scripts can't act as the store. They can't read its storage or use the buyer's cart. To change the cart, link to the store's pages or use the [Cart API](/docs/storefront/cart-api) from an app block.

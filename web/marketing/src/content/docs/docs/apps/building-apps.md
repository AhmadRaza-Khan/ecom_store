---
title: Building apps
description: Make a Sooquna app that any store can install — the partner app, the sooquna.app.toml manifest, OAuth install, versions and their automated checks, releases and updates, webhooks and privacy requests.
updated: 2026-12-03
---

An app adds to many stores at once: it reads and changes their data through the [Admin API](/docs/api), hears about changes through webhooks, and can add pages to the admin, blocks and embeds to the storefront, pages under the store's own domain, [functions](/docs/apps/functions) that change checkout, [checkout extensions](/docs/apps/checkout-extensions) that add to checkout's pages, and [pixels](/docs/apps/pixels) that get customer events. A store installs it with one click and approves the access it asks for.

Apps are made by [partners](/partners). To build one you need an approved partner organization.

## Create the app

In the partner dashboard, **Connected apps › New app**:

- a **name**, a **developer email** and the app's **URL**;
- a **handle**: lowercase letters, digits and hyphens, unique across Sooquna. Themes refer to the app's blocks by it (`@app/<handle>/<block>`), so it can't change later. Left empty, it comes from the name;
- **redirect URLs**: where Sooquna sends the merchant back after they approve the install;
- the **access** it needs, such as `read_products` or `write_orders`;
- **who can install it**: anyone with the install link, or **one store** only (a custom app for a client: give that store's handle).

You get a **client ID** and a **client secret**. The secret is shown once; keep it on your server. It signs session tokens, webhooks and app proxy requests, and exchanges install codes for access tokens.

## The install

The install link (on the dashboard) opens the merchant's admin with your app's name and the access it asks for. When they approve:

1. Sooquna sends the browser to your redirect URL with `code`, `store`, `store_id` and your `state`.
2. Your server exchanges the code within 10 minutes: `POST https://api.sooquna.com/admin/oauth/access_token` with `client_id`, `client_secret` and `code` (JSON). The answer has the store's `access_token` and the `scope` it was granted.
3. Call the Admin API with `X-Sooquna-Access-Token`.

Codes work once. A merchant who uninstalls revokes the token at once.

## The manifest

Everything else about the app lives in `sooquna.app.toml`, next to its extensions:

```toml
name = "Reviews Plus"
handle = "reviews-plus"
version = "1.2.0"                 # raise it for every version
app_url = "https://app.example.com"
redirect_urls = ["https://app.example.com/auth/callback"]
scopes = ["read_products", "write_products"]
api_version = "2026-10"
embedded = true                   # pages open inside the Sooquna admin

[webhooks]
api_version = "2026-10"

  [[webhooks.subscriptions]]
  topics = ["products/update", "orders/create"]
  uri = "https://app.example.com/webhooks"

  [webhooks.privacy]
  shop_redact_url = "https://app.example.com/webhooks/shop-redact"

[app_proxy]
url = "https://app.example.com/proxy"
subpath = "reviews-plus"          # served at https://<store>/apps/reviews-plus

[[admin.links]]
label = "Settings"
path = "/settings"
```

A version is the manifest plus its `extensions/` folder:

```text
sooquna.app.toml
extensions/
  theme/
    blocks/    stars.liquid …     app blocks (see App extensions)
    embeds/    chat.liquid …      app embeds
    assets/    app.js, app.css …
    locales/   en.default.json …
  functions/
    vip-discount/
      function.wasm  function.json  input.graphql    checkout functions (see Functions)
  checkout_ui/
    gift-note/
      extension.js  extension.json                   checkout extensions (see Checkout extensions)
  pixels/
    my-tracker/
      pixel.js  pixel.json                           pixels (see Pixels)
```

## The CLI

The [`sooquna` CLI](/docs/themes/cli) builds and uploads apps too. Sign in with `sooquna login`, then:

```bash
sooquna app init reviews-plus --name "Reviews Plus" --handle reviews-plus
cd reviews-plus
sooquna app deploy --message "Star colors"           # upload a version
sooquna app deploy --release                          # upload and release at once
sooquna app versions
sooquna app release 1.2.0
```

The CLI finds the app by the manifest's `handle` in your partner organization. If you're in more than one, give `--org` or set `SOOQUNA_ORG`. You can also upload a zip in the dashboard: **Connected apps › Versions**.

## Automated checks

Every version is checked as it's uploaded. A version that fails any check is refused, with the reason for each; warnings don't stop it.

| Check | Passes when |
|---|---|
| Files | the zip has only the manifest, `extensions/theme/{blocks,embeds,assets,locales}/…`, `extensions/functions/<handle>/…`, `extensions/checkout_ui/<handle>/…` and `extensions/pixels/<handle>/…`, at most 10 MB in all and 2 MB a file |
| Manifest | it parses; it has a name, the app's handle, a `version` like `1.2.0` newer than every earlier one, https addresses and known scopes. More than 8 write scopes is a warning |
| Webhooks | every topic exists and every address is https. No `shop_redact_url` is a warning |
| App proxy | the URL is https and the subpath is free (not `cart`, `checkout`, `account`, or a path Sooquna uses under `/apps/` such as `wishlist` or `reviews`) |
| Admin | at most 5 links, each a path on your app. Links without `embedded = true` open in a new tab (a warning) |
| Theme extension | every Liquid file parses and has a valid schema; embeds say `"target": "head"` or `"body"` |
| Performance | at most 30 blocks and 10 embeds; Liquid files up to 100 KB; all theme JavaScript assets together up to 200 KB |
| Functions | each has its three files, a known target and an input query the target can answer; the module is a WASI command and finishes on a sample cart. A slow run or an answer that doesn't fit is a warning ([Functions](/docs/apps/functions#checks-on-upload)) |
| Checkout UI | each has both files, a known target and `extension.js` up to 64 KB; `network_access` needs an app proxy. Using the page, storage or `eval` is a warning ([Checkout extensions](/docs/apps/checkout-extensions#limits-and-checks)) |
| Pixels | each has both files, `pixel.js` up to 32 KB and its `purposes` ([Pixels](/docs/apps/pixels#limits-and-checks)) |
| Secrets | no API keys, private keys or tokens in the files |

## Releases and updates

A version stays unreleased until you **release** it (or deploy with `--release`). Releasing makes it the app's current version. Its name, URL, redirect URLs and access become the app's, and every store that installed the app moves to it, unless the version asks for access a store hasn't approved:

- **Same or less access**: the store moves to the new version straight away. Its manifest webhooks change to match.
- **More access**: the store keeps the version it runs. The merchant sees **Update waiting** under **Apps › Installed apps** with the new access, and the update runs once they approve it.

New installs always get the current version. Versions can't be changed or deleted: to fix one, release a newer one.

## Webhooks

The manifest's subscriptions are made for each store when it installs or moves to a version, and kept in step with later versions. Subscriptions your app makes through the [webhooks API](/docs/api/admin/webhooks) are its own and stay as they are.

Deliveries are signed with your client secret: `X-Sooquna-Hmac-Sha256` is the base64 HMAC-SHA256 of the raw body. Check it before trusting a delivery.

`app/uninstalled` arrives when a merchant uninstalls the app. **48 hours** later, `shop/redact` goes to `webhooks.privacy.shop_redact_url` with the store's `store_id` and `store_handle`: delete what you hold about the store. If the store installs the app again within those 48 hours, it isn't sent.

## Who can install it

- **Anyone with the link** (the default): the install link works for any store.
- **One store**: only the store you named can install it. Use it for work for one client.

Listing in the public App Store, with review, ratings and paid plans, comes later.

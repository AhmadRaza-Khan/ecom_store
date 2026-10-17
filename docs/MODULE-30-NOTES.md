# Module 30: public Admin API, Storefront API, custom apps, webhooks (build notes)

## Decisions

- **One implementation, two surfaces.** The public Admin API (`/admin/api/{version}/...`) mounts
  the same store handlers as the internal API (`/admin/v1/stores/{id}/...`) through a filtered
  `authz.Router`. A route is public when its path is in the version's resource allowlist, its
  declared permission is grantable by an API scope, and it needs no step-up. Every request is
  checked by the same `authz.Require` against the token's permissions (scopes → permissions), so
  "read_products can't write products or read orders" holds by construction and is tested per
  scope.
- **Versions** are dated (`2026-10`). Each is supported 12 months; inside the last 3 months the
  response carries `Deprecation`, `Sunset` and `Link` headers. Unknown versions get 404 with the
  supported list. `X-Sooquna-API-Version` echoes the version served.
- **Contract.** The version's OpenAPI 3.1 document is generated from the route registry plus the
  scope catalog (`GET /admin/api/{version}/openapi.json`); `api/public-admin-2026-10.json` is the
  committed snapshot, and a test fails when the surface changes without updating it.
- **Auth.** Admin API tokens `sooquna_at_` + 40 random characters (SHA-256 at rest, last 4 kept),
  sent as `X-Sooquna-Access-Token` or `Authorization: Bearer`. Storefront tokens `sooquna_sf_`
  (public, per store). Custom apps get their token in admin (shown once); partner apps get theirs
  through the OAuth authorization-code install (merchant consents in admin; the partner backend
  exchanges the code at `POST /admin/oauth/access_token` with its client secret).
- **Rate limit.** Leaky bucket per app per store: bucket 40, leak = the plan's `api_rate_per_sec`
  (2/4/10/20). `X-RateLimit-Limit/Remaining/Reset`, `Retry-After` on 429.
- **Webhooks.** A bus subscriber maps domain events to topics, and for each active subscription
  builds the payload by reading the resource through the public API as that app (same shape as
  GET, same scope rules), then queues one delivery job on the `webhooks` queue. Deliveries: HMAC
  SHA-256 (base64) of the raw body with the app's client secret (the store's own webhooks: the store's
  signing key, one per store in `webhook_signing_keys`, shown under the webhook list and rotatable), 5s timeout, SSRF-safe client (resolved
  address checked at connect), 19 retries over ~48h, per-endpoint concurrency 10, circuit breaker,
  disable after 48h of continuous failure and email the owner and the developer. Delivery log in
  daily partitions, 30 days.
- **Bulk operations**: async JSONL export of a resource to storage, signed download URL.
- **Storefront API** (`/api/storefront/{version}/...`, served on the API host and on every store
  domain). The storefront token picks the store; on a store's own domain it must be that store's.
  Open CORS (the token is public), no redirects or password page, rate limited 240/min per token
  and IP. Shop and localization; published products only (status active and on the online store),
  with live availability and tracked quantities; collections; search (Meilisearch, database
  fallback); menus; pages. Content follows `?locale=` or `Accept-Language` among the store's
  published languages, including option names and values. Carts reuse the checkout cart engine
  (same pricing, discounts, stock caps); writes to an unknown cart are 404, never a new cart.
  `checkout_url` is `{store}/cart/c/{token}`, which sets the cart cookie and opens the hosted
  checkout. Customers: `POST /customer` (sign up), `POST /customer/token` (sign in, returns a
  customer access token = a customer session), `GET /customer`, `GET /customer/orders`,
  `DELETE /customer/token`. A cart made with `X-Sooquna-Customer-Access-Token` belongs to that
  customer (merged with their saved cart, like signing in on the storefront).
- **Admin UI.** Settings › Apps and API: custom apps (scope picker per resource, API version,
  tokens shown once, storefront tokens, revoke/rotate, client secret reveal/rotate, 30-day usage,
  webhooks with delivery log, resend and test sends, uninstall). Settings › Notifications: the
  store's own webhooks, with "Your webhooks will be signed with …" (the key, copy, rotate) under the list. Partner dashboard › Connected apps. The install
  link `/apps/install?client_id=…` lets the merchant choose a store, then consent at
  `/store/{handle}/settings/apps/install`.

## Verifying webhooks

Every delivery carries `X-Sooquna-Topic`, `X-Sooquna-Webhook-Id` (the same across retries: use it
to de-duplicate), `X-Sooquna-Event-Id`, `X-Sooquna-Store-Domain`, `X-Sooquna-Store-Id`,
`X-Sooquna-Api-Version`, `X-Sooquna-Triggered-At` and `X-Sooquna-Hmac-Sha256`. Compute the HMAC over the raw body before parsing it, and compare in
constant time:

```js
// Node
const crypto = require("node:crypto");
function verified(rawBody, header, secret) {
  const digest = crypto.createHmac("sha256", secret).update(rawBody).digest();
  const given = Buffer.from(header || "", "base64");
  return given.length === digest.length && crypto.timingSafeEqual(digest, given);
}
```

```php
// PHP
$digest = base64_encode(hash_hmac('sha256', file_get_contents('php://input'), $secret, true));
$ok = hash_equals($digest, $_SERVER['HTTP_X_SOOQUNA_HMAC_SHA256'] ?? '');
```

```python
# Python
import base64, hashlib, hmac
digest = base64.b64encode(hmac.new(secret.encode(), raw_body, hashlib.sha256).digest()).decode()
ok = hmac.compare_digest(digest, request.headers.get("X-Sooquna-Hmac-Sha256", ""))
```

Answer with a 2xx within 5 seconds and do the work afterwards; anything else is retried.

## Not in this module

GraphQL (spec: phase 2), official SDKs (phase 1.5), a public docs site (33 hosts the generated
reference).

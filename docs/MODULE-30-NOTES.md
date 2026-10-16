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
  SHA-256 (base64) of the raw body with the app's secret, 5s timeout, SSRF-safe client (resolved
  address checked at connect), 19 retries over ~48h, per-endpoint concurrency 10, circuit breaker,
  disable after 48h of continuous failure and email the owner and the developer. Delivery log in
  daily partitions, 30 days.
- **Bulk operations**: async JSONL export of a resource to storage, signed download URL.
- **Storefront API** (`/api/storefront/{version}/...` on the store's domain): shop and
  localization, products, collections, search, menus, pages, cart (create/read/lines) with
  checkout URL, customer login and account (customer access token).

## Not in this module

GraphQL (spec: phase 2), official SDKs (phase 1.5), a public docs site (33 hosts the generated
reference).

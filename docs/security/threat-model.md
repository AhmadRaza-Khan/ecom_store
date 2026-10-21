# Threat model

Spec 34 §1. Each threat, the design response, and where it is implemented and tested. Review this
when a module adds a new trust boundary (new public endpoint, new kind of upload, new outbound fetch,
new third party).

| # | Threat | Response | Implemented | Verified |
|---|---|---|---|---|
| T1 | Cross-tenant data leak | Every tenant table has RLS FORCE keyed on `app.store_id`; the app connects as `sooquna_app` (no BYPASSRLS) and reaches data only through `TenantTx`; platform-wide work uses `sooquna_platform` explicitly | `internal/platform/db`, migrations | `TestTenantIsolation` (every tenant table), `migrate lint-rls` in CI, Semgrep `tenant-query-on-raw-pool` |
| T2 | Merchant account takeover | Passkeys, password + TOTP, step-up (fresh second factor) for payments, staff, apps, store export/delete/transfer; refresh-token rotation; breached-password check; login throttling; Turnstile on sign-in/up | `internal/auth`, `identity`, `oauth`, `authz.StepUp` | auth and identity tests |
| T3 | Malicious theme code | Stores on a separate registrable domain (`sooquna.store`, PSL entry: launch-gate.md); admin CSP forbids inline scripts; editor previews in iframes; Liquid render budget; checkout renders our own templates (no theme or app JS) | `internal/render`, `internal/checkout`, Caddyfile | `TestCheckoutScriptInventory`, render tests |
| T4 | Payment fraud, card testing | Card data only on the provider's hosted page/fields; velocity limits on checkout completion (per checkout, per IP); Turnstile on accounts; provider-side risk | `internal/checkout/web.go`, `internal/payments` | `TestCheckoutCompleteVelocity` |
| T5 | Certificate or domain abuse | On-demand TLS only for hosts a live store serves (`/internal/domain-check`); TXT proof for hosts served elsewhere; trust-team domain blocklist | `internal/domains`, Caddyfile `on_demand_tls` | domains tests |
| T6 | SSRF (webhooks, image import, feeds) | One safe HTTP client: DNS resolved and checked at connect time (custom dialer), private/link-local/metadata ranges refused, no redirects into them, timeouts and size caps | `internal/platform/netsafe` | netsafe tests, `mediaproc` import tests |
| T7 | Phishing and counterfeit stores | Signup keyword screening, repeat-offender flags, keyword scans of live stores, Google Safe Browsing lookup of newly connected domains; trust & safety queue in the ops console | `internal/controls` | controls tests |
| T8 | Secrets leakage | AES-256-GCM envelope encryption of credentials; log and trace scrubbing; gitleaks in CI; exports exclude credentials | `platform/crypto`, `platform/otel/scrub.go`, `storeexport` | crypto tests, `TestStoreExport`, gitleaks |
| T9 | Supply chain | Pinned module versions, govulncheck, `npm audit`, Dependabot, SBOM + provenance and cosign signatures on images, distroless images | `.github/workflows` | CI |
| T10 | DoS, noisy neighbour | Cloudflare in front of platform hosts; per-app, per-store and per-IP rate limits; render time budget; server timeouts; container memory limits | `platform/ratelimit`, `render`, compose | rate-limit tests |
| T11 | Insider or ops abuse | Separate ops realm with hardware keys, audited and time-boxed impersonation (spec 31); store audit log is append-only | `internal/ops`, `audit` | ops tests |
| T12 | Inbound webhook spoofing | Signature verification per provider; deduplication by `(provider, event_id)`; payment state changes are idempotent transitions; SMTP2GO webhook token | `internal/payments/handler.go`, `notify` | payments tests |

## Trust boundaries

```
browser ──TLS──> Cloudflare ──TLS──> Caddy ──> api / storefront (127.0.0.1)
                 (platform hosts)    │          │
merchant domains, *.sooquna.store ───┘          ├──> Postgres (VPC, TLS, RLS)
                                                ├──> Valkey, Meilisearch (localhost only)
                                                ├──> R2 (signed URLs)
                                                └──> payment providers, couriers, SMTP2GO, Meta (outbound, netsafe for merchant-supplied URLs)
```

Merchant-controlled code (Liquid themes, custom pixels in a sandboxed frame) runs only on store
domains, never on `sooquna.com` hosts and never on the checkout.

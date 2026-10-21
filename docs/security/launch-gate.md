# Launch gate (spec 34 §7)

Status on 2026-10-21. "Owner" items need an account or a decision only the business owner has.

| Criterion | Status |
|---|---|
| Isolation, SSRF, XSS, CSRF and authz route coverage suites green in CI | **Done**: `TestTenantIsolation`, netsafe and `mediaproc` import tests, render escaping and `TestLocalization` (sanitized HTML), checkout/auth CSRF tests, `TestRouteCoverage` + Semgrep `handler-without-authz` |
| Restore from backup within RTO | **Done**: drill 2026-10-21, 15 s for the full database vs a 2 h target ([runbooks/restore.md](../runbooks/restore.md)). Offsite encrypted backups: scripts ready, **owner** creates the separate-account bucket and age key |
| `sooquna.store` in the Public Suffix List | **Owner**: see below. Compensating controls in place |
| Penetration test, no open critical/high | **Owner**: commission an external test (scope below) before public launch |

## Public Suffix List: `sooquna.store`

Why: stores are subdomains of `sooquna.store`; on the list, browsers treat each store as its own
site (cookies, storage), as they do for `*.myshopify.com`.

1. Make sure `sooquna.store` is registered for **at least 2 more years** (PSL requirement), with auto-renew.
2. Open a pull request to https://github.com/publicsuffix/list adding, at the end of the PRIVATE section in alphabetical position:
   ```
   // Sooquna : https://sooquna.com
   // Submitted by Ahmad Raza Khan <info@sooquna.com>
   sooquna.store
   ```
   Fill the PR template (organization: Sooquna; reason: merchant stores on subdomains of
   sooquna.store must be isolated from each other in browsers).
3. Add the DNS proof the template asks for: TXT `_psl.sooquna.store` = `https://github.com/publicsuffix/list/pull/<number>`
   (Cloudflare > sooquna.store > DNS, DNS only). Keep it as long as the entry exists.

Compensating controls until it's merged: stores and the platform are separate registrable domains
(`sooquna.store` vs `sooquna.com`), so no store can reach admin or account cookies; every storefront
cookie is host-only (no `Domain` attribute); the checkout and customer sessions are per store host.

## Penetration test scope

- `admin.sooquna.com`, `accounts.sooquna.com`, `api.sooquna.com` (Admin API, partner OAuth, Storefront API)
- a test store on `*.sooquna.store` and a custom domain: storefront, cart, checkout, customer accounts
- theme code editor and visual editor (malicious Liquid/JS), file uploads, webhooks and app installs
- cross-tenant access with two test stores and staff with limited roles
- out of scope: Cloudflare, DigitalOcean, payment providers' hosted pages, denial of service

Provide two stores, an owner and a limited staff account for each, and an app with a token.

## Other owner actions

| Action | Where |
|---|---|
| Turn **off** Email Address Obfuscation (it injects a script the site's CSP blocks, breaking the email links) | Cloudflare > sooquna.com and sooquna.qa > Scrape Shield |
| Minimum TLS version 1.2, all zones | Cloudflare > SSL/TLS > Edge Certificates |
| Two-factor authentication on every provider account | DigitalOcean, Cloudflare, GitHub, Google, SMTP2GO, Hostinger |
| Lifecycle rule: delete `exports/` after 7 days | Cloudflare R2 > `sooquna-private` > Settings |
| Optional: Google Safe Browsing API key (`GOOGLE_SAFE_BROWSING_KEY`) | Google Cloud console |
| SSH over a private network (Tailscale), then close port 22 to the internet | later; today keys only + fail2ban |

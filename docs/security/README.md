# Security and compliance (spec 34)

How Sooquna meets `sooquna-specs/34_security_compliance.txt`: where each control lives, how it's
checked, and what is still open. Keep this table true: a control without a check here isn't done.

| Document | |
|---|---|
| [threat-model.md](threat-model.md) | The 12 threats and their design responses |
| [data-protection.md](data-protection.md) | Roles, records of processing, sub-processors, residency, data subject requests |
| [retention.md](retention.md) | How long each kind of data is kept, and the job that removes it |
| [incident-response.md](incident-response.md) | Security incidents and personal-data breaches (72 h) |
| [vulnerability-management.md](vulnerability-management.md) | Scanning, SLAs, dependency updates, disclosure |
| [pci.md](pci.md) | PCI DSS scope (SAQ A), checkout script inventory |
| [sast-review.md](sast-review.md) | Semgrep rules and the reviewed baseline |
| [launch-gate.md](launch-gate.md) | Spec 34 §7 acceptance criteria: status and what's left |
| [../runbooks/restore.md](../runbooks/restore.md) | Backups, restore drill, restoring production |

## Application controls (§2)

| Control | Where | Checked by |
|---|---|---|
| Strict JSON, body limits | `httpx.DecodeJSON` (size per route), UUID parsing | handler tests |
| Errors never leak internals | `errs.Internal` (cause logged, generic message) | `httpx` tests |
| Liquid autoescape; React escaping | `internal/render`; `dangerouslySetInnerHTML` only with sanitized HTML | Semgrep `react-dangerously-set-inner-html` |
| CSRF | Cookie flows: SameSite=Strict + double-submit (`auth`, checkout header); bearer APIs exempt | `TestCheckoutFlow`, auth tests |
| CORS | `httpx/cors.go`: admin API only for the admin origin; Storefront API per store domain | storefront API tests |
| Security headers | Admin/API/accounts: `Caddyfile (security_headers)` + admin CSP; accounts and checkout set nonce/hash CSPs in Go; website CSP generated per build | ZAP baseline (weekly), `curl -I` |
| TLS 1.2+ | Caddy: 1.2+ by default. Cloudflare: SSL/TLS > Edge Certificates > Minimum TLS Version = 1.2 on every zone (owner action, launch-gate.md) | SSL Labs |
| Secrets encryption | AES-256-GCM keyring (`platform/crypto`), `ENCRYPTION_KEYS` rotation (`sooqunactl secret keyring`) | crypto tests |
| Passwords | argon2id, breached-password check (`identity/password.go`) | identity tests |
| Webhooks | HMAC-SHA256 outbound; inbound signature verified, deduplicated by `(provider, event_id)` | payments tests |
| Token guessing | 20 invalid tokens/min per IP, then 429 for 10 min (Admin + Storefront API) | `TestWrongTokensBlockTheAddress` |
| Card testing | 30 checkout completions/h per checkout, 60 per IP | `TestCheckoutCompleteVelocity` |
| Uploads | Magic bytes, SVG sanitizing, decompression-bomb limits (`media`) | `mediaproc` tests |
| Tenant isolation | RLS FORCE on every tenant table, `TenantTx`, `lint-rls` | `TestTenantIsolation`, CI `migrations` job |
| Authorization | Every route declares access; service writes check permissions | `TestRouteCoverage`, Semgrep `handler-without-authz` |

## Infrastructure (§3)

| Control | Status |
|---|---|
| SSH keys only, root key-only, fail2ban | Done (`provision.sh`) |
| Firewall: only 22, 80, 443 | Done (nftables) |
| SSH only over a private admin network (Tailscale/WireGuard) | **Open**: SSH is public (keys + fail2ban). See launch-gate.md |
| Origin locked to Cloudflare | **Partial**: merchants' custom domains and `*.sooquna.store` reach the origin directly by design; platform hosts are proxied. Authenticated Origin Pulls: open |
| Unattended security upgrades | Done |
| DB private (VPC), TLS required, separate roles | Done (`sslmode=require`, 4 roles) |
| Backups encrypted, separate account, restore tested | Scripts and drill done; separate-account bucket: owner action (runbooks/restore.md) |
| MFA on provider accounts, least privilege | Owner action: DigitalOcean, Cloudflare (both accounts), GitHub, Google, SMTP2GO, Hostinger |

## Process (§6)

- Threat-model review per module: `.github/pull_request_template.md`.
- SAST: gosec (golangci-lint), Semgrep project rules; DAST: OWASP ZAP baseline weekly (`.github/workflows/dast.yml`).
- Secret scanning: gitleaks in CI (`.gitleaks.toml` for reviewed false positives).
- Supply chain: govulncheck, `npm audit` (high+), Dependabot, SBOM + provenance and cosign signatures on release images, distroless images.
- Disclosure: `https://sooquna.com/.well-known/security.txt`, `https://sooquna.com/legal/security`.

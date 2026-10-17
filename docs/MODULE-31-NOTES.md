# Module 31: super admin / ops console (build notes)

## Layout

The ops backend is part of the platform and lives in git:

```
cmd/ops-api          privileged API: 127.0.0.1 only, mTLS, WebAuthn operators
cmd/ops-decoy        public tripwire login: stdlib only, no DB credentials, no route to ops-api
cmd/opsctl           server shell: CA, first operator, device approval, emergency revoke, audit verify
internal/ops/opsapi  handlers, auth, audit, store deletion pipeline
internal/ops/pki     the internal CA (device and server certificates)
internal/ops/decoy   the tripwire
internal/controls    what merchants see of ops: flags, announcements, maintenance, blocklists, trust signals
db/migrations        0049 platform controls, 0050 plan versions / credits / promo codes, 0051 ops console
deploy/ops           sshd (opsjump), systemd, nftables, fail2ban, Caddy decoy routes, setup.sh
```

Only the operator's desktop app stays out of git (`/ops-desktop/`): the Tauri shell and its
React UI, built and signed on the operator's machine.

## Decisions (spec 31 §6)

| Question | Decision |
|---|---|
| Tauri vs Electron | **Tauri v2.** Linux builds need `libwebkit2gtk-4.1-dev libgtk-3-dev libayatana-appindicator3-dev librsvg2-dev`. |
| Bastion | **Main droplet**, `opsjump` (key forwards 127.0.0.1:7443 only). A separate jump host only changes the desktop's SSH host. |
| Operators | **Multi-operator**, works solo: first superadmin by `opsctl bootstrap`, the rest from the console. |
| Client-cert CA | **Internal self-signed CA** (ECDSA P-384), never in CT logs. Device certs 90 days, renewed by the device itself with the same key. |
| Timeouts | Session 8 h absolute and 30 min idle (server); desktop tears the tunnel down after 10 min idle. Re-auth tokens: single use, bound to `action:target`, 2 min. Support sessions 30 min. |

## Security layers

1. **Network.** ops-api refuses non-loopback addresses (`Config.CheckLoopback`, at build and at serve). The only path in is the operator's `ssh -L` as `opsjump`; nftables allows SSH from operator IPs only.
2. **mTLS.** TLS 1.3, client certificate from the ops CA *and* an active enrolled device for its serial, checked in `VerifyConnection`: anything else fails the handshake, no HTTP is read. Revocation applies within 15 s.
3. **Devices.** The device key never leaves the device: it sends a CSR, a superadmin approves (with a touch), ops-api signs. Sessions are bound to the device that created them.
4. **Operators.** WebAuthn security key with user verification, mandatory; first key via a one-time setup code (24 h).
5. **Re-auth.** Destructive routes require `X-Ops-Reauth`: a token from a fresh touch, for that exact `action:target`, used once.
6. **Roles.** superadmin, support, finance, trust_safety, engineer_readonly (`perms.go`), checked server-side on every route.
7. **Audit.** Every request writes `ops_audit_events` with operator and device: mutations before they run ("attempt") and after (outcome); reads are buffered and only released once their row is written. The table is append-only (trigger + no UPDATE/DELETE grants) and hash-chained (`/v1/audit/verify`, `opsctl audit-verify`); rows are also appended to `OPS_AUDIT_LOG` for shipping off-box.

## Merchant-facing pieces (tracked, generic)

- **Support access** (`store_settings.support_access`): default allows support while on trial or a development store; the owner can always allow or deny (Settings › Team & roles). Withdrawing it ends a session at once.
- **Support sessions** in the admin API (`authz.Support`): the regular admin API runs in-process inside ops-api as the chosen staff member; read-only unless a second operator approved writing; step-up changes (payments, staff, apps, ownership) never; scoped to that one store; 30 minutes; the admin shows a strip naming the operator; the activity log shows "Sooquna support (Name) as …" and session start/end.
- **Feature flags** (global, per store, per plan/country, stable percentage), **announcements** (banner or news feed, targeted, dismissible), **maintenance mode** (storefront page, admin writes paused).
- **Blocklists** at signup (email, email domain, IP) and when connecting domains; **trust signals**: prohibited words in store names, repeat owners of actioned stores, daily prohibited-products keyword scan, chargeback rate over 90 days (≥ 1% and ≥ 3).
- **Gateway/courier availability** per country (ops switch): unavailable providers can't be enabled and aren't offered at checkout or for labels.

## Deviations from the spec text

- **Decoy paths exclude `/admin`.** Merchants type `theirstore.com/admin` out of habit; banning them would log real passwords and lock real customers out. The decoy covers ops-specific names (`/ops`, `/superadmin`, `/console`, `/backoffice`, ...) and an `ops.` host.
- **Decoy bans:** a credential post bans at once; page views ban on the third within an hour, so a crawler or a single curious click doesn't get a search engine banned from every public app. Every hit is logged; alerts on every post and the first view per IP per 10 minutes.
- **Billing:** invoices, payments, the failed-payments queue and refunds arrive with paid plans (spec 29, later in phase 4). The console already has subscriptions, plan versions with migration, trials, goodwill credits and promo codes (tables shaped as spec 29 defines them).
- **FX rates:** there's no FX source yet, so the console never converts: money is always grouped by currency.
- **Store deletion** keeps billing, partner and trust records and a tombstone store row (the handle stays reserved). The store's activity log is append-only and expires with its own retention; the verification report lists it.

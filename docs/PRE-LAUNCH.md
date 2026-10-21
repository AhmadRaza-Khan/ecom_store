# Before public launch

Things to finish before Sooquna is opened to the public. Tick them off here (and commit) as they're done.
Details for each are in `docs/security/launch-gate.md` and `docs/runbooks/restore.md`.

## Owner (accounts, purchases, decisions)

- [ ] **Offsite database backups.** Create a second Cloudflare account, an R2 bucket
      (`sooquna-db-backups`, lifecycle: delete after 35 days) and an Object Read & Write token for it;
      run `age-keygen` on your own computer and keep the private key offline. Then add the `BACKUP_*`
      lines to `/etc/sooquna/sooquna.env` and enable the timer (`docs/runbooks/restore.md`).
- [ ] **Extend `sooquna.store` to at least 2 more years**, with auto-renew (Public Suffix List requirement).
- [ ] **Public Suffix List** entry for `sooquna.store`: pull request to github.com/publicsuffix/list,
      then the `_psl` TXT record (`docs/security/launch-gate.md`).
- [ ] **External penetration test**: no open critical or high findings (scope in `launch-gate.md`).
- [ ] **Two-factor authentication** on every provider account: DigitalOcean, both Cloudflare accounts,
      GitHub, Google, SMTP2GO, Hostinger.
- [ ] R2 `sooquna-private` lifecycle rule: delete `exports/` after 7 days.
- [ ] Company details on the website: registered address and CR number
      (`web/marketing/src/content/site.ts`), and a lawyer's review of the legal pages.
- [ ] Optional: Google Safe Browsing API key (`GOOGLE_SAFE_BROWSING_KEY`).
- [ ] Reserved IP on the droplet before merchants connect their own domains (then update DNS).
- [ ] Hardware security keys (FIDO2, e.g. YubiKey; two, one spare) for the ops console, then switch off the
      interim software keys (`deploy/ops/README.md` > "Switching to security keys").
- [ ] Full-disk encryption on the laptop that runs the ops console (then stop using `OPS_ALLOW_UNENCRYPTED_DISK`).

## Developer

- [ ] Tests on Postgres 18, as in production (`internal/testutil/pgtest`, CI `migrations` job).
- [ ] First monthly restore drill after backups are on (`/opt/sooquna/restore-drill.sh`), result in the runbook.
- [ ] SSH over a private network (Tailscale), then close port 22 to the internet.
- [ ] Ops console (super admin) on production: build/install ops-api, ops-decoy, opsctl; `deploy/ops/setup.sh`; enroll the first operator (`deploy/ops/README.md`).
- [ ] Spec 37: load tests and the release checklist.

## Done

- [x] Cloudflare Email Address Obfuscation off (sooquna.com, sooquna.qa), 2026-10-21
- [x] Cloudflare minimum TLS 1.2, 2026-10-21
- [x] Restore drill: all 233 tables in 15 s, 2026-10-21

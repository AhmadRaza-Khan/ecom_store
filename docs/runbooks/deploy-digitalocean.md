# Deploying Sooquna on DigitalOcean

One droplet runs everything except the database: Caddy (TLS and routing), the
api, storefront and worker containers, Valkey, Meilisearch and Gotenberg. The
database is DigitalOcean Managed PostgreSQL. Media is in Cloudflare R2. DNS,
the Qatar redirect, Turnstile and DDoS protection come from Cloudflare.

```
visitors ── Cloudflare ──┬─ sooquna.com, sooquna.qa (website), admin/api/accounts.sooquna.com
                         └─ cdn.sooquna.store, assets.sooquna.store (R2)
merchant stores ─────────── *.sooquna.store, merchants' own domains (DNS only, straight to the droplet)
                               │
                          droplet (Caddy → containers) ── VPC ── Managed PostgreSQL
```

Files: `deploy/production/` (Caddyfile, docker-compose.yml, env templates,
provision.sh, db-bootstrap.sh, deploy.sh) and `.github/workflows/release.yml`.

## Sizing and cost (start)

| Resource | Choice | Approx. monthly |
| --- | --- | --- |
| Droplet | Basic, **Premium AMD, 2 vCPU / 4 GB / 80 GB NVMe**, shared CPU | ~$28 |
| Reserved IP | attached to the droplet (merchants' A records point at it) | free while attached |
| Database | Managed PostgreSQL 17, **1 GB / 1 vCPU / 10 GB**, one node | ~$15 |
| Droplet backups | weekly (optional: the droplet holds no business data) | ~$6 |
| Cloudflare | Free plan (DNS, proxy, Turnstile); R2 free up to 10 GB | $0 |
| SMTP2GO | free tier (1,000 emails a month) | $0 |

Check current prices in the DigitalOcean control panel. Pick the region with the
lowest latency from Qatar: compare speedtest-blr1, -fra1, -ams3 and -lon1
(`https://speedtest-<region>.digitalocean.com`); Bangalore (BLR1) is usually the
closest. The droplet and the database **must be in the same region** (they talk
over the private network).

When to grow: memory above ~75% or swap in use → 4 vCPU / 8 GB (resize "CPU
and RAM only" so you can go back). Database: connection waits or memory pressure →
2 GB (47 connections), then add a standby node for high availability once
merchants depend on it. Sustained CPU above ~60% → a dedicated-CPU droplet, then
two droplets behind a DigitalOcean load balancer.

## 1. Accounts and domains (before buying the droplet)

1. **Third domain for stores**: register `sooquna.store` (or similar). Stores
   run merchants' theme code, so they must not share a domain with the admin.
2. **Cloudflare** (free plan): add `sooquna.com`, `sooquna.qa` and `sooquna.store`,
   then change each domain's nameservers at its registrar to Cloudflare's.
   SSL/TLS mode: **Full (strict)** on all three.
3. **Cloudflare API token** for certificates: My Profile › API Tokens › Create
   Token › "Edit zone DNS", zones: the three domains.
4. **Turnstile**: Cloudflare › Turnstile › Add widget, hostnames
   `accounts.sooquna.com`, `sooquna.com`, `sooquna.qa`. Keep the site key and secret.
5. **R2**: create buckets `sooquna-assets` (public) and `sooquna-private`.
   - `sooquna-assets` › Settings › Custom domain: `assets.sooquna.store`.
   - Both buckets › CORS: allow `PUT` and `GET` from `https://admin.sooquna.com` (browser uploads).
   - R2 › Manage API tokens: Object Read & Write on both buckets. Keep the access key, secret and the S3 endpoint.
6. **SMTP2GO**: verify the sender domain `sooquna.com` (it gives SPF, DKIM and
   return-path records to add in Cloudflare), add a DMARC record
   (`_dmarc` TXT `v=DMARC1; p=quarantine; rua=mailto:…`), create an API key.
   Add a webhook to `https://api.sooquna.com/hooks/smtp2go/<SMTP2GO_WEBHOOK_TOKEN>`
   after provisioning (the token is generated then).
7. **Mailboxes** for receiving (contact form inbox, hello@): any mail provider
   (Google Workspace, Zoho…); add its MX records to `sooquna.com`.
8. **GitHub**: a token that can read packages (Settings › Developer settings ›
   Personal access tokens, scope `read:packages`) for the droplet to pull images.

## 2. Create the droplet and the database

1. Droplet: Ubuntu 24.04, size above, your region, add your SSH key, enable
   monitoring. Then Networking › Reserved IPs: assign one to the droplet.
2. Database: PostgreSQL 17, same region and VPC, size above. Settings ›
   Trusted sources: the droplet only.

## 3. DNS records (Cloudflare)

Use the reserved IP as `IP`.

| Domain | Record | Value | Proxy |
| --- | --- | --- | --- |
| sooquna.com | `@` A | IP | proxied |
| sooquna.com | `www`, `admin`, `api`, `accounts` A | IP | proxied |
| sooquna.qa | `@` A | IP | proxied |
| sooquna.qa | `www` A | IP | proxied |
| sooquna.store | `@` A | IP | DNS only |
| sooquna.store | `*` A | IP | DNS only |
| sooquna.store | `shops` A | IP | DNS only |
| sooquna.store | `cdn` A | IP | proxied |
| sooquna.store | `assets` | (created by R2's custom domain) | proxied |

Stores stay "DNS only": merchants' own domains point at the same droplet
(`A` → IP, or `CNAME` → `shops.sooquna.store`) and Caddy gets their certificates.

## 4. Provision the droplet

From your machine, in the repo:

```sh
scp -r deploy root@IP:/root/sooquna-deploy
ssh root@IP 'bash /root/sooquna-deploy/production/provision.sh'
```

It installs Docker, Caddy (with the Cloudflare plugins), the firewall (80, 443,
SSH), fail2ban, swap and automatic security updates; creates the `deploy` user
(with your SSH key); and generates the platform's secrets in
`/etc/sooquna/sooquna.env`. **Copy `ENCRYPTION_KEYS` to your password manager**:
without it, stored credentials (payment gateways, WhatsApp) can't be decrypted.

To limit SSH to your addresses: `SSH_ALLOW="1.2.3.4" bash …/provision.sh`.
The DigitalOcean web console still works if you lock yourself out.

## 5. Configure

1. `/etc/caddy/caddy.env`: `ACME_EMAIL`, `CLOUDFLARE_API_TOKEN`.
2. Database roles and URLs (on the droplet, as `deploy`):

   ```sh
   /opt/sooquna/db-bootstrap.sh 'postgres://doadmin:PASSWORD@private-HOST:25060/defaultdb?sslmode=require'
   ```

   Use the **VPC network** connection string. Paste the three `DATABASE_*`
   lines it prints into `/etc/sooquna/sooquna.env`. (If it reports that doadmin
   can't grant BYPASSRLS, stop and ask the developer.)
3. `/etc/sooquna/sooquna.env`: `SOOQUNA_IMAGE_PREFIX=ghcr.io/<github-owner-lowercase>`,
   `CONTACT_INBOX`, Turnstile, R2 (`S3_ENDPOINT` and `S3_BROWSER_ENDPOINT` both the R2
   endpoint), SMTP2GO.
4. `docker login ghcr.io -u <github-user>` with the read:packages token (as `deploy`).

## 6. First release

1. GitHub › Settings › Secrets and variables › Actions:
   - secrets `DEPLOY_SSH_KEY` (a new key pair; its public half in
     `/home/deploy/.ssh/authorized_keys`), `DEPLOY_HOST` = `deploy@IP`,
     `DEPLOY_KNOWN_HOSTS` = output of `ssh-keyscan -t ed25519 IP`;
   - variable `DEPLOY_ENABLED` = `true`.
2. Tag a release: `git tag v2026.10.19 && git push origin v2026.10.19`. The
   release workflow builds the images, the admin, and runs `deploy.sh` on the
   droplet (migrations, start, health checks).
3. Start Caddy: `sudo systemctl start caddy`, then `journalctl -u caddy -f`
   until the certificates are issued.
4. Check `https://api.sooquna.com/readyz`, `https://admin.sooquna.com`, sign up,
   create a store and open `https://<handle>.sooquna.store`.

## 7. The website (sooquna.com and sooquna.qa)

The website's build reads plans from the live API, so it goes out after the
platform. It also refuses to deploy while `TODO(ahmad)` placeholders remain
(company name, CR number, address, contact email, pricing FAQ answers, legal
pages in `web/marketing/src`).

GitHub secrets `MARKETING_SSH_KEY`, `MARKETING_SSH_TARGET` (`deploy@IP`),
`MARKETING_SSH_KNOWN_HOSTS`, variable `MARKETING_DEPLOY=true`; then run the
`marketing` workflow. It builds and deploys both sites. Visitors in Qatar who
open sooquna.com are sent to sooquna.qa once (Caddy, from Cloudflare's
CF-IPCountry); the footer link "Sooquna International" lets them stay on .com.

## Day to day

| Task | How |
| --- | --- |
| Release | push a `v*` tag |
| Roll back | `ssh deploy@IP /opt/sooquna/deploy.sh rollback` |
| Logs | `cd /opt/sooquna && docker compose --env-file /etc/sooquna/sooquna.env logs -f api` |
| Caddy logs | `/var/log/caddy/*.log`, `journalctl -u caddy` |
| Rebuild search | `docker compose --env-file /etc/sooquna/sooquna.env run --rm sooqunactl search reindex all` |
| Caddyfile change | re-run `provision.sh` (it re-installs the Caddyfile), then `systemctl reload caddy` |
| Database backups | managed: daily, point-in-time restore for 7 days (Database › Backups) |

What's on the droplet and what happens if it's lost: Valkey (sessions, rate
limits: people sign in again), Meilisearch (rebuilt with `search reindex all`),
Caddy certificates (re-issued), config in `/etc/sooquna` and `/etc/caddy` (keep a
copy of both env files in your password manager). Orders, products and files
live in the database and R2.

The ops console (spec 31) is set up separately: `deploy/ops/README.md`.

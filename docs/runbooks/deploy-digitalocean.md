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
| Database | Managed PostgreSQL 18, **1 GB / 1 vCPU / 10 GB**, one node | ~$15 |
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
app droplets behind this one. **Not** a DigitalOcean load balancer: see
[Growing beyond one droplet](#growing-beyond-one-droplet) for why and how.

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
2. Database: PostgreSQL 18, same region and VPC, size above. Settings ›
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

## Growing beyond one droplet

Plans for when one droplet and one database are no longer enough, decided on
2026-11-04. Nothing here is built or needed yet. Before acting on any of it,
measure: run the load tests ([load/README.md](../../load/README.md)) against a
staging copy of production (a clone of the droplet and the database), never
against real stores. They show which limit is hit first.

### What's already in place

- **The app servers keep no state of their own.** Files are in R2, data in
  Postgres, sessions, the page cache and rate limits in Valkey. Pointing a
  service at a managed Valkey or a separate search server is an env change
  (`VALKEY_URL`, `MEILI_URL`) and a restart, not code.
- **Every store's data is keyed by store** (`store_id` on every tenant table,
  enforced with row-level security and the `lint-rls` check in CI), and ids are
  unique across the platform. This is what lets stores move between databases
  later.
- **Store export** (`internal/storeexport`) reads all of one store's data: the
  starting point for a tool that moves a store.
- **Cells are in the schema but unused.** `store_cells` has one row (`c1`)
  and every store has `cell_id = 'c1'`. The store lookup reads the field, but
  nothing routes on it.
- **Merchants' subdomains point at a name** (CNAME to `DOMAINS_CNAME_TARGET`,
  `shops.sooquna.store`). Root domains such as `noor.qa` can't use a CNAME, so
  they point an A record at this droplet's **reserved IP**.

### The order to grow in

Each step is done only when monitoring or a load test shows the need.

| Step | How | Downtime |
|---|---|---|
| 1. Bigger droplet | Resize "CPU and RAM only", then dedicated CPU | ~1 minute (schedule at night) |
| 2. Bigger database | Database › Settings › Resize (2 GB, 4 GB, …) | Near zero (managed) |
| 3. Standby node | Database › Add standby node: automatic failover, not more speed | None |
| 4. Connection pooling | DigitalOcean's managed PgBouncer pool; point `DATABASE_*_URL` at it | A restart of the services |
| 5. Valkey to managed Valkey | Create it in the same region and VPC, change `VALKEY_URL`, restart | No outage; people may have to sign in again (sessions start fresh). Do it at night. |
| 6. Search to its own droplet | Meilisearch on a small droplet in the VPC, change `MEILI_URL`, then `sooqunactl search reindex all` | None (the old index serves until the switch) |
| 7. More app droplets | See "The front door" below | None |
| 8. Read replica | Only if reports or search load the database. **Needs code**: a read-only database URL used for those queries. | None |
| 9. Cells | Only at tens of thousands of active stores, for a store that needs its own database, or for a second region. **Needs code**: see "Cells" below. | Per store moved: a few minutes read-only |

Steps 5 and 6 must be done before step 7: several app droplets have to share
one Valkey and one search server.

### The front door: never a DigitalOcean load balancer

A DigitalOcean load balancer has its own IP. Putting one in front would force
every merchant with a root domain to change their A record: slow, error-prone,
and their shop is down until they do. Instead:

- **This droplet stays the front door.** It keeps the reserved IP, Caddy, TLS
  and every merchant certificate (on-demand TLS needs no shared storage while
  one Caddy issues them).
- **New app droplets go behind it** on the private network. Each runs the
  `api`, `storefront` and `worker` containers only (no Caddy), from the same
  images and env file.
- **Caddy spreads the traffic.** In the Caddyfile, each `reverse_proxy` lists
  the private addresses of every app droplet, with `lb_policy least_conn` and
  active health checks (`health_uri /healthz`), so a droplet that's down gets no
  traffic. Adding or removing one is a Caddyfile change and a `systemctl
  reload caddy`, with no downtime and no DNS change.
- **The front droplet can stay small** once the app runs elsewhere: it only
  does TLS and proxying. If it ever needs to be replaced, move the reserved IP
  to the new droplet (Networking › Reserved IPs).
- **Releases** (`release.yml` / `deploy.sh`) must then deploy to every app
  droplet. That's a change to the deploy script when step 7 happens.
- **Workers** can run on any number of droplets: jobs are taken from Postgres
  (River), so each runs once.

### Cells

A cell is a complete stack (app droplets, its own Postgres, Valkey and search)
serving a group of stores. A small shared layer above the cells holds what
spans stores: accounts, the store and domain directory, and billing. The
building blocks are in place (see above). What has to be written:

1. **Split the shared data** (`stores`, `domains_index`, identity, platform
   billing, `store_cells`) into a directory database every cell reads.
2. **Routing:** the front door resolves the store from the hostname (or the
   admin's store id), reads its `cell_id` and proxies to that cell's app
   droplets. Each `store_cells` row gets the cell's upstream addresses.
3. **Placement:** a setting (or a column on `store_cells`) chooses which cell
   new stores are created in.
4. **A store move tool:** put the store in read-only mode, copy its rows with
   `storeexport` into the new cell's database, switch `cell_id`, check, then
   delete the old copy.

Adding a cell is then: create the stack, run migrations against its database,
insert a `store_cells` row with its addresses, and choose it for new stores or
move stores into it.


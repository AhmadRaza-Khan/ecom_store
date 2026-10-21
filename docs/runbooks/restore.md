# Backups and restore

Targets (specs 35 §5): **RPO 5 minutes, RTO 2 hours.**

## What is backed up

| Data | How | Kept |
|---|---|---|
| Postgres (everything authoritative) | DigitalOcean managed backups: daily + point-in-time recovery | 7 days (provider) |
| Postgres | `deploy/production/backup.sh`: nightly `pg_dump`, encrypted with `age`, uploaded to an R2 bucket in a **separate** Cloudflare account | 35 days (bucket lifecycle rule) |
| Media (R2 `sooquna-private`, `sooquna-public`) | Immutable keys; R2 object versioning (spec 35: replication to a second provider later) | — |
| Valkey | Not backed up: cache, sessions, rate limits. A loss signs people out | — |
| Meilisearch | Rebuilt from Postgres: `docker compose run --rm sooqunactl search reindex all` | — |
| Secrets | `/etc/sooquna/sooquna.env`, `/etc/caddy/caddy.env`: in the password manager. **`ENCRYPTION_KEYS` is required to read encrypted columns** | — |

## Turning on the nightly backup (once)

1. Create a **second** Cloudflare account (not the production one), and in it an R2 bucket, e.g. `sooquna-db-backups`.
   Settings > Object lifecycle rules: delete objects after 35 days.
2. In that account: R2 > Manage API tokens > **Object Read & Write**, for that bucket only. Keep the key id and secret.
3. On your own computer (not the server): `age-keygen -o sooquna-backup.key`. It prints the public key (`age1…`).
   Store the key file in the password manager and **offline**; the server never gets it.
4. On the server, add to `/etc/sooquna/sooquna.env`:
   ```
   BACKUP_AGE_RECIPIENT=age1…
   BACKUP_S3_ENDPOINT=https://<backup-account-id>.r2.cloudflarestorage.com
   BACKUP_S3_BUCKET=sooquna-db-backups
   BACKUP_S3_KEY_ID=…
   BACKUP_S3_SECRET=…
   ```
5. Test, then enable: `sudo -u deploy /opt/sooquna/backup.sh` and `sudo systemctl enable --now sooquna-backup.timer`.
   Check later with `systemctl list-timers sooquna-backup.timer` and `journalctl -u sooquna-backup`.

## Monthly restore drill

`sudo -u deploy /opt/sooquna/restore-drill.sh` dumps production, restores it into a throwaway Postgres
container on the droplet and compares every table's row count (only queue tables such as `river_job`
may differ: writes between dump and count). Record the result below.

| Date | Dump | Restore | Total | Result |
|---|---|---|---|---|
| 2026-10-21 | 2.2 MB, 1 s | 8 s | 15 s | all 233 tables match, grants restored |

## Restoring production

**Point in time (most incidents: bad migration, mass deletion).** DigitalOcean > Databases > the cluster >
Backups > *Restore from backup* or *Fork* to a time just before the incident. This creates a new cluster.
Then: run `db-bootstrap.sh` checks (roles exist), point `DATABASE_*_URL` in `/etc/sooquna/sooquna.env`
at the new cluster, `deploy.sh <current version>`, verify, then retire the old cluster.

**From an offsite dump (provider account or region lost).**
1. New cluster (Postgres 18) and droplet if needed (`docs/runbooks/deploy-digitalocean.md`, `provision.sh`).
2. `db-bootstrap.sh` (roles, database, extensions).
3. Download the newest `sooquna-*.dump.age` from the backup bucket, then on a machine with the private key:
   `age --decrypt -i sooquna-backup.key -o db.dump sooquna-….dump.age`
4. `pg_restore --no-owner --dbname="$DATABASE_OWNER_URL" db.dump` (grants come with it: the roles
   exist from step 2), then `docker compose run --rm migrate` (a no-op when current).
5. Restore `/etc/sooquna/sooquna.env` from the password manager (same `ENCRYPTION_KEYS`, `OAUTH_HMAC_SECRETS`).
6. `deploy.sh <version>`, reindex search, check `/readyz`, sign in, open a store.

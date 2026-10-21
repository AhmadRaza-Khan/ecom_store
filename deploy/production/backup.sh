#!/usr/bin/env bash
# Nightly logical backup (specs 35 §5, 34 §3), on top of the managed database's
# own daily backups and point-in-time recovery:
#   pg_dump (custom format) -> encrypted with age -> R2 bucket in a SEPARATE
#   Cloudflare account, so a compromised server can't read or delete backups.
# Run by sooquna-backup.timer (provision.sh) as the deploy user. Settings in
# /etc/sooquna/sooquna.env:
#   BACKUP_AGE_RECIPIENT   age public key (age1...); the private key stays offline
#   BACKUP_S3_ENDPOINT     https://<backup-account-id>.r2.cloudflarestorage.com
#   BACKUP_S3_BUCKET       e.g. sooquna-db-backups (lifecycle: delete after 35 days)
#   BACKUP_S3_KEY_ID / BACKUP_S3_SECRET   an Object Write token for that bucket only
# Restore: docs/runbooks/restore.md.
set -euo pipefail

env=/etc/sooquna/sooquna.env
# Docker's env-file format (values unquoted), not shell: read the keys we need.
val() { sed -n "s/^$1=//p" "$env" | head -n 1; }
for k in DATABASE_OWNER_URL BACKUP_AGE_RECIPIENT BACKUP_S3_ENDPOINT BACKUP_S3_BUCKET BACKUP_S3_KEY_ID BACKUP_S3_SECRET; do
  export "$k=$(val "$k")"
done
: "${DATABASE_OWNER_URL:?}" "${BACKUP_AGE_RECIPIENT:?set BACKUP_* in $env}" "${BACKUP_S3_ENDPOINT:?}" "${BACKUP_S3_BUCKET:?}"
: "${BACKUP_S3_KEY_ID:?}" "${BACKUP_S3_SECRET:?}"

# pg_dump matching the server's major version (a newer pg_dump writes
# archives an older pg_restore can't read).
pg_image=${PG_IMAGE:-postgres:18-alpine}
work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT
name="sooquna-$(date -u +%Y%m%dT%H%M%SZ).dump.age"

# The owner role bypasses RLS: every store's rows. --no-owner keeps the
# dump restorable by any owner; grants are kept (db-bootstrap.sh recreates the roles).
docker run --rm -e DATABASE_OWNER_URL "$pg_image" \
    sh -c 'pg_dump --format=custom --compress=6 --no-owner --dbname="$DATABASE_OWNER_URL"' \
  | age --encrypt --recipient "$BACKUP_AGE_RECIPIENT" --output "$work/$name"
size=$(stat -c %s "$work/$name")
[[ "$size" -gt 1024 ]] || { echo "backup suspiciously small ($size bytes)" >&2; exit 1; }

# S3 PUT signed by curl itself (no AWS CLI needed).
curl -fsS --retry 3 --aws-sigv4 "aws:amz:auto:s3" --user "$BACKUP_S3_KEY_ID:$BACKUP_S3_SECRET" \
  -H "Content-Type: application/octet-stream" --upload-file "$work/$name" \
  "${BACKUP_S3_ENDPOINT%/}/$BACKUP_S3_BUCKET/$name" >/dev/null
echo "backup $name: $size bytes"

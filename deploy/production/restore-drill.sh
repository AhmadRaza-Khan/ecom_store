#!/usr/bin/env bash
# Restore drill (specs 34 §7, 35 §5): proves the database can be dumped and
# restored, and how long it takes. Production is only read: a fresh dump is
# restored into a throwaway Postgres container on this server, then every
# table's row count is compared with production. Run as the deploy user:
#   /opt/sooquna/restore-drill.sh
set -euo pipefail

env=/etc/sooquna/sooquna.env
# Docker's env-file format (values unquoted), not shell: read the key we need.
export DATABASE_OWNER_URL="$(sed -n 's/^DATABASE_OWNER_URL=//p' "$env" | head -n 1)"
: "${DATABASE_OWNER_URL:?}"

# The tools of the server's major version (see backup.sh).
pg_image=${PG_IMAGE:-postgres:18-alpine}
work=$(mktemp -d)
chmod 755 "$work"
ctr=sooquna-restore-drill-$$
cleanup() { docker rm -f "$ctr" >/dev/null 2>&1 || true; rm -rf "${work:?}"; }
trap cleanup EXIT
start=$(date +%s)

echo "== dump"
docker run --rm -e DATABASE_OWNER_URL "$pg_image" \
  sh -c 'pg_dump --format=custom --no-owner --dbname="$DATABASE_OWNER_URL"' > "$work/db.dump"
echo "   $(stat -c %s "$work/db.dump") bytes in $(( $(date +%s) - start ))s"

echo "== restore into a scratch Postgres (same major version)"
docker run -d --name "$ctr" -e POSTGRES_PASSWORD=drill -v "$work:/drill:ro" "$pg_image" >/dev/null
for _ in $(seq 1 60); do docker exec "$ctr" pg_isready -U postgres -q && break; sleep 1; done
sleep 2
# The policies and grants name the platform's roles.
docker exec "$ctr" psql -U postgres -q -v ON_ERROR_STOP=1 \
  -c "CREATE ROLE sooquna_owner; CREATE ROLE sooquna_app; CREATE ROLE sooquna_platform; CREATE ROLE sooquna_readonly" \
  -c "CREATE DATABASE sooquna"
t=$(date +%s)
docker exec "$ctr" pg_restore -U postgres --dbname=sooquna --no-owner --exit-on-error /drill/db.dump
echo "   restored in $(( $(date +%s) - t ))s"

echo "== row counts"
q="SELECT string_agg(format('%s %s', c.relname, (xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM %I', c.relname), false, true, '')))[1]::text), E'\n' ORDER BY c.relname)
   FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public' WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition"
docker run --rm -e DATABASE_OWNER_URL -e Q="$q" "$pg_image" sh -c 'psql "$DATABASE_OWNER_URL" -XAtq -c "$Q"' > "$work/prod.txt"
docker exec "$ctr" psql -U postgres -d sooquna -XAtq -c "$q" > "$work/restored.txt"
tables=$(wc -l < "$work/restored.txt")
if diff -u "$work/prod.txt" "$work/restored.txt" > "$work/diff.txt"; then
  echo "   $tables tables, every count matches"
else
  # Rows written between the dump and the count (orders, jobs) show up here.
  echo "   differences (writes since the dump?):"; sed -n '3,40p' "$work/diff.txt"
fi
echo "== drill done in $(( $(date +%s) - start ))s (RTO target: 2h)"

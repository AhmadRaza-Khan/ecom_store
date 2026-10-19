#!/usr/bin/env bash
# One-time setup of a DigitalOcean Managed PostgreSQL cluster for Sooquna
# (roles and database of specs 02 §2; locally db/bootstrap/roles.sql does this).
#
#   deploy/production/db-bootstrap.sh 'postgres://doadmin:PASSWORD@private-HOST:25060/defaultdb?sslmode=require'
#
# Run it on the droplet (the database only accepts the droplet: Trusted sources).
# It needs psql; without it, it runs the postgres:17 image.
# Creates sooquna_owner (migrations), sooquna_app (apps, RLS enforced),
# sooquna_platform (global tables, bypasses RLS) and sooquna_readonly, with
# random passwords, and the sooquna database. Prints the env lines for
# /etc/sooquna/sooquna.env. Safe to re-run: existing roles keep their passwords
# unless ROTATE=1.
set -euo pipefail

admin_url=${1:?usage: db-bootstrap.sh <doadmin connection URL>}

psql_run() {
  if command -v psql >/dev/null; then
    psql "$@"
  else
    docker run --rm -i --network host -e PGCONNECT_TIMEOUT=10 postgres:17-alpine psql "$@"
  fi
}

pw() { openssl rand -hex 24; }

# The design needs roles that bypass row-level security (owner, platform).
# PostgreSQL 16+ only lets a non-superuser grant BYPASSRLS if it has it itself.
read -r can_bypass can_createrole < <(psql_run "$admin_url" -XAtF ' ' -c \
  "SELECT rolbypassrls, rolcreaterole FROM pg_roles WHERE rolname = current_user")
if [[ "$can_createrole" != "t" ]]; then
  echo "This user can't create roles. Use the doadmin connection string." >&2
  exit 1
fi
if [[ "$can_bypass" != "t" ]]; then
  cat >&2 <<'EOF'
doadmin can't grant BYPASSRLS on this cluster, which sooquna_owner and
sooquna_platform need. Stop here and tell the developer: the fix is a
migration that gives sooquna_platform explicit policies instead.
EOF
  exit 1
fi

host_part=${admin_url#*@}
host_part=${host_part%%/*}
declare -A pass
for role in sooquna_owner sooquna_app sooquna_platform sooquna_readonly; do
  exists=$(psql_run "$admin_url" -XAt -c "SELECT 1 FROM pg_roles WHERE rolname = '$role'")
  case $role in
    sooquna_owner|sooquna_platform) attrs="LOGIN BYPASSRLS" ;;
    *) attrs="LOGIN NOBYPASSRLS" ;;
  esac
  if [[ -z "$exists" ]]; then
    pass[$role]=$(pw)
    psql_run "$admin_url" -X -v ON_ERROR_STOP=1 -q -c "CREATE ROLE $role $attrs PASSWORD '${pass[$role]}'"
    echo "created $role" >&2
  elif [[ "${ROTATE:-0}" == "1" ]]; then
    pass[$role]=$(pw)
    psql_run "$admin_url" -X -v ON_ERROR_STOP=1 -q -c "ALTER ROLE $role $attrs PASSWORD '${pass[$role]}'"
    echo "rotated $role" >&2
  else
    pass[$role]=""
    echo "$role exists (password unchanged; ROTATE=1 sets a new one)" >&2
  fi
done

# doadmin must be a member of the owner role to create a database it owns.
psql_run "$admin_url" -X -v ON_ERROR_STOP=1 -q <<'SQL'
GRANT sooquna_owner TO current_user;
SELECT 'CREATE DATABASE sooquna OWNER sooquna_owner'
WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'sooquna') \gexec
SQL

db_url=${admin_url/\/defaultdb/\/sooquna}
psql_run "$db_url" -X -v ON_ERROR_STOP=1 -q <<'SQL'
ALTER SCHEMA public OWNER TO sooquna_owner;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
-- Extensions the migrations use (trusted ones, created here so the owner needn't).
CREATE EXTENSION IF NOT EXISTS citext;
CREATE EXTENSION IF NOT EXISTS pg_trgm;
SQL
echo "database sooquna ready" >&2

url() { echo "postgres://$1:$2@${host_part}/sooquna?sslmode=require"; }
echo
echo "# Add to /etc/sooquna/sooquna.env (empty passwords: unchanged roles, keep the old lines):"
echo "DATABASE_APP_URL=$(url sooquna_app "${pass[sooquna_app]}")"
echo "DATABASE_PLATFORM_URL=$(url sooquna_platform "${pass[sooquna_platform]}")"
echo "DATABASE_OWNER_URL=$(url sooquna_owner "${pass[sooquna_owner]}")"
echo "# Read-only role, for reporting tools you connect later:"
echo "# $(url sooquna_readonly "${pass[sooquna_readonly]}")"

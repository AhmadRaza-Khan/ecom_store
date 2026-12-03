#!/usr/bin/env bash
# Releases a version of the platform on the droplet (run as the deploy user;
# .github/workflows/release.yml runs it over SSH):
#
#   /opt/sooquna/deploy.sh v2026.10.19            pull, migrate, restart, check, keep or roll back
#   /opt/sooquna/deploy.sh rollback               back to the previous version
#
# The admin SPA arrives as /opt/sooquna/incoming/admin-<version>.tgz (the
# workflow uploads it first) and is switched with the containers.
set -euo pipefail

cd /opt/sooquna
envfile=/etc/sooquna/sooquna.env
state=/opt/sooquna/.versions        # newest last
touch "$state"
dc() { SOOQUNA_VERSION=$version docker compose --env-file "$envfile" "$@"; }

version=${1:?usage: deploy.sh <version>|rollback}
if [[ "$version" == "rollback" ]]; then
  version=$(tail -n 2 "$state" | head -n 1)
  [[ -n "$version" && "$version" != "$(tail -n 1 "$state")" ]] || { echo "no previous version" >&2; exit 1; }
  rolling_back=1
fi
previous=$(tail -n 1 "$state")

ready() {
  local deadline=$((SECONDS + 90))
  for url in http://127.0.0.1:8081/readyz http://127.0.0.1:8080/readyz http://127.0.0.1:9082/readyz; do
    until curl -fsS -o /dev/null "$url"; do
      (( SECONDS < deadline )) || { echo "not ready: $url" >&2; return 1; }
      sleep 2
    done
  done
}

echo "== $version (was ${previous:-none})"
dc pull -q api storefront worker migrate sooqunactl

if [[ -z "${rolling_back:-}" ]]; then
  # Migrations are backward compatible for one release (specs 35 §3), so the
  # running version keeps working while they apply.
  echo "== migrations"
  dc run --rm migrate
fi

echo "== services"
dc up -d --remove-orphans valkey meilisearch gotenberg
dc run --rm sooqunactl search setup >/dev/null
# A new Meilisearch version starts on its own empty volume: rebuild it from
# Postgres before the new release serves search.
meili_image=$(dc config --images | grep meilisearch || true)
if [[ "$(cat .meili-image 2>/dev/null)" != "$meili_image" ]]; then
  echo "== search reindex ($meili_image)"
  dc run --rm sooqunactl search reindex all
  echo "$meili_image" > .meili-image
fi
# A new database has no OAuth signing key yet, and the api won't start without one.
if ! dc run --rm sooqunactl keys list | grep -q '^sign'; then
  dc run --rm sooqunactl keys rotate
fi
dc up -d api storefront worker
# The 3D model service runs only where it was switched on (its profile):
# keep it at this release's version.
if dc --profile model3d ps --status running --services 2>/dev/null | grep -qx model3d; then
  dc --profile model3d pull -q model3d && dc --profile model3d up -d model3d
fi

if ! ready; then
  echo "== $version isn't healthy" >&2
  dc logs --tail 80 api storefront worker >&2 || true
  if [[ -n "$previous" && -z "${rolling_back:-}" ]]; then
    echo "== rolling back to $previous" >&2
    SOOQUNA_VERSION=$previous docker compose --env-file "$envfile" up -d api storefront worker
  fi
  exit 1
fi

# The admin SPA of this version.
tgz=/opt/sooquna/incoming/admin-$version.tgz
if [[ -f "$tgz" ]]; then
  rel=/srv/sooquna/admin/releases/$version
  rm -rf "$rel" && mkdir -p "$rel" && tar -xzf "$tgz" -C "$rel"
  ln -sfn "$rel" /srv/sooquna/admin/current.next
  mv -T /srv/sooquna/admin/current.next /srv/sooquna/admin/current
  (cd /srv/sooquna/admin/releases && ls -1t | tail -n +6 | xargs -r rm -rf --)
  find /opt/sooquna/incoming -name 'admin-*.tgz' -mtime +14 -delete
elif [[ -d /srv/sooquna/admin/releases/$version ]]; then
  ln -sfn "/srv/sooquna/admin/releases/$version" /srv/sooquna/admin/current
fi

# The sooquna CLI of this version (specs-v2/47), served at sooquna.com/cli/:
# /cli/<version>/ stays, /cli/latest/ and /cli/install.sh follow new
# releases (a rollback doesn't move them back: the CLI talks to the API by
# its stable routes).
cli=/opt/sooquna/incoming/cli-$version.tgz
if [[ -f "$cli" && -z "${rolling_back:-}" ]]; then
  rel=/srv/sooquna/cli/$version
  mkdir -p "$rel" && tar -xzf "$cli" -C "$rel"
  ln -sfn "$version" /srv/sooquna/cli/latest.next
  mv -T /srv/sooquna/cli/latest.next /srv/sooquna/cli/latest
  cp "$rel/install.sh" /srv/sooquna/cli/install.sh
  find /opt/sooquna/incoming -name 'cli-*.tgz' -mtime +14 -delete
fi

if [[ -z "${rolling_back:-}" ]]; then
  echo "$version" >> "$state"
else
  # Drop the version we rolled back from, so the next rollback goes further back.
  head -n -1 "$state" > "$state.tmp" && mv "$state.tmp" "$state"
fi
docker image prune -f >/dev/null
echo "== $version is live"

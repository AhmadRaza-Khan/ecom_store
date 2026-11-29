#!/usr/bin/env bash
# Deploys a built website (module 04) to the droplet behind Caddy:
#   deploy/marketing/deploy.sh <user@host> [marketing|marketing-qa]
# marketing = sooquna.com (default), marketing-qa = sooquna.qa: the same site
# built with PUBLIC_SITE_URL/PUBLIC_SITE_REGION for that domain.
# Run from the repo root after a production build:
#   MARKETING_ENV=production PUBLIC_ENABLE_AR=... npm --prefix web/marketing run build
#   npm --prefix web/marketing run check:dist
# Uploads a new release, switches the "current" symlink atomically, reloads
# Caddy (the CSP header file changes with the build) and keeps the last 5
# releases for a quick rollback (ln -sfn releases/<old> current; reload).
set -euo pipefail

target=${1:?usage: deploy.sh user@host [marketing|marketing-qa]}
name=${2:-marketing}
[[ "$name" == marketing || "$name" == marketing-qa ]] || { echo "unknown site $name" >&2; exit 1; }
site=web/marketing
base=/srv/sooquna/$name
release=$(date -u +%Y%m%d%H%M%S)-$(git rev-parse --short HEAD)

test -f "$site/dist/index.html" || { echo "no build in $site/dist" >&2; exit 1; }
test -f "$site/build/headers.caddy" || { echo "no $site/build/headers.caddy (run the build script)" >&2; exit 1; }
test -f "$site/build/error-headers.caddy" || { echo "no $site/build/error-headers.caddy (run the build script)" >&2; exit 1; }
if grep -rq "TODO(ahmad)" "$site/dist" --include=*.html; then
  echo "placeholders (TODO(ahmad)) in the build: refusing to deploy" >&2
  exit 1
fi

ssh "$target" "mkdir -p $base/releases/$release"
rsync -az --delete "$site/dist/" "$target:$base/releases/$release/public/"
rsync -az "$site/build/headers.caddy" "$target:$base/releases/$release/headers.caddy"
rsync -az "$site/build/error-headers.caddy" "$target:$base/releases/$release/error-headers.caddy"
ssh "$target" "set -e
  ln -sfn $base/releases/$release $base/current.next && mv -T $base/current.next $base/current
  sudo systemctl reload caddy
  cd $base/releases && ls -1t | tail -n +6 | xargs -r rm -rf --"
echo "deployed $release"

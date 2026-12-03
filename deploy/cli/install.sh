#!/bin/sh
# Installs the sooquna CLI (specs-v2/47):
#
#   curl -fsSL https://sooquna.com/cli/install.sh | sh
#
# Downloads the latest release for this computer from sooquna.com/cli,
# checks it against the release's SHA256SUMS, and puts `sooquna` in
# ~/.local/bin (or SOOQUNA_INSTALL_DIR). SOOQUNA_VERSION=v2026.12.04 picks a
# version. Windows: download the .zip from https://sooquna.com/cli/latest/.
set -eu

base=${SOOQUNA_CLI_URL:-https://sooquna.com/cli}
version=${SOOQUNA_VERSION:-latest}
dir=${SOOQUNA_INSTALL_DIR:-$HOME/.local/bin}

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "sooquna: this script is for Linux and macOS; on Windows download the .zip from $base/latest/" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) echo "sooquna: no build for $(uname -m)" >&2; exit 1 ;;
esac

file=sooquna_${os}_${arch}.tar.gz
tmp=$(mktemp -d)
trap 'rm -r -- "$tmp"' EXIT
echo "Downloading $base/$version/$file"
curl -fsSL "$base/$version/$file" -o "$tmp/$file"
curl -fsSL "$base/$version/SHA256SUMS" -o "$tmp/SHA256SUMS"
want=$(grep " $file\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$tmp/$file" | cut -d' ' -f1); else got=$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1); fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "sooquna: the download doesn't match its checksum; nothing was installed" >&2
  exit 1
fi
tar -xzf "$tmp/$file" -C "$tmp"
mkdir -p "$dir"
install -m 755 "$tmp/sooquna" "$dir/sooquna"
echo "Installed $("$dir/sooquna" version) in $dir"
case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "Add $dir to your PATH, then run: sooquna login" ;;
esac

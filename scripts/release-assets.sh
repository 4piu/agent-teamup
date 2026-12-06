#!/usr/bin/env bash

set -euo pipefail

usage() {
  cat >&2 <<'EOF2'
Usage: scripts/release-assets.sh VERSION COMMIT SOURCE_DATE_EPOCH OUTPUT_DIR

Build every release asset (the manager, the core and each first-party plugin)
for every platform in scripts/platforms.txt into OUTPUT_DIR, with the install
scripts and one SHA256SUMS naming every archive and both scripts.
EOF2
}

fail() {
  printf 'release-assets: %s\n' "$*" >&2
  exit 1
}

if [[ $# -ne 4 ]]; then
  usage
  exit 2
fi

version=$1
commit=$2
source_epoch=$3
output_dir=$4

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
platforms_file=${TEAMUP_RELEASE_PLATFORMS_FILE:-$script_dir/platforms.txt}
[[ -f $platforms_file ]] || fail "cannot locate the platform list: $platforms_file"

mkdir -p -- "$output_dir"
output_dir=$(CDPATH= cd -- "$output_dir" && pwd)
[[ -z $(ls -A -- "$output_dir") ]] || fail "output directory is not empty: $output_dir"

stage=$(mktemp -d "${TMPDIR:-/tmp}/teamup-release-assets.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
assets_dir=$stage/assets
mkdir -- "$assets_dir"

built=0
while read -r platform; do
  [[ -n $platform && $platform != \#* ]] || continue
  platform_dir=$stage/$platform
  "$script_dir/build-release.sh" "$version" "$commit" "$source_epoch" "$platform_dir" "$platform" >/dev/null
  for plugin in webui session-manager; do
    "$script_dir/build-plugin-release.sh" "$plugin" "$version" "$commit" "$source_epoch" "$platform_dir" "$platform" >/dev/null
  done
  # The per-platform SHA256SUMS is replaced by the one over every platform.
  rm -f -- "$platform_dir/SHA256SUMS"
  mv -- "$platform_dir"/* "$assets_dir"/
  built=$((built + 1))
done <"$platforms_file"
[[ $built -gt 0 ]] || fail "no platform in $platforms_file"

# Both one-line installers ship with every release.
cp -- "$script_dir/install.sh" "$assets_dir/install.sh"
chmod 0755 -- "$assets_dir/install.sh"
cp -- "$script_dir/install.ps1" "$assets_dir/install.ps1"

(
  cd -- "$assets_dir"
  LC_ALL=C sha256sum teamup*.tar.gz teamup*.tar.gz.sha256 install.sh install.ps1 >SHA256SUMS
)
mv -- "$assets_dir"/* "$output_dir"/
ls -- "$output_dir"

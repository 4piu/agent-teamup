#!/usr/bin/env bash

set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage: scripts/build-plugin-release.sh PLUGIN VERSION COMMIT SOURCE_DATE_EPOCH OUTPUT_DIR

Build one deterministic Linux x86-64 first-party Teamup plugin artifact.

PLUGIN is webui, session-manager, or discord-bridge.
VERSION must be an unprefixed semantic version such as 1.2.3 or 1.2.3-rc.1.
COMMIT must be the full lowercase 40-character Git commit.
SOURCE_DATE_EPOCH must be that commit's non-negative Unix timestamp.

The repository root must contain the selected project LICENSE. Official
artifacts require every exact declared toolchain. Set
TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH=1 only for local conformance testing;
artifacts produced with that override are not eligible for publication.
EOF
}

fail() {
  printf 'build-plugin-release: %s\n' "$*" >&2
  exit 1
}

if [[ $# -ne 5 ]]; then
  usage
  exit 2
fi

plugin=$1
version=$2
commit=$3
source_epoch=$4
output_dir=$5

case "$plugin" in
  webui)
    binary_name=teamup-webui
    plugin_id=teamup.webui
    component_kind=client
    ;;
  session-manager)
    binary_name=teamup-session-manager
    plugin_id=teamup.session-manager
    component_kind=service
    ;;
  discord-bridge)
    binary_name=teamup-discord-bridge
    plugin_id=teamup.discord-bridge
    component_kind=service
    ;;
  *) fail "PLUGIN must be webui, session-manager, or discord-bridge" ;;
esac

[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$ ]] ||
  fail "VERSION must be an unprefixed semantic version without build metadata"
[[ $commit =~ ^[0-9a-f]{40}$ ]] ||
  fail "COMMIT must be 40 lowercase hexadecimal characters"
[[ $source_epoch =~ ^(0|[1-9][0-9]*)$ ]] ||
  fail "SOURCE_DATE_EPOCH must be a non-negative integer"

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)
module_dir=$repo_dir/plugins/$plugin
manifest_source=$module_dir/manifest.json
notice_source=$module_dir/THIRD_PARTY_NOTICES.txt
license_source=$repo_dir/LICENSE

[[ -f $module_dir/go.mod ]] || fail "cannot locate plugin module: $plugin"
[[ -f $manifest_source ]] || fail "cannot locate plugin manifest: $plugin"
[[ -s $notice_source && -f $notice_source ]] ||
  fail "plugin third-party notice inventory is missing: $notice_source"
[[ -s $license_source && -f $license_source ]] ||
  fail "repository LICENSE must exist before completing a plugin archive"

for command_name in go date install tar gzip sha256sum file ldd mktemp cmp cp sed grep awk; do
  command -v "$command_name" >/dev/null 2>&1 || fail "required command not found: $command_name"
done

declared_go=$(awk '$1 == "go" { print "go" $2; exit }' "$module_dir/go.mod")
[[ -n $declared_go ]] || fail "plugin go.mod does not declare a Go version"
actual_go=$(GOTOOLCHAIN=local go env GOVERSION)
toolchain_override=${TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH:-0}
if [[ $actual_go != "$declared_go" ]]; then
  if [[ $toolchain_override != 1 ]]; then
    fail "toolchain is $actual_go; official release requires $declared_go"
  fi
  printf 'build-plugin-release: warning: local conformance override uses %s, not %s; do not publish this artifact\n' \
    "$actual_go" "$declared_go" >&2
fi

if [[ $plugin == webui ]]; then
  for command_name in node npm diff; do
    command -v "$command_name" >/dev/null 2>&1 || fail "required Web UI command not found: $command_name"
  done
  actual_node=$(node --version)
  actual_npm=$(npm --version)
  if [[ $actual_node != v22.23.2 || $actual_npm != 10.9.8 ]]; then
    if [[ $toolchain_override != 1 ]]; then
      fail "Web UI toolchain is Node $actual_node/npm $actual_npm; official release requires Node v22.23.2/npm 10.9.8"
    fi
    printf 'build-plugin-release: warning: local conformance override uses Node %s/npm %s; do not publish this artifact\n' \
      "$actual_node" "$actual_npm" >&2
  fi
fi

date -u -d "@$source_epoch" '+%Y-%m-%dT%H:%M:%SZ' >/dev/null ||
  fail "SOURCE_DATE_EPOCH is outside the supported date range"
artifact="${binary_name}_${version}_linux_amd64.tar.gz"
bundle="${binary_name}_${version}_linux_amd64"
checksum="${artifact}.sha256"

mkdir -p -- "$output_dir"
output_dir=$(CDPATH= cd -- "$output_dir" && pwd)
[[ ! -e $output_dir/$artifact ]] || fail "output already exists: $output_dir/$artifact"
[[ ! -e $output_dir/$checksum ]] || fail "output already exists: $output_dir/$checksum"

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/teamup-plugin-release.XXXXXXXX")
cleanup() {
  rm -rf -- "$work_dir"
}
abort() {
  trap - EXIT HUP INT TERM
  cleanup
  exit 130
}
trap cleanup EXIT
trap abort HUP INT TERM

if [[ $plugin == webui ]]; then
  tracked_assets=$work_dir/tracked-assets
  mkdir -p -- "$tracked_assets"
  cp -a -- "$module_dir/assets/." "$tracked_assets/"
  (
    cd -- "$module_dir"
    npm ci --ignore-scripts
    npm run build
  )
  diff -qr -- "$tracked_assets" "$module_dir/assets" >/dev/null ||
    fail "source-tracked Web UI assets differ from the exact locked production build"
fi

generated_notice=$work_dir/generated-notices
"$repo_dir/scripts/generate-plugin-notices.sh" "$plugin" "$generated_notice"
cmp -s "$notice_source" "$generated_notice" ||
  fail "plugin third-party notice inventory is stale; regenerate it before building a release"

stage_parent=$work_dir/stage
stage_dir=$stage_parent/$bundle
mkdir -p -- "$stage_dir"
chmod 0755 -- "$stage_parent" "$stage_dir"
binary=$stage_dir/$binary_name

(
  cd -- "$module_dir"
  env \
    CGO_ENABLED=0 \
    GOARCH=amd64 \
    GOENV=off \
    GOEXPERIMENT= \
    GOFLAGS= \
    GOOS=linux \
    GOAMD64=v1 \
    GOTOOLCHAIN=local \
    GOWORK=off \
    SOURCE_DATE_EPOCH=$source_epoch \
    go build -buildvcs=false -trimpath -ldflags='-s -w -buildid=' -o "$binary" "./cmd/$binary_name"
)
chmod 0755 -- "$binary"

manifest=$stage_dir/manifest.json
development_version='"plugin_version": "0.1.0-dev"'
[[ $(grep -F -c -- "$development_version" "$manifest_source") -eq 1 ]] ||
  fail "source manifest must contain exactly one development plugin_version"
sed "s/\"plugin_version\": \"0.1.0-dev\"/\"plugin_version\": \"$version\"/" \
  "$manifest_source" >"$manifest"
grep -Fq -- "\"plugin_id\": \"$plugin_id\"" "$manifest" || fail "stamped manifest has unexpected plugin_id"
grep -Fq -- "\"component_kind\": \"$component_kind\"" "$manifest" || fail "stamped manifest has unexpected component_kind"
grep -Fq -- "\"plugin_version\": \"$version\"" "$manifest" || fail "stamped manifest has unexpected plugin_version"
grep -Fq -- "\"executable\": \"$binary_name\"" "$manifest" || fail "stamped manifest has unexpected entrypoint"
grep -Fq -- '"min": 1' "$manifest" || fail "stamped manifest has unexpected minimum protocol"
grep -Fq -- '"max": 1' "$manifest" || fail "stamped manifest has unexpected maximum protocol"

install -m 0644 -- "$license_source" "$stage_dir/LICENSE"
install -m 0644 -- "$notice_source" "$stage_dir/THIRD_PARTY_NOTICES.txt"
chmod 0644 -- "$manifest"

file_description=$(file --brief "$binary")
grep -q 'ELF 64-bit LSB.*x86-64.*statically linked' <<<"$file_description" ||
  fail "built plugin executable is not a static Linux x86-64 ELF"
grep -q ', stripped$' <<<"$file_description" || fail "built plugin executable is not stripped"
if ldd "$binary" >"$work_dir/ldd.stdout" 2>"$work_dir/ldd.stderr"; then
  fail "built plugin executable unexpectedly has dynamic dependencies"
fi

archive_tmp=$work_dir/$artifact
TZ=UTC tar \
  --sort=name \
  --format=ustar \
  --owner=0 \
  --group=0 \
  --numeric-owner \
  --mtime="@$source_epoch" \
  -C "$stage_parent" \
  -cf - "$bundle" | gzip -n -9 >"$archive_tmp"

checksum_tmp=$work_dir/$checksum
(
  cd -- "$work_dir"
  sha256sum "$artifact" >"$checksum"
)

mv -- "$archive_tmp" "$output_dir/$artifact"
mv -- "$checksum_tmp" "$output_dir/$checksum"
trap - EXIT HUP INT TERM
rm -rf -- "$work_dir"

printf '%s\n' "$output_dir/$artifact"
printf '%s\n' "$output_dir/$checksum"

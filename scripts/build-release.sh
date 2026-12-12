#!/usr/bin/env bash

set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage: scripts/build-release.sh VERSION COMMIT SOURCE_DATE_EPOCH OUTPUT_DIR PLATFORM

Build separate deterministic Teamup manager and core artifacts for one platform.

PLATFORM is <GOOS>_<GOARCH> and must be a line of scripts/platforms.txt. The
build is a pure-Go cross-compilation, so any listed platform builds on Linux.

VERSION must be an unprefixed semantic version such as 1.2.3 or 1.2.3-rc.1.
COMMIT must be the full lowercase 40-character Git commit.
SOURCE_DATE_EPOCH must be that commit's non-negative Unix timestamp.

Official artifacts require the exact Go version declared by go.mod. Set
TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH=1 only for local conformance testing;
artifacts produced with that override are not eligible for publication.
EOF
}

fail() {
  printf 'build-release: %s\n' "$*" >&2
  exit 1
}

if [[ $# -ne 5 ]]; then
  usage
  exit 2
fi

version=$1
commit=$2
source_epoch=$3
output_dir=$4
platform=$5

[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$ ]] ||
  fail "VERSION must be an unprefixed semantic version without build metadata"
[[ $commit =~ ^[0-9a-f]{40}$ ]] ||
  fail "COMMIT must be 40 lowercase hexadecimal characters"
[[ $source_epoch =~ ^(0|[1-9][0-9]*)$ ]] ||
  fail "SOURCE_DATE_EPOCH must be a non-negative integer"

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)
[[ -f $repo_dir/go.mod ]] || fail "cannot locate repository go.mod"

platforms_file=${TEAMUP_RELEASE_PLATFORMS_FILE:-$repo_dir/scripts/platforms.txt}
[[ -f $platforms_file ]] || fail "cannot locate the platform list: $platforms_file"
grep -qxF -- "$platform" "$platforms_file" ||
  fail "PLATFORM $platform is not listed in scripts/platforms.txt"
goos=${platform%%_*}
goarch=${platform#*_}
exe=""
[[ $goos == windows ]] && exe=".exe"
host_platform=$(GOTOOLCHAIN=local go env GOHOSTOS)_$(GOTOOLCHAIN=local go env GOHOSTARCH)

for command_name in go date install tar gzip sha256sum file ldd mktemp cmp; do
  command -v "$command_name" >/dev/null 2>&1 || fail "required command not found: $command_name"
done

declared_go=$(awk '$1 == "go" { print "go" $2; exit }' "$repo_dir/go.mod")
[[ -n $declared_go ]] || fail "go.mod does not declare a Go version"
actual_go=$(GOTOOLCHAIN=local go env GOVERSION)
if [[ $actual_go != "$declared_go" ]]; then
  if [[ ${TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH:-0} != 1 ]]; then
    fail "toolchain is $actual_go; official release requires $declared_go"
  fi
  printf 'build-release: warning: local conformance override uses %s, not %s; do not publish this artifact\n' \
    "$actual_go" "$declared_go" >&2
fi

build_time=$(date -u -d "@$source_epoch" '+%Y-%m-%dT%H:%M:%SZ') ||
  fail "SOURCE_DATE_EPOCH is outside the supported date range"
manager_artifact="teamup_${version}_${platform}.tar.gz"
core_artifact="teamup-core_${version}_${platform}.tar.gz"

mkdir -p -- "$output_dir"
output_dir=$(CDPATH= cd -- "$output_dir" && pwd)
[[ ! -e $output_dir/$manager_artifact ]] || fail "output already exists: $output_dir/$manager_artifact"
[[ ! -e $output_dir/$core_artifact ]] || fail "output already exists: $output_dir/$core_artifact"
[[ ! -e $output_dir/SHA256SUMS ]] || fail "output already exists: $output_dir/SHA256SUMS"

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/teamup-release.XXXXXXXX")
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

stage_dir=$work_dir/stage
mkdir -p -- "$stage_dir"
binary=$stage_dir/teamup-core$exe
manager=$stage_dir/teamup$exe
module=github.com/4piu/agent-teamup/internal/buildinfo
ldflags="-s -w -buildid= -X ${module}.Version=${version} -X ${module}.Commit=${commit} -X ${module}.BuildTime=${build_time}"

"$repo_dir/scripts/generate-base-notices.sh" "$work_dir/generated-notices"
cmp -s "$repo_dir/internal/notices/THIRD_PARTY_NOTICES.txt" "$work_dir/generated-notices" ||
  fail "third-party notice inventory is stale; regenerate it before building a release"

(
  cd -- "$repo_dir"
  export CGO_ENABLED=0 GOARCH=$goarch GOENV=off GOEXPERIMENT= GOFLAGS= GOOS=$goos
  export GOAMD64=v1 GOTOOLCHAIN=local GOWORK=off SOURCE_DATE_EPOCH="$source_epoch"
  go build -buildvcs=false -trimpath -ldflags="$ldflags" -o "$binary" ./cmd/teamup-core
  go build -buildvcs=false -trimpath -ldflags="$ldflags" -o "$manager" ./cmd/teamup
)
chmod 0755 -- "$binary"
chmod 0755 -- "$manager"

if [[ $platform == "$host_platform" ]]; then
  expected_json="{\"name\":\"teamup\",\"version\":\"${version}\",\"commit\":\"${commit}\",\"build_time\":\"${build_time}\"}"
  actual_json=$($binary version --json)
  [[ $actual_json == "$expected_json" ]] || fail "built executable reports unexpected version metadata"
  # Probe the default channel independently of the build user's settings.
  manager_json=$(cd -- "$work_dir" && XDG_CONFIG_HOME="$work_dir/config" "$manager" version --json)
  # The standalone manager also states whether its build can be trusted to name one
  # exact tree (internal/buildinfo.CurrentIdentity); a release stamped with its full
  # commit and built with -buildvcs=false is clean.
  expected_manager_object="${expected_json%\}},\"dirty\":false,\"channel\":\"stable\",\"update_handover\":true}"
  expected_manager_json="{\"schema_version\":1,\"manager\":$expected_manager_object,\"core_status\":\"no_project\"}"
  [[ $manager_json == "$expected_manager_json" ]] || fail "built standalone manager reports unexpected version metadata"
  $binary licenses >"$work_dir/embedded-notices"
  cmp -s "$repo_dir/internal/notices/THIRD_PARTY_NOTICES.txt" "$work_dir/embedded-notices" ||
    fail "built executable reports unexpected third-party notices"

  file_description=$(file --brief "$binary")
  grep -q 'ELF 64-bit LSB.*x86-64.*statically linked' <<<"$file_description" ||
    fail "built executable is not a static Linux x86-64 ELF"
  grep -q ', stripped$' <<<"$file_description" || fail "built executable is not stripped"
  if ldd "$binary" >"$work_dir/ldd.stdout" 2>"$work_dir/ldd.stderr"; then
    fail "built executable unexpectedly has dynamic dependencies"
  fi
  manager_description=$(file --brief "$manager")
  grep -q 'ELF 64-bit LSB.*x86-64.*statically linked' <<<"$manager_description" ||
    fail "built manager is not a static Linux x86-64 ELF"
  grep -q ', stripped$' <<<"$manager_description" || fail "built manager is not stripped"
  if ldd "$manager" >"$work_dir/manager-ldd.stdout" 2>"$work_dir/manager-ldd.stderr"; then
    fail "built manager unexpectedly has dynamic dependencies"
  fi
else
  # A cross-built executable can't run here; check it is the right kind.
  case "$platform" in
    linux_*) want_kind='ELF 64-bit' ;;
    darwin_arm64) want_kind='Mach-O 64-bit arm64' ;;
    windows_*) want_kind='PE32+ executable' ;;
    *) fail "unsupported platform $platform" ;;
  esac
  for built in "$binary" "$manager"; do
    grep -q -- "$want_kind" <<<"$(file --brief "$built")" ||
      fail "built executable is not a $want_kind executable for $platform"
  done
fi

manager_archive_tmp=$work_dir/$manager_artifact
TZ=UTC tar \
  --sort=name \
  --format=ustar \
  --owner=0 \
  --group=0 \
  --numeric-owner \
  --mode=0755 \
  --mtime="@$source_epoch" \
  -C "$stage_dir" \
  -cf - "teamup$exe" | gzip -n -9 >"$manager_archive_tmp"

core_archive_tmp=$work_dir/$core_artifact
TZ=UTC tar \
  --sort=name \
  --format=ustar \
  --owner=0 \
  --group=0 \
  --numeric-owner \
  --mode=0755 \
  --mtime="@$source_epoch" \
  -C "$stage_dir" \
  -cf - "teamup-core$exe" | gzip -n -9 >"$core_archive_tmp"

checksum_tmp=$work_dir/SHA256SUMS
(
  cd -- "$work_dir"
  sha256sum "$manager_artifact" "$core_artifact" >SHA256SUMS
)

mv -- "$manager_archive_tmp" "$output_dir/$manager_artifact"
mv -- "$core_archive_tmp" "$output_dir/$core_artifact"
mv -- "$checksum_tmp" "$output_dir/SHA256SUMS"
trap - EXIT HUP INT TERM
rm -rf -- "$work_dir"

printf '%s\n' "$output_dir/$manager_artifact"
printf '%s\n' "$output_dir/$core_artifact"
printf '%s\n' "$output_dir/SHA256SUMS"

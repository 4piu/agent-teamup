#!/bin/sh

set -eu
umask 077

usage() {
  cat >&2 <<'EOF'
Usage:
  install.sh install VERSION
  install.sh uninstall

Environment:
  TEAMUP_INSTALL_DIR       Destination directory (default: $HOME/.local/bin)
  TEAMUP_RELEASE_BASE_URL  Release root (default: GitHub releases/download)

An explicit version is always required for installation. Upgrades and
downgrades use the same install command. Uninstall removes only the Teamup
executable and preserves all project, XDG, plugin, and credential state.
EOF
}

fail() {
  printf 'teamup-installer: %s\n' "$*" >&2
  exit 1
}

require_command() {
  command -v "$1" >/dev/null 2>&1 || fail "required command not found: $1"
}

if [ "${TEAMUP_INSTALL_DIR+x}" = x ]; then
  install_dir=$TEAMUP_INSTALL_DIR
else
  [ -n "${HOME:-}" ] || fail "HOME is unset; set TEAMUP_INSTALL_DIR explicitly"
  install_dir=$HOME/.local/bin
fi
[ -n "$install_dir" ] || fail "TEAMUP_INSTALL_DIR must not be empty"
target=$install_dir/teamup

probe_teamup() {
  probe_path=$1
  probe_version=${2:-}
  probe_output=$(timeout 5 "$probe_path" version --json 2>/dev/null) || return 1
  if [ -n "$probe_version" ]; then
    printf '%s' "$probe_output" | grep -Fq \
      "\"name\":\"teamup\",\"version\":\"$probe_version\"," || return 1
  else
    printf '%s' "$probe_output" | grep -Fq '"name":"teamup","version":' || return 1
  fi
}

classify_existing_target() {
  if [ -L "$target" ]; then
    fail "refusing symbolic-link target: $target"
  fi
  if [ -d "$target" ]; then
    fail "refusing directory target: $target"
  fi
  if [ -e "$target" ]; then
    [ -f "$target" ] || fail "refusing non-regular target: $target"
    probe_teamup "$target" || fail "refusing to replace a non-Teamup executable: $target"
  fi
}

cleanup_install() {
  if [ -n "${stage_target:-}" ]; then
    rm -f -- "$stage_target"
  fi
  if [ -n "${work_dir:-}" ]; then
    rm -rf -- "$work_dir"
  fi
}

abort_install() {
  trap - EXIT HUP INT TERM
  cleanup_install
  exit 130
}

case ${1:-} in
  install)
    [ "$#" -eq 2 ] || {
      usage
      exit 2
    }
    version=$2
    printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$' ||
      fail "VERSION must be an unprefixed semantic version without build metadata"

    for command_name in awk chmod curl grep install mkdir mktemp mv rm sha256sum tar timeout; do
      require_command "$command_name"
    done
    classify_existing_target

    release_base=${TEAMUP_RELEASE_BASE_URL:-https://github.com/4piu/agent-teamup/releases/download}
    release_base=${release_base%/}
    [ -n "$release_base" ] || fail "TEAMUP_RELEASE_BASE_URL must not be empty"
    artifact=teamup_${version}_linux_amd64.tar.gz
    release_url=$release_base/v$version

    work_dir=$(mktemp -d "${TMPDIR:-/tmp}/teamup-install.XXXXXXXX")
    stage_target=
    trap cleanup_install EXIT
    trap abort_install HUP INT TERM

    curl -fsSL "$release_url/SHA256SUMS" -o "$work_dir/SHA256SUMS"
    curl -fsSL "$release_url/$artifact" -o "$work_dir/$artifact"

    checksum_count=$(awk -v name="$artifact" '$2 == name { count++ } END { print count + 0 }' "$work_dir/SHA256SUMS")
    [ "$checksum_count" -eq 1 ] || fail "checksum file must contain exactly one record for $artifact"
    checksum=$(awk -v name="$artifact" '$2 == name { print $1 }' "$work_dir/SHA256SUMS")
    printf '%s\n' "$checksum" | grep -Eq '^[0-9a-f]{64}$' || fail "release checksum is malformed"
    printf '%s  %s\n' "$checksum" "$artifact" >"$work_dir/SELECTED_SHA256SUM"
    (cd "$work_dir" && sha256sum -c SELECTED_SHA256SUM >/dev/null) || fail "release checksum verification failed"

    archive_entries=$(tar -tzf "$work_dir/$artifact") || fail "release archive cannot be listed"
    [ "$archive_entries" = teamup ] || fail "release archive must contain exactly one top-level file named teamup"
    mkdir "$work_dir/extract"
    tar -xzf "$work_dir/$artifact" -C "$work_dir/extract" -- teamup || fail "release archive extraction failed"
    extracted=$work_dir/extract/teamup
    [ -f "$extracted" ] && [ ! -L "$extracted" ] || fail "release teamup entry is not a regular file"
    chmod 0755 "$extracted"
    probe_teamup "$extracted" "$version" || fail "release executable reports unexpected identity or version"

    mkdir -p -- "$install_dir"
    classify_existing_target
    stage_target=$(mktemp "$install_dir/.teamup.install.XXXXXXXX")
    install -m 0755 "$extracted" "$stage_target"
    classify_existing_target
    mv -fT -- "$stage_target" "$target"
    stage_target=

    trap - EXIT HUP INT TERM
    cleanup_install
    printf 'installed teamup %s to %s\n' "$version" "$target"
    ;;
  uninstall)
    [ "$#" -eq 1 ] || {
      usage
      exit 2
    }
    require_command grep
    require_command rm
    require_command timeout
    if [ ! -e "$target" ] && [ ! -L "$target" ]; then
      printf 'teamup is not installed at %s\n' "$target"
      exit 0
    fi
    classify_existing_target
    rm -f -- "$target"
    printf 'uninstalled teamup from %s; project and user state were preserved\n' "$target"
    ;;
  *)
    usage
    exit 2
    ;;
esac

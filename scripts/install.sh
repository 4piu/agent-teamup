#!/bin/sh
set -eu

# Source-checkout installer for an explicit local executable.
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)
TEAMUP_INSTALL_CALLER_DIR=$(pwd -P)
export TEAMUP_INSTALL_CALLER_DIR
command -v go >/dev/null 2>&1 || {
  printf 'teamup-installer: Go is required for the local development installer\n' >&2
  exit 1
}
cd "$repo_root"
exec go run ./scripts/install-local.go "$@"

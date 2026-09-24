#!/bin/sh
set -eu

# The local development installer uses the same pin validation as Teamup.
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)
command -v go >/dev/null 2>&1 || {
  printf 'teamup-installer: Go is required for the local development installer\n' >&2
  exit 1
}
cd "$repo_root"
exec go run ./scripts/install-local.go "$@"

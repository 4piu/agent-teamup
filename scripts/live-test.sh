#!/usr/bin/env bash
# Run selected live harness tests from scripts/live-tests.tsv. Start with
# --dry-run: it prints rows, gates, models and declared turns without spending.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
# Run the binary directly so the caller gets the runner's exit code.
runner_dir="$(mktemp -d "${TMPDIR:-/tmp}/teamup-livetest.XXXXXX")"
trap 'rm -f -- "$runner_dir/livetest"; rmdir -- "$runner_dir"' EXIT
go build -o "$runner_dir/livetest" ./scripts/livetest
"$runner_dir/livetest" "$@"

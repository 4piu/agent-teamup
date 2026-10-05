#!/usr/bin/env bash
# Run selected live harness tests from scripts/live-tests.tsv. Start with
# --dry-run: it prints rows, gates, models and declared turns without spending.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
exec go run ./scripts/livetest "$@"

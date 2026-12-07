#!/usr/bin/env bash
set -euo pipefail
: "${ROOM_SETTINGS_BINARY:?exact scratch core required}"
: "${ROOM_SETTINGS_MANAGER_BINARY:?exact scratch CLI/bridge manager required}"
evidence=/home/foo/teamup-logs/settings-owner/acceptance
log=${ROOM_SETTINGS_LOG:?fresh full evidence log path required}
[[ $log == "$evidence"/* && ! -e $log ]] || { printf '%s\n' 'Refusing existing or out-of-scope log' >&2; exit 1; }
filter=${ROOM_SETTINGS_FILTER:-'^TestExistingConnectorKeepsEffectiveBudgetUntilRestart$'}
{
  printf 'Command: ROOM_SETTINGS_BINARY=%q ROOM_SETTINGS_MANAGER_BINARY=%q timeout 900s go test -tags acceptance -run %q -count=1 -v ./acceptance/room-settings-restart\n' "$ROOM_SETTINGS_BINARY" "$ROOM_SETTINGS_MANAGER_BINARY" "$filter"
  printf 'Tester commit: '; git rev-parse HEAD
  printf 'Product base: f674f0e803bf2efcc03bf2e405db1e547c7519a7\n'
  timeout 900s go test -tags acceptance -run "$filter" -count=1 -v ./acceptance/room-settings-restart
} 2>&1 | tee "$log"

#!/usr/bin/env bash
set -euo pipefail
: "${AT188_BINARY:?exact scratch core required}"
: "${AT188_MANAGER_BINARY:?exact scratch CLI/bridge manager required}"
evidence=/home/foo/teamup-logs/settings-owner/acceptance
log=${AT188_LOG:?fresh full evidence log path required}
[[ $log == "$evidence"/* && ! -e $log ]] || { printf '%s\n' 'Refusing existing or out-of-scope log' >&2; exit 1; }
filter=${AT188_FILTER:-'^TestExistingConnectorKeepsEffectiveBudgetUntilRestart$'}
{
  printf 'Command: AT188_BINARY=%q AT188_MANAGER_BINARY=%q timeout 900s go test -tags acceptance -run %q -count=1 -v ./acceptance/at188\n' "$AT188_BINARY" "$AT188_MANAGER_BINARY" "$filter"
  printf 'Tester commit: '; git rev-parse HEAD
  printf 'Product base: f674f0e803bf2efcc03bf2e405db1e547c7519a7\n'
  timeout 900s go test -tags acceptance -run "$filter" -count=1 -v ./acceptance/at188
} 2>&1 | tee "$log"

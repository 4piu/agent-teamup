# AT-185 (retired by P4f)

AT-185 tested message content carried in wake-ups. P4f removed the wake route,
so its cases were deleted as obsolete (P4f contract, "Tests the removal deletes
or moves").

One case remains: `TestManagedCodexIdleStartAndBusySteerKeepTheirDistinctPayloads`
is ratchet `integration` for P6-2a (owner 2026-10-30). Mechanism: wake route
removed by P4f before its replacement. Nothing restores it here; P6-2a rebuilds
it on the managed link and the landing port.

Builds it needs, from the same product commit:

```sh
go build -o "$OUT/teamup-core" ./cmd/teamup-core
go build -o "$OUT/teamup-manager" ./cmd/teamup
go -C plugins/session-manager build -o "$OUT/teamup-session-manager" ./cmd/teamup-session-manager
go -C conformance/fixture-codex-app-server build -o "$OUT/fixture-codex-app-server" .
AT185_BINARY="$OUT/teamup-core" AT185_MANAGER_BINARY="$OUT/teamup-manager" \
AT185_SESSION_MANAGER_BINARY="$OUT/teamup-session-manager" \
AT185_CODEX_FIXTURE_BINARY="$OUT/fixture-codex-app-server" \
  go test -tags acceptance -count=1 -v ./acceptance/at185
```

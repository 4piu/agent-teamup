# Deferred Discord evidence

Changelog: 2026-11-01 — move the deferred Discord process cases and live runner out of active conformance collection under the approved test-suite cleanup.

These files are dormant evidence. The `.go.txt` suffix prevents Go test collection. Their assertions and the shell runner are preserved unchanged.

Original paths:

- `conformance/discord_bridge_process_test.go` → `discord_bridge_process_test.go.txt`
- `conformance/discord_live_runner_test.go` → `discord_live_runner_test.go.txt`
- `conformance/testdata/r7d_discord_live_gate.sh` → `r7d_discord_live_gate.sh`

The source files reference the runner through its original `conformance/testdata/` path. Restoring this evidence to executable tests requires restoring those original paths and reconciling the current Discord contract and harness. Merely renaming or running these files does not establish current acceptance. Shared conformance helpers remain in active source where still used.

`server_status_helper.go.txt` preserves the shared `serverStatus` helper originally in the removed `conformance/session_manager_work_holds_test.go`; the dormant Discord cases still call it.

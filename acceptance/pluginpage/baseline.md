# PLUGINPAGE first-failure evidence

## Changelog

- 2026-11-10: first product assertion failure retained.

Product base: `2c0b7c1d1be15db3d4cfac6cb010db1cd3e088ab`.
Tester commit run: `2e5afef7e0489165a6e913d0bcf09fb359585fce`.
Command: `python3 acceptance/pluginpage/run.py --project=desktop --grep='A-1 none'`.

Result: 1 failed, 0 retried. Real core and real Web UI connected, both Web UI
and Managed agents appeared. The missing release-line assertion failed:
`getByRole('status').filter({hasText: 'No Teamup releases are available yet.'})`
never became visible (12 s assertion timeout).

Evidence: `teamup-work/logs/pluginpage/20261110T201844Z/`: `test.log`,
`manifest.json`, `input-hashes.json`, `build.log`, `test-results/` (trace,
screenshot, error context), and `rooms/*/cleanup.json`.

The earlier `20261110T201809Z` run was a fixture setup failure (missing external
evidence parent), fixed in 2e5afef7. It is preserved separately and is not a
product failure or an acceptance round. No baseline assertion has been weakened.
A-2..A-5 have not run and no acceptance verdict is issued. Full exact-head
acceptance waits for the reviewed composed candidates.

Cleanup: both run containers and scratch roots removed; second run confirmed
its owned room stopped and unreachable and its foreground Web UI exited.
Logs/traces retained until installation and live smoke; tester worktree and
branch retained for remaining cases and acceptance.

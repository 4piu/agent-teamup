# PLUGINPAGE first-failure evidence

## Changelog

- 2026-11-10: retain A-2..A-5 first product failures and distinguish source/sandbox setup corrections.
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
Additional first product failures on the same unchanged product base:

| Case | Exact tester head | Command filter (same runner, desktop) | First product failure | Evidence suffix |
|---|---|---|---|---|
| A-2 | `00e7ad712dc57ce3cb04038b263e7b0a3ea38ebf` | `--grep='A-2'` | Managed agents has no Update to 0.2.0 button (click reaches 120 s test limit). | `20261110T204057Z` |
| A-3 | `8abe086a92b0d4c5b48c2dbc17a8f8a5c59e7de0` | `--grep='A-[35]'` | Protected command-line update notes are absent. | `20261110T204357Z` |
| A-4 | `0ad7439c6ffebf87f1050f859d51e4ccee720f12` | `--grep='A-4'` | Protected source-copy Discord bridge row has no Remove button. | `20261110T203730Z` |
| A-5 | `8abe086a92b0d4c5b48c2dbc17a8f8a5c59e7de0` | `--grep='A-[35]'` | Managed agents has no Update to 0.2.0 button. | `20261110T204357Z` |

Each suffix is under `teamup-work/logs/pluginpage/`, with the exact command,
input hashes, resource/memory samples, traces/screenshots and cleanup records.
No run retried a test automatically. The A-3/A-5 run used two isolated workers.

A-2/A-4 positive controls passed first: actual `install --from` provenance,
real source-installed core/client, model-free agents through the real managed
connector, pairing/connection and served shipping-asset identity. A-2 also
proved both tabs connected, real native conversation identities and the client
executable in the 0.1.0-dev bundle. A-4 created durable addressed history, enabled
the bridge, protected/stopped/copied the project and restarted its agents.
The bridge was never connected to Discord or replaced by a fake bridge.

Earlier source-copy/bubblewrap attempts are setup evidence only: absent `bin`,
copy permissions, missing nested dependency mountpoint, an unmapped root owner
in the user namespace, an unaddressed history fixture, capability probes mixed
with native launches, and inspection of only the Go leader thread's children.
The 20261110T203351Z attempt stopped at the resource floor (load >= 12) and
has no verdict. A private tmpfs root now preserves Teamup's trust checks;
all test network activity stays inside bubblewrap's separate network namespace.
Original failures and setup records remain unchanged.

Only the first reachable assertion of each journey has run on the base;
post-mutation lifecycle, preservation and replay checks await the candidate.
No acceptance verdict is issued. Full exact-head acceptance waits for the
reviewed composed candidates and runs A-1..A-5 once.

Cleanup: run manifests confirm every owned container and scratch root removed;
room cleanup records show stopped/unreachable rooms and exited foreground clients.
Logs/traces are retained until installation and live smoke. The clean tester
worktree/branch remain for composition and final acceptance.

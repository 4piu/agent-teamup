# PLUGINPAGE acceptance cases (AT-231)

## Changelog

- 2026-11-10: apply Alice's client selection, version and notice rulings; source-installed fixtures and bubblewrap for A-4.
- 2026-11-10: initial tester case list at base 2c0b7c1d.

All browser journeys use a real room, installed shipping assets, real Web UI proxy,
and an HTTPS fake release server selected by PP-12. Runs use the pinned Playwright
container, no retries, disposable profiles and scratch projects. Nothing uses the live room.

| Case | Person's journey and required observations | Rules |
|---|---|---|
| A-1 | Open Settings > Plugins on desktop and phone with releases absent (404), unreachable, rate limited (429), and available. Check exact release-line text, retry to recover, installed rows and working Enable/Disable and Remove in every state; Web UI has neither Disable nor Remove. On phone buttons are at least 44 px high, actions wrap and no horizontal overflow occurs. | PP-1, PP-11; layout |
| A-2 | In a source-installed scratch room, start two managed agents, update Managed agents from 0.1.0-dev to 0.2.0, install Discord bridge 0.2.0 without an account, update Web UI, with two browser tabs open on one foreground client, then restart that client and the room. Check confirmation text and impact lines, Updating within one second, disabled actions, version lines, worker conversation identity/restart behavior, the bridge's actual start result and row state, and the Web UI answer's exact terminal-restart note. Check its selected 0.2.0 executable after terminal restart and the reloaded page; the room never restarts a client. Selection preserves the same client PID and old executable and both tabs remain connected; terminal restart selects the 0.2.0 executable and both tabs work after reload. | PP-4..PP-6, PP-9; confirmations |
| A-3 | With available newer releases in any project, check no command-line note anywhere, Update to and Available shown, `GET /v1/plugin-releases` holding exactly `releases_state` and `plugins`, and a direct install request not refused with 409 project_protected. | N-4, N-5 |
| A-4 | Inside bubblewrap only, remove an enabled source-installed Discord bridge from a scratch copy containing source-installed Web UI/Managed agents, members and history. Check exact confirmation, Removing feedback, selection gone in page and CLI, settings byte identity, other plugins and member/history preservation after room restart. | PP-8, PP-9 |
| A-5 | Drop the install answer through a fault proxy while a real installation is running. Check exact lost-answer text and current plugins reread, no automatic resend, manual Retry with the same key/body, first answer replay, and exactly one selection revision increment. | PP-7, PP-10 |

A-1..A-5 are executable in this tester checkpoint. A-1's absent-release
journey failed as expected on the base; A-2..A-5 also reached their first
missing-feature assertions after setup positive controls (see baseline.md). Alice resolved
the two-client lock conflict in place: A-2 uses two tabs on one client.
No Discord account or fake Discord is used. This list is not an acceptance verdict.

The spec's U-1..U-8 belong to the developers. C-1 remains the room handoff gate
assigned to Bob; conformance code is tester-owned per AGENTS.md.

Run command: `python3 acceptance/pluginpage/run.py [Playwright filters]`.
The runner builds committed assets as embedded, without rebuilding frontend assets.
Full acceptance waits for the reviewed final composition and runs A-1..A-5 once.
The runner records the resource floor during the browser run and container
peak memory/OOM state. Shared browser dependencies are
mounted read-only after matching the lockfile, with no worktree symlink needed.
The real launcher creates a source-installed, never-started seed via `install
--from` for the core and all three plugins. A-2/A-4 copy its installed artifacts
and provenance into independently initialized scratch identities; the page's
served JS/CSS must match the committed shipping assets. A-4 stops its seeded
room and copies that project (same identity, members and history) before Remove.
Every run is inside bubblewrap with a separate network namespace, read-only root,
private writable scratch/evidence mounts, and no owner's home or credentials.

Cleanup: each run stops its scratch room/client/release server, removes scratch
profiles and the container, and retains logs/traces until installation and live smoke.

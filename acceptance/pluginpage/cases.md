# PLUGINPAGE acceptance cases (AT-231)

## Changelog

- 2026-11-10: initial tester case list at base 2c0b7c1d.

All browser journeys use a real room, installed shipping assets, real Web UI proxy,
and an HTTPS fake release server selected by PP-12. Runs use the pinned Playwright
container, no retries, disposable profiles and scratch projects. Nothing uses the live room.

| Case | Person's journey and required observations | Rules |
|---|---|---|
| A-1 | Open Settings > Plugins on desktop and phone with releases absent (404), unreachable, rate limited (429), and available. Check exact release-line text, retry to recover, installed rows and working Turn on/off and Remove in every state; Web UI has neither Turn off nor Remove. On phone buttons are at least 44 px high, actions wrap and no horizontal overflow occurs. | PP-1, PP-11; layout |
| A-2 | In an unprotected scratch room, start two managed agents, update Managed agents from 0.1.0-dev to 0.2.0, install Discord bridge 0.2.0, update Web UI, then restart the room. Check every confirmation text and impact line, Updating within one second, all actions disabled in flight, returned outcomes, versions, enablement, worker conversation identity and configured restart behavior; Web UI reports R-37 and Reload works. | PP-4..PP-6, PP-9; confirmations |
| A-3 | With a protected scratch project and available newer releases, check command-line notes, no Update or Available controls, and HTTP 409 project_protected before any release fetch on a direct install attempt. | PP-2, PP-11 |
| A-4 | Inside bubblewrap only, remove an enabled source-installed Discord bridge from a protected scratch copy containing source-installed Web UI/Managed agents, members and history. Check exact confirmation, Removing feedback, selection gone in page and CLI, settings byte identity, other plugins and member/history preservation after room restart. | PP-8, PP-9 |
| A-5 | Drop the install answer through a fault proxy while a real installation is running. Check exact lost-answer text and current plugins reread, no automatic resend, manual Retry with the same key/body, first answer replay, and exactly one selection revision increment. | PP-7, PP-10 |

A-1/A-3/A-5 are executable in this tester checkpoint. Only A-1's absent-release
journey has run (and failed as expected on the base). A-2/A-4 remain required;
their scripts follow in tester-only commits before final acceptance. A-2's client
restart oracle and the eligible Discord fixture are pending Alice's answer to
msg_rs5c4pycbp98pthwevqqj1n3v0. This list is not an acceptance verdict.

The spec's U-1..U-8 belong to the developers. C-1 remains the room handoff gate
assigned to Bob; conformance code is tester-owned per AGENTS.md.

Run command: `python3 acceptance/pluginpage/run.py [Playwright filters]`.
The runner builds committed assets as embedded, without rebuilding frontend assets.
Full acceptance waits for the reviewed final composition and runs A-1..A-5 once.
The runner now records the resource floor during the browser run and container
peak memory/OOM state; this telemetry addition has syntax validation only and
will be exercised at the next required run. Shared browser dependencies are
mounted read-only after matching the lockfile, with no worktree symlink needed.

Cleanup: each run stops its scratch room/client/release server, removes scratch
profiles and the container, and retains logs/traces until installation and live smoke.

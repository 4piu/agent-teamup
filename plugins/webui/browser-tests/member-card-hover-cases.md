# AT-351 browser case list

## Changelog

- 2026-11-29: first fail-before proved all eight B-1 failures and B-2 passed; B-3 starts from a short report so it opens above the bottom-edge avatar before content grows.
- 2026-11-29: tester-owned B-1 to B-3 cases and deterministic activity/growth fixture prepared on main d5922e6e.

Spec: `dev-notes/implementation/2026-11-29-at351-member-card-hover-claude.md`.
Cases: `plugins/webui/browser-tests/member-card-hover.spec.ts`.

| Case | Plain-English action and expected result | Rule |
|---|---|---|
| B-1 (eight independent cases) | At 1440 and 900 px, open the managed member's card by hovering its avatar. Move to each corner, 2 px inside its outer border and outside its content. Rest one second. The card stays visible at every corner. Record the hit target before moving; the geometric border-box oracle includes rounded corners. | HC-1 |
| B-2 | The mock managed worker publishes new activity text every 500 ms through the normal member event stream. Open its card, move onto its name, and rest two seconds. Verify at least four distinct activity texts rendered and the card stayed open. Move to verified empty page space with no focus in the card. A browser observer records removal within 400 ms of leaving and no reopening during three more seconds, while activity continues. Attach observation and fixture tick count. | HC-2, HC-3 |
| B-3 | Resize the viewport before opening so the real roster avatar is near its bottom edge. Open the card above it. Publish 24 usage-window lines through the member event stream. Its side, left edge and edge beside the avatar stay fixed, growth goes upward, and the card scrolls internally at its max height while staying within the viewport. Attach geometry and screenshot. | HC-3 |
| B-4 (existing cases; final acceptance) | Run existing member-card and members-list suites with these cases at the reviewed candidate. Include the required layout bounds and accessibility checks. | HC-2 |

The fixture changes mock data only; no native worker, model, live room or DOM styling changes. Its interval stops after each case and on mock reset, including assertion failures. The existing browser configuration serializes cases because its mock snapshot is shared.

Preparation checks (passed): `node --check browser-tests/member-hover-fixture.mjs`, `node --check browser-tests/mock-server.mjs`, and `node node_modules/typescript/bin/tsc --project tsconfig.at351.json --noEmit` from `plugins/webui`.

Fail-before command: from `plugins/webui`, use the pinned browser runner with its worktree-owned output directory: `TEAMUP_BROWSER_SHARDS=1 npm run test:browser -- member-card-hover.spec.ts --project=desktop --retries=0`. The first authorized run at tester head `6acaf5c7` on main base `d5922e6e` produced eight B-1 assertion failures, one B-2 pass (closed in 201.9 ms, no reopening), and one B-3 setup failure (the full initial report opened left). Its complete evidence is under `teamup-work/logs/at351/fail-before-6acaf5c7/`. The B-3 fixture correction clears optional initial runtime/context/observed fields so the initial card fits above the avatar; it preserves all growth, placement and scrolling assertions. Only B-3 is rerun for this correction. Dave released the run on 2026-11-29; use one spec at a time and load below 4.

Cleanup: keep test-at351 and its worktree for composition and acceptance until landing; preserve first-failure evidence until installation live smoke. Stop fixture timers and remove browser/container/server processes and the temporary dependency link before handoff. No native or model session is used.

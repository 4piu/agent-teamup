# P6-1 browser migration checkpoint

## Changelog

- 2026-10-29: first coherent checkpoint: P6 wire fixtures, R-46 caller cases, report/badge cases, and R-35 conversation withdrawal with surviving proxy assertions; assignment msg_11zawamp99zxgwhzgqa0y3as8m.

## Scope and sources

This is a partial tester checkpoint, not completion of the browser migration or acceptance. Branch `test-P6-1-browser` starts at `cd6e0887a58552ee5e47a3ffe2616d7b8e07e14b`. Product code, assets, allowlist and developer tests are unchanged.

Assigned contract: dev-notes `224302f897ff86fab8021b2b0b8468c5781343b4` and dismissal/CLI clarification `3b8cc45da790f2fac56a06f929bcf0a21abb3be2`; `implementation/2026-10-27-p6-worker-management-contract-claude.md`, R-35–R-37, R-46, and `implementation/interfaces/p6-1.yaml`. The currently read interface is byte-identical to 224302f; SHA-256 `8162eee45263a4d6994be9c00d9642ceb669e732adcd80018675f34282be64b7`. Case list `teamup-work/logs/P6/cases/P6-case-list.md`, SHA-256 `fee357d823b69ca4492c7f2275d1f0dae6482d7a7fd92adb5b06e67dc42a926f`. UI inventory/source: `6b38ec8fe89dfc7359385e95cb8c9a0624589f40`, `logs/p6-1-webui/packet.md`.

## Completed classification and assertion changes

`case-classification.json` records each of the 21 original test declarations in conversation.spec.ts and conversation-panel.spec.ts, with source line, rule and reason. Twenty original cases concern removed surfaces; one proxy case is converted. The stopped-badge assertion within the retired process case survives in `p6-worker-reports.spec.ts`. All original assertions in other existing suites remain unchanged at this checkpoint. The full assertion diff is in the external evidence folder.

- Withdrawn by R-35: conversation transcript/history, direct-message queue/steer/cancel/discard, room-action turn counts, process facts/alerts and the deleted panels' scroll/accessibility cases. This does not withdraw equivalent room-message/composer properties in surviving suites.
- Converted proxy case: preserve deliveries, GET session:use and extra-path denial; room-actions becomes denied; add every removed service/fence operation. Browser auth and CSRF remain in force.
- Added R-46 / I9: Create fields and exact payload; template key order/adapter filtering; invalid template model/effort gating; model with no levels sends null; Add existing candidates and exact payload; zero/two-host explanations; pending then exact-ID done/refused/failed despite another latest command; lost admission retries identical args and key. Desktop and phone.
- Added I1/I2/I3/I7 and C15: all six D-R36 badges, live report changes with independent mail pause, Host offline/historical state and no host-only actions. Includes absence of deleted Conversation/last-turn/leftover surfaces.

## Remaining conversion queue

These rows are planned conversion/withdrawal classifications, **not completed changes**. No file listed below has been deleted or had an assertion weakened. Shared demo/mock conversion and a per-case assertion review still precede the broad browser gate.

| Suite | Required conversion / withdrawal | Authority |
|---|---|---|
| agents-after-restart.spec.ts | Convert worker restart actions and launch-choice failures to host/command routes; retain settings, reason-copy, inaccessible-feed and responsive checks. | R-35, R-37, R-46 |
| applied-model.spec.ts | Convert model choices to host report / worker.adapter; retain load gating, confirmed-model and refresh/error/display/a11y assertions. | R-27, R-35–R-37, R-46 |
| dialog-controls.spec.ts | Convert actual dialog failure injection to P6 reads; preserve secondary geometry, focus, contrast, disabled and boundary assertions. | R-35, R-46; standing screen rules |
| dialog-results.spec.ts | Convert create/change_model commands and result states; R-46 replaces success-with-Add-another with close-on-done. Preserve frozen request, duplicate prevention, error, retry and layout/a11y checks. | R-11, R-35, R-37, R-46 |
| managed-live.spec.ts | Convert native lifecycle test to new host/command protocol; preserve exact-conversation and mail/lifecycle assertions; real run awaits combined head. | R-21, R-29–R-32, R-35 |
| member-preload.spec.ts | Convert binding inspections/list invalidations to hosts, member.worker and command hints; retain preload visibility, stale-response, menu/dialog and concurrency invariants on surviving state. | R-14, R-34–R-36 |
| no-silent-failures.spec.ts | Withdraw only conversation/room-actions retry UI; convert worker inspection to surviving reads and preserve every other failed-read, notification, message and recovery oracle. | R-35; standing no-silent-failure rule |
| opencode-picker.spec.ts | R-46 replaces provider search list and Default effort semantics with report models/efforts. Preserve all supported choices and selected-value correctness; P6-3 native OpenCode excluded from P6-1, browser capabilities remain testable. | R-27, R-46 |
| owner-notes.spec.ts | Convert Pause/Resume commands and remove old adapter-specific disablement; preserve room Message prefill, refusal display, cards, metadata and unrelated cases. | R-30, R-35–R-37 |
| owner-notes4.spec.ts | Convert delayed launch-option request to host/config reads; preserve full-form layout/focus assertions wherever surviving, and all channel/avatar/notification tests. | R-46; standing screen rules |
| real-room.spec.ts | Convert BYOC fences to worker pause/resume and mail_paused; preserve identity, delivery effects and all real-room browser/status/message cases. | R-30, R-35, R-42 |
| restructure.spec.ts | Convert Create/Add, model, remove and lifecycle flows to P6; withdraw binding/acquire-only and deleted diagnostic controls. Preserve all surviving menus, dialogs, settings, validation, concurrency and accessibility oracles. | R-7, R-11, R-27, R-31, R-35–R-37, R-46 |
| room.spec.ts | Convert managed/BYOC Pause/Resume and remove; replace delivery_paused fixtures. Preserve room message/draft, channel and acknowledgment assertions. | R-30, R-31, R-35 |
| trusted-clients.spec.ts | Replace activation-gated room-actions sentinel with surviving read; preserve trust/activation ordering, draft, upload and identity oracles. | R-35; existing auth contract |
| workers.spec.ts | Withdraw Settings managed Diagnostics UI; transfer surviving report state, action focus, layout and a11y assertions to People/card tests. | R-35–R-37 |
| request-budget.spec.ts | Withdraw open-conversation-only budget; convert service-command event/read counts to P6 command hints without dropping surviving no-room-reread and heap/request checks. | R-13, R-34, R-35 |
| catalog.spec.ts | Remove deleted conversation and managed Diagnostics catalog targets; retain all surviving catalog targets. | R-35 |
| ui-polish-r2.spec.ts | Withdraw Conversation footer; convert Diagnostics removal assertions and retain Plugins, menu hitboxes, picker alignment and other polish. | R-35 |
| owner-notes5.spec.ts | Remove managed Diagnostics expectations and convert Add availability to hosts; preserve settings keyboard routing, admin boundaries, rename and message cases. | R-35, R-37, R-46 |

Shared fixture work remains: migrate demo-room.mjs and existing mock-server service/command/fence machinery, `delivery_paused` locations and surviving report fixtures. The new `p6-fixture.ts` is isolated caller-only scaffolding, not completion of that shared conversion.

## Verification and limits

Raw evidence is in `/home/foo/Documents/Project/teamup-work/logs/P6/browser-migration/`. The first baseline Add test failed Connected because the old page rejects the P6 member wire; it did not execute an I9 dialog oracle and was not retried. The baseline proxy guard reached its intended observable: GET room-actions returned 200 instead of 404. Both first traces are retained.

Initial R-46 caller mock validation passed 22/22 against the UI source with disposable rebuilt assets. The first report/proxy mock validation established fixture defects (HostID prefix and missing CSRF), with original evidence preserved and causes in fixture-correction.md. Corrected mock validation passed 40/40 (20 cases on each viewport). These mock runs validate fixtures/callers only.

Integrated runtime, real-server browser acceptance, committed combined shipping assets, phone/desktop exploration, quota/context cases, complete old-suite conversion and the full browser gate remain outstanding. Integrated runtime waits for delivery's combined UI + Go candidate. No native process, model call, live-room operation, install, restart, main mutation or push is part of this checkpoint.

## Resume

Start from this branch checkpoint and this record, without relying on conversation history. Migrate shared fixtures, then convert each pending suite with a case-level classification and assertion diff; add remaining browser cases (notably model/report/quota/context/removal and surviving dialog geometry/a11y). Preserve first failures and reuse eligible evidence. Only after the combined shipping-assets head is provided run real-server acceptance.

Cleanup: owned mock servers stop with Playwright; disposable mock worktree and dependency/test-output directories are removed before handoff. Tester branch/worktree and evidence stay for the next checkpoint/review until landing and installation smoke respectively.

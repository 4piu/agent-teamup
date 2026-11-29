# AT-351 browser case list

## Changelog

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

Fail-before command after Dave's explicit **window over**: from `plugins/webui`, use the pinned browser runner with its worktree-owned output directory: `TEAMUP_BROWSER_SHARDS=1 npm run test:browser -- member-card-hover.spec.ts --project=desktop --retries=0`. Record exact tester head, base, full command, resource preflight, first assertions and traces under `teamup-work/logs/at351/`. No browser or container has run in the preparation stage; failing-on-main evidence is pending that release.

Cleanup: keep test-at351 and its worktree for fail-before, composition and acceptance until landing; no browser, container, server or native session started during preparation. The dependency link used for typechecking is removed before handoff.

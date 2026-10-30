# P6-1 browser migration checkpoint

## Changelog

- 2026-10-30: Alice msg_86b4mf09g5v9gwn385fa79yccr: shared/default/demo/P6 fixture humans now omit mail_paused; agents retain a boolean. The shared protocol test asserts both branches in members/snapshot/live. It failed first on human presence; corrected human assertions now pass before a second product blocker: R-47 open-commands is absent from the exact candidate browser proxy/allowlist (real authenticated request also 404). The partial caller gate stopped with 113 passed, 29 failed, one interrupted, one explicit skip and 1532 unrun; those are invalid-fixture diagnostic results, not acceptance. Narrowed three pending-status locators to the command status (Waiting for the host), preserving exact Creating texts and all remaining assertions, after R-46a added the independent choice status. No old-head browser retry.

- 2026-10-30: 895b04b6 real acceptance blocked: canonical human snapshot omits mail_paused, but committed browser validation requires it for every member and rejects the whole room (state.ts:49–52,595; member_json.go:23–24,39). Desktop/phone evidence in logs/P6/browser-895b04b6; dependent worker/task-walk oracles remain unreached. Corrected new real fixture GET locators to the authenticated API address actually used by the tab, since pairing restores the public visible URL. No product fix and no acceptance retry. Full caller gate remains in progress.

- 2026-10-30: real fixture-host install initially stopped on config-defaults directory permissions before any page assertion. Matched the existing Go fixture 0700 directory/0600 config setup; tightened new cases to published Creating text and the separate dismissal route before execution. First failure retained.

- 2026-10-29: real-core execution then reached stale Verify pairing setup. Selected the existing W-1/W-2 Pair browser helper, preserving all real-room assertions; stopped the unchanged setup failure rather than repeating it across cases. Added real-core fixture-host browser cases for Create/Add existing, confirmed model/quota/context, Compact, and Keep/archive/delete completion/reload with dismissal provenance. No native or model calls. Execution pending.

- 2026-10-29: exact candidate 895b04b6 real-core first execution stopped before browser assertions: legacy fixture agent bootstrap omitted connector_protocol. Added protocol 1 to its shared join/bootstrap identity, matching current bootstrap protocol tests; all case bodies and assertions unchanged. First logs/traces retained in logs/P6/browser-895b04b6; corrected execution pending.

- 2026-10-29: D-SM2 / C-9 / C-21 removal cases now finish the exact remove command, require its pending line to disappear, preserve dismissed/managed identity, and require roster/action absence after completion and reload for Keep/archive/delete on both viewports. Source/static checks only; new-head execution remains pending (msg_yvtkxjjwstdp0ned37nx18da50).

- 2026-10-29: completed dispositions for the final five legacy suites (87 originals; 244 total rows); native Codex callback/assertions preserved as explicit P6-2 integration fixme. Added D-R8 Unicode, R-47 persistent/page/reload and worker model/quota/context/removal cases, D-R47 fixture checks, and real-core desktop/phone configuration. Static checks only; reviewed combined candidate and execution remain pending.

- 2026-10-29: reconciled R-46a in four existing suites and added the complete dialog-state caller suite; assertion audit preserves first-frame and both geometry bounds. Static collection passes; new-head runtime and five-suite migration remain pending.

- 2026-10-29: migrated member-preload, no-silent-failures, opencode-picker and owner-notes4; 47 original declarations reviewed, 157 total classification rows, 29 unchanged callbacks. Two retained first failures sent for UI-owner investigation; five suites remain.

- 2026-10-29: migrated applied-model, dialog-controls and dialog-results against 283ac444; 17 original declarations classified (one cache duplicate consolidated), 16 surviving declarations, all surviving operation guards and geometry/a11y checks retained or transferred. Nine legacy suites remain.

- 2026-10-29: preserved e64049d2 browser-fixture removals of runtime.idle_grace_active (room.md §5, msg_np992st50693m1m1qfxbb65eeg); three properties removed, no assertion or other fixture behavior changed. Prior mock results remain pinned to their recorded sources; no new runtime verdict.

- 2026-10-29: migrated seven peripheral/worker legacy suites (71 original declarations plus Conversation catalog parameter), preserving surviving assertions; transferred People/Add geometry and accessibility; classified unchanged A24 null-name failure against exact base and P7 R-8. Twelve legacy suites remain.

- 2026-10-29: shared mock/demo converted to host capability, member.worker/mail_paused and worker command routes; added authenticated HTTP fixture check and three shared-HTTP browser cases; coherent step-1 checkpoint for resume request msg_qn0tq5wkbtnc5yz3vew883ma00. Legacy suite migration is next.
- 2026-10-29: first coherent checkpoint: P6 wire fixtures, R-46 caller cases, report/badge cases, and R-35 conversation withdrawal with surviving proxy assertions; assignment msg_11zawamp99zxgwhzgqa0y3as8m.

## Scope and sources

This is the completed mechanical browser-migration checkpoint, **not acceptance**. All 19 legacy suites now have current case dispositions: 18 have surviving P6-1 cases, and the Codex-native managed-live entry is an explicit P6-2 integration fixme under the design ruling. Its entire callback and setup/cleanup remain unchanged. Branch `test-P6-1-browser` starts at `cd6e0887a58552ee5e47a3ffe2616d7b8e07e14b`. Product code, assets, allowlist and developer tests are unchanged. Current contract/interface source is dev-notes `7ab7d6e`; earlier sections below retain their historical source/result limits.

Assigned contract: dev-notes `224302f897ff86fab8021b2b0b8468c5781343b4` and dismissal/CLI clarification `3b8cc45da790f2fac56a06f929bcf0a21abb3be2`; `implementation/2026-10-27-p6-worker-management-contract-claude.md`, R-35–R-37, R-46, and `implementation/interfaces/p6-1.yaml`. The first seven-suite checkpoint read interface SHA-256 `8162eee45263a4d6994be9c00d9642ceb669e732adcd80018675f34282be64b7`. Current-read interface SHA-256 is `4535f5f60b9fece43d7a722e69921d84cf8f8c577759b7d380dafff13a17e402` at dev-notes `55ab3e38`; its only interface delta from 224302f is Dismissal.kind adding `remove` and its description. These three model/dialog suites do not assert Dismissal.kind; earlier runtime results retain their original pins. Case list `teamup-work/logs/P6/cases/P6-case-list.md`, current-read SHA-256 `bbeb1b1caa0a837485c885b97c9c84cc962993cb869a214f7bee8b227a22f5f8` (the first checkpoint used `fee357d8…`). UI inventory/source: `6b38ec8fe89dfc7359385e95cb8c9a0624589f40`, `logs/p6-1-webui/packet.md`.

## Completed classification and assertion changes

`case-classification.json` records each of the 21 original test declarations in conversation.spec.ts and conversation-panel.spec.ts, with source line, rule and reason. Twenty original cases concern removed surfaces; one proxy case is converted. The stopped-badge assertion within the retired process case survives in `p6-worker-reports.spec.ts`. The first checkpoint left other suites unchanged. The seven-suite step below records the subsequent assertion review; the full diffs and source/AST assertion inventory are in the external evidence folder.

- Withdrawn by R-35: conversation transcript/history, direct-message queue/steer/cancel/discard, room-action turn counts, process facts/alerts and the deleted panels' scroll/accessibility cases. This does not withdraw equivalent room-message/composer properties in surviving suites.
- Converted proxy case: preserve deliveries, GET session:use and extra-path denial; room-actions becomes denied; add every removed service/fence operation. Browser auth and CSRF remain in force.
- Added R-46 / I9: Create fields and exact payload; template key order/adapter filtering; invalid template model/effort gating; model with no levels sends null; Add existing candidates and exact payload; zero/two-host explanations; pending then exact-ID done/refused/failed despite another latest command; lost admission retries identical args and key. Desktop and phone.
- Added I1/I2/I3/I7 and C15: all six D-R36 badges, live report changes with independent mail pause, Host offline/historical state and no host-only actions. Includes absence of deleted Conversation/last-turn/leftover surfaces.

## Completed legacy migration step (seven suites)

Case classification now has 93 rows: the original 21 conversation declarations plus 71 declarations from this step and one removed catalog parameter. This step retains 50 declarations unchanged, converts 16, splits one footer case, withdraws four declarations, and withdraws the Conversation catalog parameter. Dynamic loops remain loops; declaration counts are not executed-case counts.

| Suite | Original declarations | Disposition / surviving coverage |
|---|---:|---|
| agents-after-restart.spec.ts | 6 | Withdraw only Add's legacy Adopt-service upgrade/restart flow (R-35/R-46); all five other declarations are byte-identical. |
| catalog.spec.ts | 2 | Retain generic checks and every surviving target, including Diagnostics plugin details; remove Conversation parameter only (R-35). |
| owner-notes5.spec.ts | 20 | Keep all cases; replace removed worker visibility with absence, and service availability polling with three delayed host-hint refreshes (R-34/R-35/R-37/R-46). |
| request-budget.spec.ts | 3 | Retain idle 60-request/5-MiB and no-room-read checks; worker.command hints replace service events. Withdraw only open-Conversation budget (R-13/R-34/R-35). |
| trusted-clients.spec.ts | 20 | Initial-ready sentinel becomes GET hosts; every activation, draft, upload and identity oracle retained. |
| ui-polish-r2.spec.ts | 11 | Withdraw footer geometry for deleted Conversation and obsolete Resuming menu. Keep absent More actions, plugin details, all unrelated polish, five state badge/spinner cases and reduced-motion checks (R-35/R-36). |
| workers.spec.ts | 9 | Transfer report/presence/live state, Pause availability, busy keyboard focus, launch choices, six viewport sizes and light/dark WCAG checks to People/Add/surviving Diagnostics. Withdraw automatic binding inspection only (R-30/R-35/R-36/R-46). |

`legacy-assertion-audit.json` includes exact before/after callback source and every assertion expression, including helper assertions, against 60b1b4b9; `legacy-assertion-diff.patch` is the full source delta. The 61 removed expression spellings and 53 added spellings reflect deleted-surface withdrawals and property transfers, not 61 lost properties. Per-case reasons are in case-classification.json. Both original panel/page zero-overflow checks survive for every size; card and Add checks are additional. All five WCAG tag sets survive on Diagnostics and are also applied to People/Add. No product source, assets or allowlist is changed.

P6-affected peripheral mock checks pass 18/18, and transferred worker mock checks compose 28/28 (9 + 2 + 3 desktop, then 14 phone). First setup failures remain with causes in legacy-fixture-corrections.md. Tests use a disposable build of UI 6b38ec8f; this is caller/fixture proof, not real-server or committed-assets acceptance. The idle 60-second request/heap and command-hint checks pass 2/2. The broader auth run then stopped before pairing at its unchanged public-entry Verify assertion; cause unresolved, trace retained, no retry. The separately selected activation-sentinel case also stops at the existing pairing helper before reaching the changed hosts sentinel; runtime activation validation stays pending. All first traces remain; no auth acceptance. Further checks and exclusions are recorded in the evidence manifest.

The initial mixed run passed seven desktop owner-notes5 cases, then stopped on unchanged A24's null-name fallback assertion. A once-only comparison at exact base cd6e0887 fails at the same assertion. P7 R-8 requires no header name and the W1W2 legacy disposition already marks this key superseded. The assertion stays byte-identical here; it is a pre-existing superseded oracle, not a P6 regression. Both traces remain. The following title assertion and unexecuted cases have no verdict from that run.

## Completed model/dialog migration step (three suites)

This step classifies every one of 17 original declarations against `283ac444`: 15 converted, one split with the generic retry geometry transferred, and one retained and extended boundary case. One duplicate cache declaration moves to applied-model, leaving 16 surviving declarations. The full classification array now has **110 rows**. The external `dialog-assertion-audit.json` includes old/new callbacks and helper assertions; `dialog-assertion-review.md` records each case disposition and every removed/added expression; `dialog-assertion-diff.patch` is the full delta. All **78 other spec files** remain byte-identical to 283ac444.

| Suite | Original → final declarations | Disposition / surviving coverage |
|---|---:|---|
| applied-model.spec.ts | 3 → 3 | Convert capability loading, cached listed choices, failed host refresh, confirmed model/effort, reload persistence and light/dark card/roster WCAG scans. R-15/R-27/R-35/R-46 retire service-list Refresh, arbitrary alias entry and the requested-next-turn arrow; success closes. |
| dialog-controls.spec.ts | 2 → 2 | Actual Create failure replaces spawn-options fault. Keep Cancel secondary geometry/style/contrast/focus, bounds and screenshots. Transfer retired service-list Try again's style/contrast/focus assertions into the synthetic CSS boundary case. Keep every selector, stylesheet order, disabled, native click, opacity and viewport assertion. |
| dialog-results.spec.ts | 12 → 11 | Convert Create/change_model, frozen fields, pointer/keyboard/programmatic guards, independent POST/history counts, exact failure and unknown tone, deliberate same-key lost-admission retry, narrow layouts, both themes and five-tag WCAG scans. R-46 replaces success/Add another with close/reopen. One duplicate cache case is covered in applied-model. |

P6 Cancel replaces legacy Close; a disabled primary remains in pending forms. Failure keeps entry values and exact result_text; the legacy Dismiss error and local model-list Try again/Dismiss transitions are retired. R-11 permits an explicit retry after a lost admission; it repeats args/key and creates no second command. The old programmatic submit sends-nothing guard remains for pending and known-unknown, while uncertain reply submission is an explicit retry. Current capability controls replace provider search and free-text fallback; no surviving assertion is relaxed to pass a failed product observable.

Mock evidence composes **41/41 runnable unique cases**, with **3 original skips**, against disposable rebuilt UI source `6b38ec8f`, not committed shipping assets. `dialog-first.log` preserves a wrong-route conversion failure (host GETs counted as deleted model-list commands); `dialog-fixture-corrections.md` explains the correction before the corrected run. A launcher cwd mistake then reran unchanged source; that duplicate failure is retained in dialog-second.log and adds no product verdict. The corrected batch passes 39, skips 3; loading desktop is reused from the first run and loading phone passes separately. Final strengthened guard/exact-text/status checks are rerun only for affected cases; other passing keys are reused. No integrated real-server acceptance or broad browser verdict is inferred.

## Completed capability/menu migration step (four suites)

Against `a804bd27`, this step classifies **47 original declarations**: 15 converted, 29 retained byte-identical, two withdrawn and one split. The search-only case is retired and a separate no-level/null effort case is added. There are **157 total classification rows**, **14/19 legacy suites migrated**, and **five queued**. Mechanical migration is distinct from passing runtime validation.

| Suite | Original → final declarations | Disposition / surviving coverage |
|---|---:|---|
| member-preload | 9 → 9 | Binding inspections/list/revision preflight retired (R-35); preserve warm controls, no mutation/poll budgets, live reclassification, held-read races, host-loss dialog safety and zero implicit UI POSTs. External resume/remove use actual authenticated P6 admissions and latest-command hint reads. R-30 permits mail Resume independently of held host reads. |
| no-silent-failures | 13 → 12 | Eleven callbacks unchanged. Convert failed agent inspection to failed host read and shared stale Refresh; exact-one-retry oracle retained. Withdraw only deleted Conversation room-action Retry. |
| opencode-picker | 5 → 5 | Every report model and provider-qualified ID, selected payload, effort switching, listed-choice gating, no-level/null payload, plain labels and zero overflow retained. R-46 native selects replace search, groups, custom scrolling and Default/omitted effort. Native OpenCode remains P6-3. |
| owner-notes4 | 20 → 20 | Eighteen callbacks unchanged. Host/config and Template replace spawn-options/App sentinels. Preserve first-frame form=true, both <=2px bounds and all four full-page five-tag axe scans without relaxation. |

`capability-assertion-audit.json`, `capability-assertion-review.md` and `capability-assertion-diff.patch` contain every old/new callback/helper assertion, each case's rule and every expression delta (92 removed spellings / 81 added). `capability-identity-audit.json` verifies **77 other specs** and **29 retained callbacks** byte-identical. No product code, developer tests, allowlist, shared fixture or shipping asset changes.

Mock/caller proof uses **3b092fd87abcb33f4360b9c6dda2e288bc3fb0ed's committed UI assets**, without rebuilding them, in a disposable copy with tester fixtures. Member/menu cases compose **33 pass / 1 original skip**; OpenCode capability cases pass **10/10**. Earlier passing external-action keys were replaced by eight focused passing keys after strengthening them to actual P6 command admission/hint reads; they are not extra unique coverage. Final **43 runnable unique passes** across those two suites. The other unchanged callbacks were retained, not broadly rerun.

Two **first failures remain** and were not retried: no-silent-failures host Refresh sends zero retry reads (observed count1, expected2), and owner-notes4 first-frame hasForm=false (expected true; both height bounds remain unreached). First traces are in capability-corrected-results and capability-layout-first-results. UI-owner investigation is assigned by Delivery in msg_yf3gts1a2f94mkz3sfx3594s0c; any P6/P7 layout oracle conflict goes to design PM unchanged. The phone versions and owner-notes4 axe runtime checks remain pending; no failure was weakened or withdrawn. An earlier new Start-absence assumption in the report conversion was corrected to reported Idle under D-R7/R-21; its first trace and cause remain in capability-fixture-corrections.md.

The integrated candidate is held while those findings resolve. Delivery's real-server desktop/phone once-each grant is recorded in msg_sjwkb32eb1g4q03dm476g13x24, but execution follows migration completion and the exact reviewed candidate with committed assets (a fix requires a new head). No integrated acceptance has run. Further quota/context/model/removal cases remain pending.

## R-46a case reconciliation completed; runtime pending

Design PM `msg_ctcs1ex7e4kybjm8ch80vsferg`, dev-notes `a828197`, adds R-46a and edits R-46. The first-frame form and ±2 px bounds remain verbatim. Updated owner-notes4/applied-model to the loading Template sentinel, all earlier no-level selectors to visible/disabled exact `Not offered by this model`, and no-host/many-host Create to visible/disabled. Added `p6-dialog-states.spec.ts`: both modes across ready/failed/no_host/many_hosts/no_template after loading, retained form/drafts, paired reads, 5s recovery, no reread for terminal host/template states, and `No conversations to add`. Geometry runs at exact 1280×800 and 390×844 where specified.

`r46a-assertion-audit.json`, `r46a-assertion-review.md`, `r46a-assertion-diff.patch` preserve exact old/new assertions. The four existing files replace seven obsolete expression spellings under the new rule only; all other assertions survive, with additional checks. New suite collection is 30 runtime keys; the five affected suites collect 114 total (no server/run). The initial collection failed before tests because node_modules was missing; the owned link resolved collection. No failed product key was retried. Earlier 43 passes remain historical, and new-head R-46a validation is pending.

## Final five-suite migration and current cases

Against tester `fa552ee2`, every one of **87 original declarations** is reviewed: **40 retained, 37 converted, eight withdrawn, one split, one integration (P6-2)**. The full ledger has **244 rows** and is copied into `acceptance/p6-browser/case-classification.json`. `lifecycle-assertion-audit.json` stores every old/new callback/helper assertion; `lifecycle-assertion-review.md` records each original case and every removed/added expression spelling. `lifecycle-identity-audit.json` verifies **42 unchanged callbacks**, **76 unaffected spec files byte-identical**, and the native source delta as exactly `test` → `test.fixme` plus its P6-2 title prefix. The native original is retained separately. Expression deltas (173 removed spellings / 136 added) include selector and formatting changes; they do not count lost properties.

| Suite | Original → current declarations | Disposition |
|---|---:|---|
| managed-live | 1 → 1 fixme | Design PM msg_8ewv642v1qw7gkd5v2qm51dx1g assigns native Codex to P6-2. All 49 assertions, callback and setup/cleanup preserved. Mail-only Pause and confirmed reports are exercised in P6-1 caller cases. |
| owner-notes | 15 → 15 | 13 callbacks unchanged; raw refused command text and enabled retry preserved; adapter-disabled Pause superseded by explicit room-only mail Pause. |
| real-room | 11 → 11 | Ten callbacks unchanged; BYOC Pause/Resume now use exact member-addressed commands, distinct idempotency keys and canonical mail_paused, preserving identity and Delivery Paused/Active. |
| restructure | 45 → 36 | Seven unchanged callbacks plus an unchanged body with updated title. Convert Create/Add, model choices, atomic metadata, input boundaries, menu/refusal/recovery and geometry/axe. Eight deleted service/binding/cursor-only cases withdrawn; old discarded-read case split, with generic late-response isolation moved to p6-dialog-states. |
| room | 15 → 15 | Ten callbacks unchanged. Preserve refusal/confirmation/Cancel/focus and independent Stop current task (`stop_task`), exact member targets, mail-only Pause/Resume, addressability and original unrelated message/draft/channel/acknowledgment properties. BYOC safe removal preserved; managed option coverage added separately. |

New suites `p6-open-commands`, `p6-worker-facts` and `p6-name-boundaries` add **40 expanded cases per viewport (80 keys)**: all eight pending host kinds; paged open set/newest pending/command-hint disappearance; R-13 age boundaries; pending/failed removal reload; reconnect read; confirmed model vs runtime/request; quota accounts/staleness/no links/empty app names; clear/compact context report-only changes; reported Keep/archive/delete removal; and ASCII/accented/astral/control names in both modes. R-46a first-frame instrumentation now uses addInitScript across pairing navigation; the extra close/reopen late-read case preserves the generic original concurrency property. Existing first-frame/geometry failures remain untouched and unretried.

`playwright.p6-real.config.ts` collects the real-core suites at 1280×800 and 390×844: **24 keys**, including the two deferred native fixmes (**22 runnable real-room keys**). The mock caller selection collects **252 keys in eight files**, including its native fixmes and standing viewport skips. Collection is not execution or acceptance. Default mock selection excludes real-room; these totals are different selections, not additive passed coverage.

D-R47 at `7ab7d6e` replaces the initial admission-name interpretation: member_name joins the retained member row, with no name store. Shared mock projects open/history lists with created_at/ID descending order, closed cursors, exact limit/before errors and role-level visibility. Its authenticated HTTP probe adds the same oracles plus failed/refused creation dismissal; it remains **unexecuted** against the upcoming candidate allowlist. No product allowlist was changed. Native fixture adapters remain wire data only.

The current integrated candidate is still pending. UI sources `79a106c1` (R-46a/Refresh/D-R8) and `b4738e82` (R-47) have developer-only evidence; Carol owns their Go integration, shipping rebuild/commit and new exact-head review. No product failure was retried at the old assets head. Earlier 43 mock passes remain historical.

## Shared fixture controls and checkpoint

| Control | Input / effect | Rule |
|---|---|---|
| POST `/test/hosts` | `{hosts:[Host]}` replaces connected hosts and emits `host.updated`. | R-15, R-34, R-36 |
| POST `/test/templates` | Templates object for GET config. | R-46 |
| POST `/test/worker` | `{member_id, worker, mail_paused?, ...}` patches the current member, sends live.member and worker.state. | R-9, R-30, R-34, R-36 |
| POST `/test/worker-script` | Array of `{kind,state?,result_text?,hold?,lose?}`. One step consumed per matching new admission; replay uses the original stored response. Resets script/ingress ledger. | R-11, R-12, R-35 |
| GET `/test/worker-posts` | Exact kind/args/body idempotency key, member, command ID and admission reply disposition. | R-11 |
| POST `/test/finish-command` | `{command_id,state,result_text?,result?}` updates that command, dismisses failed/refused create/add members and emits its exact-ID hint; never fabricates a report. | R-12a, R-18, R-34, R-46 |
| POST `/test/release-held-command`; GET `/test/held-commands` | Release/inspect one held scripted admission. | retained request-result test mechanism |
| POST `/test/seed-command-budget`; POST `/test/command-events` | 20,000 P6 commands/six members; three worker.command hints per requested count. Idle budget and hint assertions are now migrated. | R-12, R-13, R-34 |

Unscripted create/add and host commands remain pending; room pause/resume are done immediately. Tests finish commands explicitly. Reports are independent: finishing change_model does not manufacture a confirmed model. Remove dismisses the member at admission while its command stays readable. A newly created member's target host is retained before its first report (R-9). The fixture is a browser scenario tool, not a complete core/host implementation or schema-conformance oracle; native capability entries are data, never evidence of native support.

Three additional cases in `p6-shared-fixture.spec.ts`, each desktop/phone, exercise shared HTTP without route interception: Create pending → exact-ID done/close; Pause confirmation → mail-only change while app remains Working; worker report hint and host disappearance. Those shared-fixture changes left legacy specs untouched at 60b1b4b9; the later seven-suite changes and remaining five suites are recorded above.

The authenticated HTTP probe is `acceptance/p6-browser/shared-fixture.test.mjs`: run from the repository root with `P6_FIXTURE_ROOT=<disposable candidate plugins/webui> node --test acceptance/p6-browser/shared-fixture.test.mjs`. It picks an owned ephemeral port and kills its child in finally. Use a disposable copy of UI source 6b38ec8f plus this checkpoint's browser fixtures and the UI candidate allowlist, not this tester branch's predecessor allowlist. Browser validation uses `TEAMUP_MOCK_PORT=4270` and the four p6-*.spec.ts files. Never use 4179.

## Verification and limits

Raw evidence is in `/home/foo/Documents/Project/teamup-work/logs/P6/browser-migration/`. The first baseline Add test failed Connected because the old page rejects the P6 member wire; it did not execute an I9 dialog oracle and was not retried. The baseline proxy guard reached its intended observable: GET room-actions returned 200 instead of 404. Both first traces are retained.

Initial R-46 caller mock validation passed 22/22 against the UI source with disposable rebuilt assets. The first report/proxy mock validation established fixture defects (HostID prefix and missing CSRF), with original evidence preserved and causes in fixture-correction.md. Corrected mock validation passed 40/40 (20 cases on each viewport). These mock runs validate fixtures/callers only.

Shared-fixture browser validation composes 46/46: shared-mock-browser-attached.log has 44 passing cases and two Pause precondition failures (confirmation not submitted); shared-mock-pause-corrected.log has the same two cases passing after adding the missing confirmation click, with every assertion retained. shared-fixture-final.log passes authenticated host/config/report/command, replay, CSRF, exact member ownership, removal and offline checks. First failures and correction causes are retained in shared-fixture-correction.md; no unexplained product failure was retried.

Integrated runtime, real-server browser acceptance, committed combined shipping assets, phone/desktop exploration and the full browser gate remain outstanding. Legacy case dispositions and quota/context/model/removal caller source preparation are complete; their runtime verdicts are pending. Integrated runtime waits for delivery's combined UI + Go candidate. No native process, model call, live-room operation, install, restart, main mutation or push is part of this checkpoint.

## Resume

Use this clean tester branch/head and the records, not conversation history. Mechanical dispositions for all 19 legacy suites are complete. Current sources/oracles are dev-notes `7ab7d6e` (contract SHA-256 `ab6e844cabd173523359efb63ec59a6a66c981eceabf5aac3ee526bd2de30e47`, interface SHA-256 `4f3700e61e1e996b032e2fe642b2e06fe0b0adb9c56454c0d0351ff7546614bf`) and root AGENTS SHA-256 `7c5a8407ef03b6413c27e417f8ba81bf4f10446481b23d2ed62405a8d5ca9245`. Latest schedule msg_g2nat5fj8ys3g42brqt1r76568 requires the new combined candidate by22:45Z and tester packet by23:30Z. Preserve the two original UI first failures; only the new reviewed shipping-assets head permits their next execution.

Next: receive combined exact head + committed assets/fresh-build-clean proof + delta review; compose tester commits/fixtures in an owned disposable copy without touching product or rebuilding accepted assets. Run the authenticated fixture probe and migrated caller set with an owned mock port, preserving first failures. Run the real-core set and desktop/phone exploration once each under the existing grant, isolated rooms/ports only; own additional real host/report scenarios explicitly and keep synthetic capabilities distinct from native proof. Most migrated caller cases use /test controls, so **they are not executable unchanged against a real core**: do not relabel their mock outcomes as integrated acceptance. A complete real-server coverage disposition remains part of the pending acceptance packet. No P6-2 Codex-native, P6-3 native adapters, model calls or live-room operation is authorized here. Report each precondition/fixture failure separately from reached product oracles; no blind retry. Send the exact verdict or next checkpoint to Dave, Carol and Uma.

Cleanup: no owned mock/browser/server process or port was started in this step. Owned node_modules symlink and temporary migration script removed; dependency target retained. Tester branch/worktree, canonical evidence, original first traces and native source retained. Product source/assets/allowlist, main and live state untouched. Delivery remains card cleanup owner.

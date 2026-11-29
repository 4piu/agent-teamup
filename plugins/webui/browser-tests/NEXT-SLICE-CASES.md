# Next Web UI slice tester cases

Changelog: 2026-11-29 — AT-352 removes the room-name row from General; AT220-01 reads the running name from the header, while the Room tab remains its settings surface.

Changelog: 2026-10-29 — R-8 / AT220-01: accent cases expose the primary Save with an unsaved Room instructions draft instead of the retired Project name editor. Every Save, screenshot, contrast, channel, drawer and message assertion is unchanged. Source: Delivery msg_1h3bhbg7dtc0c4c12d9c3en5kg; prior 21 keys left their accent checks unreached.

Changelog: 2026-10-29 — R-8 / AT220-01: feedback and Settings Access now require no Project name textbox, a visible named read-only section/value and the exact CLI change hint. Other settings/navigation/geometry assertions remain unchanged. Source: Delivery msg_7zckzjjpbed08qcv9r2d5pxza4. No case executed.

Changelog: 2026-10-29 — R-33: open-key legacy readiness now uses the exact `.connection[data-state="connected"]` page state, preserving existing waits and later properties; avoids R-41 Not connected substring matches. Source: Delivery msg_7zckzjjpbed08qcv9r2d5pxza4. No case executed.

Changelog: 2026-10-29 — real-room R-10 conflict interceptor matches the member pathname so S5 tab/load queries reach the competing revision; all oracles retained, no run. Source: Delivery msg_9fkhzf0d2hw983ynbs1gtj4s0r and developer heavy-20261029-0257 evidence.

Changelog: 2026-10-29 — R-41 attachment/retry case keeps its limit/file property: disabled Send and exact line during loss, then reconnect, explicit send and byte/hash metadata readback. Existing config fault matchers use pathnames under S5. Source: msg_ac5qq94m63rxpszvhgx1rz7kvc.

Changelog: 2026-10-29 — R-8 project read errors assert the exact shared500 sentence plus Retry and exclude raw server text, under Claude-PM’s in-place ruling relayed by msg_ac5qq94m63rxpszvhgx1rz7kvc.

Changelog: 2026-10-29 — the approved 12-key rerun at233a1234 validates the pathname fixture correction: eight PASS, four expected R-10 RED, no fixture failures. Source: Delivery grant msg_7a8jaz9mp6w45sz6g94vag8hn8 and mock-legacy/run-04.

Changelog: 2026-10-29 — fixed legacy fault/response matchers to compare URL pathnames after S5 adds tab/load query parameters; first post-S5 run preserved. Source: saved run-03 traces and follow-up A31 Q3.

Changelog: 2026-10-29 — rebased onto landed P4a-1/S5 (`75c43fa6`), retained the S5 `{tab,load}` mock, and mapped consolidated P7 rule IDs; Delivery request msg_eaxnstazw2cbp07d3tn3da9zdm, P7 consolidation `40c5e9d3` and contracts-consolidation/P7-trace.md.

Current base: `redesign` `75c43fa6`. Authority: consolidated P7 `implementation/2026-10-27-p7-webui-contract-claude.md`, R-8 (project name), R-10 (canonical avatar and combined member save), R-13 (route sweep), R-41 (room composer). The trace is `teamup-work/logs/contracts-consolidation/P7-trace.md`: former A22 → R-41; A24 → R-8/R-10/R-13; A25 → R-10/R-41; A26 → R-40. All ten new cases remain `slice`, on a real room with the Web UI plugin, desktop and 390 px. Direct-message composers are excluded by R-41. No product or shipping asset change.

| Case | Property / oracle | Method / stop / evidence |
|---|---|---|
| W6-09 loss | Complete eligible draft (text, real file, reply target, named recipient, urgent priority) is editable and retained; Send disabled; exact R-41 line; click/Control+Enter/form submit do not send; recovery enables Send without automatic submission | Shared W6 real-room fixture and real stream-cut fault proxy, with an enabled-Send positive control before loss; notice within 1 s, recovery <=11 s; captured requests and trace; first failed assertion retained |
| W6-09 teamup_updated | Draft retained read-only, paste/newline cannot change it, draft-changing composer actions disabled; Reload remains | Existing real protocol mismatch across restart; existing banner is a precondition; terminal reached <=15 s; trace |
| W6-09 room_too_old | Same terminal composer property | Existing proxy faults only successful bootstrap room version, real launcher produces refusal; trace |
| W6-09 replaced | Same terminal composer property | Inject only the documented final `connection.closed` frame into the real page's stream; this tests the slice's consumption of terminal state, not S5's room replacement production. S5 lifecycle remains the integration regression below |
| AT220-01 | Running display_name from actual config appears in the header; General has no room-name row and the Room tab owns `Room name` | CLI set/restart, fresh operator GET config positive control; real page Settings/header; trace |
| AT220-02 persist | One member PATCH carrying revision and avatar_seed; persisted member seed and second tab reload artwork agree | Model-free real member enrollment, actual UI picture selection, PATCH capture, direct real member readback, second tab |
| AT220-02 combined / R-10 | Name, description and avatar commit in exactly one PATCH with one revision, one member revision increment | Actual real member transaction and readback; no local avatar or partial metadata save substitute |
| AT220-02 conflict / R-10 | Genuine 409 keeps all three drafts; unchanged member-level notice and review action; no picture-CAS notice; reviewed retry uses newer member revision | Race injects a real concurrent member PATCH immediately before browser PATCH; first refused PATCH must already contain all edited fields; traces and body capture |
| AT220-02 clear | Empty-string avatar_seed clears the canonical member and restores member-ID default | Real seeded member, actual Default picture action, PATCH capture and null readback |
| AT220-02 avatar-only stale / R-10 | Newer member revision disables avatar-only Save, keeps selection, requires unchanged member review action before one revision PATCH | Real concurrent member update + live event; no known-stale write; trace |

Earliest UI feedback is 1 s under AGENTS; existing state/banner preconditions and ordinary UI expectations have bounded timeouts (5 s), real fixture setup and entire cases are capped at 120 s. Each case starts a disposable room; a precondition failure is setup evidence, not product RED. Every first failure stops that case. Zero retries; no model or native app. Cleanup stops owned launchers/core, removes owned fixture scratch, retains raw evidence outside scratch and verifies user-file fingerprints.

## Legacy route/oracle reconciliation

Every replacement below is authorized by R-8/R-10/R-13, not an attempt to make old behavior pass. Unrelated theme, accessibility, status, message, channel, host, notification, and layout tests remain.

- Mock local GET/PUT `/project`, GET/PUT `/avatars` and separate avatar document removed. Config now emits `display_name.running`; snapshot/live/member documents emit canonical `avatar_seed`. GET/PATCH member fixture supports the real member revision, omitted-field preservation and empty-string clear; stale revision gets 409. Test-only setup endpoints update these canonical documents, not a predecessor store.
- owner-notes4 picture-only local PUT/no-core-PATCH → one canonical member PATCH and persisted/reloaded artwork (R-10).
- metadata-only seed-map preservation → canonical seed unchanged after metadata PATCH (R-10).
- independent seed-CAS conflict → genuine member 409 keeps name/description/picture and shows member-level review (R-10).
- Default picture null in local PUT → empty string in member PATCH, null in member readback (R-10).
- unchanged dialog vs focus-refreshed local choice → unchanged dialog cannot undo a live member seed (R-10).
- dirty picture `Keep my choice over the current picture` → avatar-only stale member disables Save and uses `Keep my draft over the current values` (R-10).
- delayed local avatar GET race → delayed canonical snapshot refetch cannot roll back the newer saved member picture (R-10).
- owner-notes5 editable rename/trim/share/clear → config-provided Unicode name shared/reloaded, external null clears to Teamup (R-8; trimming/validation remains config ownership).
- alias CAS conflict/rebase → no editable name, Save, Keep mine or Use theirs; external config refresh displayed (R-8).
- name draft/Cancel → read-only external refresh with zero config/project writes (R-8).
- delayed old local project GET vs local save → delayed config GET cannot roll back newer running-name read (R-8, approved guarded read/generation reuse).
- local PUT refusal and unreadable project file → config read error uses the exact shared500 sentence with Retry, raw text excluded, no local editor/save (R-8).
- focus-detected edit rebase → external config refresh with no edit/rebase action (R-8).
- 128-code-point field input → configured 128-code-point name rendered intact with same overflow bound (R-8).
- overlong local editor validation → no editor or save; config owns value validation (R-8).
- profile-settings light/dark project textbox/placeholder → read-only section and exact CLI change command; other a11y/theme/settings checks retained (R-8).
- profile-settings no-edit/no-write case → configured/default room names in the header and Room tab, absent from General, with zero writes (R-8).
- preference-controls retains its exported helper name for callers and opens the Room tab's `Room name` textbox.

## Integration marking

`real-room.spec.ts`'s legacy whole-room project alias case is remapped and explicitly annotated `integration`: external config name, second-tab reload and unchanged room identity. It is not run against that legacy full harness now; AT220-01 has independent slice coverage above. W6-06/06b belong to the S5 real replacement lifecycle under R-38; this task does not rerun or replace them. W6-09's replaced-frame slice arm does not claim that lifecycle proof. No direct-message composer cases are silently included.

## Additional rule mapping and maintained fixtures

- W6-09 loss/terminal composer: R-41; terminal-state production and banners retain R-37 (`teamup_updated`), R-38 (`replaced`) and R-39 (`room_too_old`). The existing real-room proxy produces the first/two refusal states; documented final-frame injection covers page consumption of `replaced` only.
- Profile connection-loss maintenance: R-34/R-36/R-40 (former A6.4/A9.2/A26). Exactly one `Lost the live connection. Reconnecting…` notice within 1 s, no detail or live Retry, automatic recovery within 11 s. Initial available dot, eventual disconnected state, grey/offline dot, unchanged declared status/Offline title, phone geometry, and available-dot recovery bounds are retained.
- S5's landed mock `browser-session:alive` shape is exactly `{tab,load}`, both valid 32-hex; the rebase keeps that validator and the canonical member/config fixture changes together. Follow-up A30/A31 own tab/load identity; no next-slice assertion changes it.
- Shared scratch `coreCall` uses `agent:false`: the bounded two-room diagnostic proved pooled stale Unix sockets give EPIPE after restart, while a fresh connection gives 201. No retry, session fallback, route/body/header/oracle change. Evidence: `next-slice/real-followup/diagnostic-02/diagnostic-result.json`.

## Recorded scope and evidence

Twenty new real-room case/width keys are requirement RED before implementation, recorded at `teamup-work/logs/P7/next-slice/real-followup/manifest.md` and its consolidated matrix. Nine desktop observations remain tied to the original baseline; the corrected project-name desktop case and ten phone cases use the later authorized baseline. These are fail-first, not acceptance at this rebased head.

Legacy mock baseline: `next-slice/mock-legacy/run-02/` has 52 pass, 42 expected-before-implementation failures under R-8/R-10, and two predecessor connection-text failures. Those two profile cases were re-expressed under R-34/R-36/R-40 at original 4852e80e and passed once per width (`next-slice/profile-w6/run-01/`). Stale-member fault injection reaches genuine member 409; project read-error assertions stay scoped to Project name. Missing project read/focus prerequisites leave later stale-response/a11y oracles unreached, never proven. No oracle is loosened.

This rebase preserves all five next-slice commits patch-identically (`git range-diff` shows `=` for each); only this mapping note is updated afterward. The post-S5 legacy mock run is recorded in place at `teamup-work/logs/P7/next-slice/mock-legacy/manifest.md`, with immutable raw execution artifacts beneath its run directory. No real room/build/model run belongs to this rebase task.

## Current post-S5 mock finding

The single post-S5 run at e0feb78d has 46/96 pass and 50 failures. Eight previously passing keys and four earlier product-RED keys now fail at fixture preconditions because exact URL-suffix interceptors/waits omit S5's query parameters. Saved traces show normal 200/201 instead of injected instruction503, member409, catalog hold/unavailability or status401; snapshot gates also miss. These twelve are fixture failures, not evidence of a product regression. The other38 failures retain the prior missing R-8/R-10 first assertions. Both maintained profile automatic-recovery keys pass.

The corrective commit changes only fault-route/response matching to the exact pathname (including single-segment wildcard restrictions); tab/load values remain on real requests. All response bodies, status codes, times/counts, delays, gates and behavioral assertions are unchanged. Config fault/wait matchers are also corrected so their later branches can be reached when R-8 is implemented. A separately approved rerun executed exactly the twelve fixture-failed keys at233a1234, once each at both widths: eight PASS and four expected-RED under R-10, zero fixture failures. The combined-member cases reach genuine409 then fail because the PATCH omits avatar_seed; delayed-snapshot cases reach their hold then fail on avatar Save leaving the dialog open. Those are the earlier R-10 product failures; final retry/rollback oracles remain unreached. Evidence and classification: `next-slice/mock-legacy/manifest.md` and run-04 artifacts. Composed disposition across the retained96-key run and this bounded12-key rerun is54 PASS/42 expected RED; no full96-key result at233a1234 is claimed. Config fault/focus branches outside these twelve still require candidate acceptance. The mapping-only commit after233a1234 preserved its runtime bytes; later R-8/R-41 oracle corrections and the real-room pathname fixture correction are listed in the changelog. Those runtime results remain tied to their tested heads.

# Next Web UI slice tester cases

Base: `cffbcd4655f1d70514b950a058e181eb444bbd62`. Authority: P7 A22, A24, A25 at dev-notes `8877eeeebc7d4697ab71f43356c332b91789a9e9`. All ten new cases are `slice`, on a real room with the Web UI plugin, at desktop and 390 px. No direct-message composer is covered (A25 Q2). No product code or shipping-asset change.

| Case | Property / oracle | Method / stop / evidence |
|---|---|---|
| W6-09 loss | Complete eligible draft (text, real file, reply target, named recipient, urgent priority) is editable and retained; Send disabled; exact A22 line; click/Control+Enter/form submit do not send; recovery enables Send without automatic submission | Shared W6 real-room fixture and real stream-cut fault proxy, with an enabled-Send positive control before loss; notice within 1 s, recovery <=11 s; captured requests and trace; first failed assertion retained |
| W6-09 teamup_updated | Draft retained read-only, paste/newline cannot change it, draft-changing composer actions disabled; Reload remains | Existing real protocol mismatch across restart; existing banner is a precondition; terminal reached <=15 s; trace |
| W6-09 room_too_old | Same terminal composer property | Existing proxy faults only successful bootstrap room version, real launcher produces refusal; trace |
| W6-09 replaced | Same terminal composer property | Inject only the documented final `connection.closed` frame into the real page's stream; this tests the slice's consumption of terminal state, not S5's room replacement production. S5 lifecycle remains the integration regression below |
| AT220-01 | Running display_name from actual config shown read-only with exact `Change it with: teamup config set display_name <name>` and no Project name textbox | CLI set/restart, fresh operator GET config positive control; real page Settings/header; trace |
| AT220-02 persist | One member PATCH carrying revision and avatar_seed; persisted member seed and second tab reload artwork agree | Model-free real member enrollment, actual UI picture selection, PATCH capture, direct real member readback, second tab |
| AT220-02 combined / A25 | Name, description and avatar commit in exactly one PATCH with one revision, one member revision increment | Actual real member transaction and readback; no local avatar or partial metadata save substitute |
| AT220-02 conflict / A25 | Genuine 409 keeps all three drafts; unchanged member-level notice and review action; no picture-CAS notice; reviewed retry uses newer member revision | Race injects a real concurrent member PATCH immediately before browser PATCH; first refused PATCH must already contain all edited fields; traces and body capture |
| AT220-02 clear | Empty-string avatar_seed clears the canonical member and restores member-ID default | Real seeded member, actual Default picture action, PATCH capture and null readback |
| AT220-02 avatar-only stale / A25 | Newer member revision disables avatar-only Save, keeps selection, requires unchanged member review action before one revision PATCH | Real concurrent member update + live event; no known-stale write; trace |

Earliest UI feedback is 1 s under AGENTS; existing state/banner preconditions and ordinary UI expectations have bounded timeouts (5 s), real fixture setup and entire cases are capped at 120 s. Each case starts a disposable room; a precondition failure is setup evidence, not product RED. Every first failure stops that case. Zero retries; no model or native app. Cleanup stops owned launchers/core, removes owned fixture scratch, retains raw evidence outside scratch and verifies user-file fingerprints.

## Legacy route/oracle reconciliation

Every replacement below is authorized by A24/A25, not an attempt to make old behavior pass. Unrelated theme, accessibility, status, message, channel, host, notification, and layout tests remain.

- Mock local GET/PUT `/project`, GET/PUT `/avatars` and separate avatar document removed. Config now emits `display_name.running`; snapshot/live/member documents emit canonical `avatar_seed`. GET/PATCH member fixture supports the real member revision, omitted-field preservation and empty-string clear; stale revision gets 409. Test-only setup endpoints update these canonical documents, not a predecessor store.
- owner-notes4 picture-only local PUT/no-core-PATCH → one canonical member PATCH and persisted/reloaded artwork (A24).
- metadata-only seed-map preservation → canonical seed unchanged after metadata PATCH (A24/A25).
- independent seed-CAS conflict → genuine member 409 keeps name/description/picture and shows member-level review (A25).
- Default picture null in local PUT → empty string in member PATCH, null in member readback (A24).
- unchanged dialog vs focus-refreshed local choice → unchanged dialog cannot undo a live member seed (A24).
- dirty picture `Keep my choice over the current picture` → avatar-only stale member disables Save and uses `Keep my draft over the current values` (A25).
- delayed local avatar GET race → delayed canonical snapshot refetch cannot roll back the newer saved member picture (A24).
- owner-notes5 editable rename/trim/share/clear → config-provided Unicode name shared/reloaded, external null clears to Teamup (A24; trimming/validation remains config ownership).
- alias CAS conflict/rebase → no editable name, Save, Keep mine or Use theirs; external config refresh displayed (A24).
- name draft/Cancel → read-only external refresh with zero config/project writes (A24).
- delayed old local project GET vs local save → delayed config GET cannot roll back newer running-name read (A24, approved guarded read/generation reuse).
- local PUT refusal and unreadable project file → config read error visible, no local editor/save (A24).
- focus-detected edit rebase → external config refresh with no edit/rebase action (A24).
- 128-code-point field input → configured 128-code-point name rendered intact with same overflow bound (A24).
- overlong local editor validation → no editor or save; config owns value validation (A24).
- profile-settings light/dark project textbox/placeholder → read-only section and exact CLI change command; other a11y/theme/settings checks retained (A24).
- profile-settings no-edit/no-write case → read-only configured/default names, exact command, no Save/Cancel and zero writes (A24).
- preference-controls retains exported helper name for callers, opens read-only Settings rather than requiring a removed textbox.

## Integration marking

`real-room.spec.ts`'s legacy whole-room project alias case is remapped and explicitly annotated `integration`: external config name, second-tab reload and unchanged room identity. It is not run against that legacy full harness now; AT220-01 has independent slice coverage above. Existing W6-06/06b remain deferred to S5 for real replacement lifecycle. W6-09's replaced-frame slice arm does not claim that lifecycle proof. No direct-message composer cases are silently included.

## First-run checkpoint

Partial raw evidence is at `teamup-work/logs/P7/next-slice/fail-first/run-01/` on tester `297c1d96`, baseline content `cffbcd46`: desktop nine requirement REDs plus one setup failure (`AT220-01`, `write EPIPE`), phone ten not run. The batch was stopped because no heavy slot had been granted; these are retained observations, not an authorized completed fail-first batch or acceptance. No rerun occurred. All ten started rooms cleaned up, user-file fingerprints unchanged.

After this checkpoint, the member-dialog locator is made stable across a name update: use the dialog containing the Picture group after checking its original accessible name during setup. Otherwise an old-name locator could falsely report the still-open renamed dialog as closed. This changes no oracle and needs runtime validation on the next granted run. All other case mechanics remain as at `297c1d96`. The next authorized batch must establish the new head's fail-first, the phone cases, and AT220-01 after its setup cause is resolved. Legacy fixture remaps are authored/syntax-checked only, not runtime-validated.

## First legacy mock pass after AT-221 landing

Rebased c91c60dc on landed c3d68536 preserves both mock fixture changes; exact combined file matches the prepared three-way resolution. All other next-slice files are byte-identical to de1e4d6e. The single authorized legacy-spec run (owner-notes4, owner-notes5, profile-settings; desktop and390px) records52/96PASS and44/96FAIL at c91c60dc, with raw first errors preserved in next-slice/mock-legacy/run-01/. No product implementation is included yet. Two failures are the stale-member fault handler calling unroute before continue, yielding `Route is already handled!`; those are fixture failures, not409 proof. Two delayed-config tests time out waiting for the new focus-read route and do not prove the race. The unchanged profile connection notice still expects pre-W6 text; that observation is separate from AT220.

After this first run, the stale-member fault handler is corrected to inject once via a local flag without removing its own active route, retaining the same genuine member409 oracle. Project-read errors are scoped to the Project name group so a host restart-policy read error cannot supply a false positive. These source corrections are syntax-checked only, not rerun: the grant was one execution per spec/width. Raw c91c60dc results stay tied to that head. Neither failed read-error case passed in the first run; the narrower scope is a preventive assertion correction. No real room/build/model run.

## Profile connection-loss maintenance under W-6 / A26

The legacy profile loss case keeps its initial available dot, eventual disconnected state, offline dot, unchanged available declaration, Offline title, phone panel/geometry checks and available-dot recovery timeout exactly unchanged. Under P7 A6.4/A9.2/A26, old Disconnected./separate-detail/Retry assertions become exactly one `Lost the live connection. Reconnecting…` notice, no detail and no live Retry. Notice appears within1s, retained raw-error exclusion/screenshots stay, and core-up must recover automatically within11s with the notice cleared and no success banner. The final declared status is also checked available. This is a targeted mock maintenance case, not a next-slice product acceptance claim.

## Demonstrated EPIPE fixture correction

The bounded real-room diagnostic under grant msg_4nqt8gx59qwp1nrj8z7n7gjt3c uses two independent disposable rooms. Both have an idle pooled Unix socket before and immediately after the identical blocking restart. The default keepAlive arm reuses that stale socket and gets EPIPE on the first operator bootstrap; agent:false uses a fresh socket and gets201 with a handle. Record: next-slice/real-followup/diagnostic-02/diagnostic-result.json. Each arm ran once. A preceding launcher-only error (missing evidence directory) started no core/runtime arm and is retained separately.

The shared scratch coreCall helper now sets agent:false. This adds no request retry, session fallback, route/body/header/oracle change or product edit. The next-slice test cases remain byte-identical to4852e80e. Under the same grant, desktopAT220-01 may now run once, followed by ten phone cases once each, with their original120s case caps and committed assets.

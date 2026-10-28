# AT219-01: room settings drive the attachment hints

Stage: `slice`. Assignment msg_2sfvq1ey1qjp36ye5yq5n58bnr, Jira AT-219 (High, missed-by-tests). Product fail-first base210d745e; only tester code is changed. Run the committed shipping assets on an actual server with the Web UI plugin at desktop and390px. W-6 acceptance preempts this work.

Actor: freshly paired real browser in a disposable room. Set max_attachment_bytes4096 and max_message_attachments3 through the CLI; restart, then read the current /v1/config entries with a real operator and require both running values. These are fixture preconditions, not defaults inferred from source. Pair the browser, require snapshot200 and a rendered attachment picker.

Oracle: within5s, Attach files has the existing exact hint `Attach files · 4 KB each · up to 3`; hover shows the same size/count. No Couldn't check file limits error remains. This tests displayed room settings without prescribing the implementation's replacement route. No upload/model is needed.

Evidence: exact tester/product heads and binary hashes, current settings revision/running values, page hint, real browser API statuses, retired /project/limits response body when requested, trace/video/error context on first failure, protected source user-file before/after fingerprints and owned-room cleanup. A failed settings/bootstrap/snapshot precondition is setup failure and does not prove AT-219. A retired-route error plus absent/wrong hint after those preconditions is the intended product RED. No retry.

Harness reuse: w6-real-fixture.ts is copied unchanged from tester9974f463 (real server, exact external binaries, actual pairing, scratch-only profiles and cleanup); auth-helpers.ts already exists at210d745e. No mock server or product code is added. Environment names retain TEAMUP_W6_* for compatibility with that shared harness; writable directories are under scratch/P7/AT219/. Baseline manager/core/Web UI binaries must all come from exact210d745e and committed assets, without frontend rebuild.

Authoring checks: git diff --check only. No build, Playwright collection or browser run yet. Slot request is required before browser execution. This file is a case definition, not a fail-first verdict.

## P7 A21 additions (msg_y5f82vw8e64x1x0kqdyg255mhg)

Rebased onto landed da03d8d4; shared W-6 fixture kept at the landed version. AT219-01 remains unchanged with its preserved210d745e fail-first evidence.

All new cases are slice, real page/room, desktop and390px. Each writes the fixture's plugin config with mode0600, reloads it via empty-body POST, and verifies GET /v1/config's actual plugins["teamup.session-manager"].restart_policy.default. No host service or native worker is started. Page pairing/snapshot/Connected and Settings dialog are setup preconditions.

- AT219-02 (three parameterized cases): off => Keep agents stopped; last_state => Restart agents that were running; on => Restart all unpaused agents. Each displays the change sentence and has no editable restart radiogroup. Marked to run again when S4 lands.
- AT219-03: absent restart_policy.default => `Not set. Change it in plugins/teamup.session-manager.json.`; no guessed default or legacy control.
- AT219-04: proxy-fault only the real page's config read with HTTP500. Show today's `Couldn't load restart behavior` and `Try again`; remove fault and click Try again, then the absent-value line appears and error clears. Capture fault count and recovery reached. If the old page never reads config, missing expected error plus old route trace is product failure, not a fabricated response.

First failure stops each case. Recovery checks after a missing error/banner remain unexercised, never silently passed. No assertions about layout/implementation beyond A21's read-only line. No browser run or slot grant yet for these additions.

## Legacy restart mock-spec mapping (A21, msg_pbfmej9cgh4sthf6z29n08hwb4)

These replacements follow the explicit contract removal of editing; they do not relax the new read-only oracles. Only agents-after-restart.spec.ts changes its obsolete first two cases; unrelated host tests stay byte-identical.

| Removed legacy assertion | A21 replacement |
|---|---|
| Default last_state radio is checked | Current config label `Restart agents that were running`, change-file sentence, no `(default)` suffix, zero radios/save controls |
| Clicking on radio saves; on radio becomes checked | Change the mock plugin config externally to on; reopen Settings; read-only `Restart all unpaused agents` plus change-file sentence |
| Closing/reopening retains the saved on selection | Close/reopen remains exercised; latest external on value must be read back as a noneditable line |
| A PUT conflict shows `Changed elsewhere; showing the current setting.` and off radio checked | Editing/PUT conflict removed; external off config displays `Keep agents stopped` and the change-file sentence with no edit control |
| Retired route404 shows `Newer Teamup server required` and a terminal CLI instruction | GET/config404 is a read failure: exact `Couldn't load restart behavior`, `Try again`, no radios, then retry recovers to Not set after restoring the config read |
| Legacy editing-state alternatives | A21 absent => exact Not set sentence; unknown value => literal configured value plus the same change-file sentence; config500 also retains the read error and recovers |

Preserved without removal: light/dark screenshots including viewport width in filenames; Axe `.settings-panel` zero-violations check; Settings close/reopen; the manager-update/stop-reason restart dialog and focus assertions; failed live-feed never shown as zero workers; Add-agent restart when only Adopt is outdated. The latter three test bodies are verified byte-identical to parentbf17489f. Existing connection-retry C-9/C-10/C-12 oracles remain unchanged by the earlier N1 route migration.

Static diff/coverage preservation check only; no browser run, candidate acceptance or new fail-first claim. The earlier real-room AT219-02/03/04 proofs at217beb99 remain the recorded first failures, including AT219-04's explicitly unreached500/recovery branch.

## A23 punctuation amendment

AT219-02 and the remapped mock spec now assert the combined `<label>. Change it in plugins/teamup.session-manager.json.` line, rather than separate label/sentence fragments. The mock literal-value row requires the same full stop. `Not set.` stays single-stopped. All no-radio/save/default-suffix, accessibility/theme/reopen, error-recovery and unrelated host oracles remain unchanged. Authoring only; no new browser run.

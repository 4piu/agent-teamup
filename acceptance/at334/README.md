# AT-334 acceptance

## Changelog

- 2026-11-28: apply Alice's A-3 setup ruling: require Close on the phone sheet and its absence on the desktop hover card; retain reason geometry, badge/Close separation, bounds, axe and dialog checks. Native and phone results at 045353b9 carry; desktop execution waits for the post-install composition grant.

- 2026-11-28: extend A-3 for MC-4 to recovering update warnings and the longest app-changed needs-you text, including a state-only badge and full text bounds.
- 2026-11-28: resolve the dry-run setup failure with network access; use a synthetic native provider credential and real stopped worker, with no host-row seed; update the app-changed exact text per Alice.
- 2026-11-28: first cases and retained setup observations.

Frozen spec: `dev-notes/implementation/2026-11-28-at334-app-update-failures-contract-claude.md`
(notes 297daea), product base c5e7f526b21bfd92345b15ffd633b85c80f93cf7.
Tester-owned sources; no product changes.

| Case | Method and oracle |
| --- | --- |
| A-1, MU-1/MC-1/MC-2/MC-3 | Real host/core and installed OpenCode 2.4.2; private credential backup and app home. Add a synthetic Anthropic API-key credential used only for model-free startup. Create and stop a real worker on its listed model, then disconnect that synthetic provider in the stopped private native store. No host row is seeded or edited. Start must show the exact missing-model needs-you reason. The actual managed launch's native catalog must prove that provider absent while another provider and active credential remain. Repair through the shipping page to a different listed OpenCode model, then Start → running/idle. A post-repair GET `/api/session/<id>` for that same session must report the new model. The relay blocks prompt requests, and any attempt fails the case. |
| A-2, AV-1/AV-2/AV-3/LG-1 | Shared real-room/host harness and fake Claude app. Good start at version 1.0, stopped, then app-version becomes 1.1 and starts fail using its existing scripted startfail control. Live event ledger must contain the exact version warning, worker must stop at exact app-changed needs-you text, host log must carry the failed-start line, and launches must not continue. recovery_warning_ms=5000. |
| A-3, MC-3/MC-4 | Browser card at 1440 and 390 px, light/dark, on the suite's normal mock fixture. Cover needs-you with the longest app-changed text and recovering with AV-2's update warning. Each badge has only its state word; the entire reason has its own line below the badges, stays inside the card and clear of Close. Needs-you offers the Model button and dialog, with `Applies when it next starts.` and completion-aware submission. Bounds and accessibility checks run on cards/dialog; screenshots are recorded. |

Commands from repository root (`FU_BINARY` must be an absolute exact build and
`FU_EXPECTED_SHA256` its SHA-256; use an owned short disk-backed `FU_SCRATCH`):

```sh
go build -o /var/tmp/at334-tess/teamup-core ./cmd/teamup-core
FU_BINARY=/var/tmp/at334-tess/teamup-core \
  FU_EXPECTED_SHA256=<sha256> FU_SCRATCH=/var/tmp/at334-tess \
  AT334_DRY_RUN=1 go test -tags 'acceptance p6one' -count=1 -timeout 4m \
  -v -run '^TestAT334A1' ./acceptance/followup
FU_BINARY=/var/tmp/at334-tess/teamup-core \
  FU_EXPECTED_SHA256=<sha256> FU_SCRATCH=/var/tmp/at334-tess \
  go test -tags 'acceptance p6one' -count=1 -timeout 5m \
  -v -run '^TestAT334' ./acceptance/followup
cd plugins/webui
TEAMUP_BROWSER_SHARDS=2 npm run test:browser -- at334.spec.ts
```

A-1's `AT334_DRY_RUN=1` returns after initial real managed create, before
disconnecting the synthetic provider. Native startup and catalog discovery have
network access. The HTTP relay forwards native responses unchanged and refuses
prompt requests before they reach the app. The private native home is removed on success or failure,
after stopping the scratch room. Credentials and config values are never logged.
The copied app database is not a copied Teamup room database.

## First main observations

Retained evidence root: `~/Documents/Project/teamup-work/logs/at334/tess/`.
Core SHA-256: `3d3303b24a1d697bb8607a80386ddc0d3080ebdf05715a80cdef9e4406d5dd85`
(build identity dev/unknown; git product source pinned to c5e7f526).

- A-2: fails on AV-2 warning absent, AV-3 stays recovering, LG-1 line absent.
  `a2-main-first.log`, `scratch-evidence/case-1249631673/` event ledger and host log.
- A-3: all four keys fail at the absent Model value button (line 24), before
  dialog/layout/accessibility assertions. `a3-main-first.log` and
  `a3-main-first/` contain the reports, traces and manifests. No retries.
  Browser peak 1,410,260,992 bytes / 10 GiB, OOM delta 0, margin 86.87%.
- A-1: `dry-run-9.log` passes real managed create without prompts on
  `anthropic/claude-fable-5-2`. The earlier network-isolated dry runs and native
  policy experiments are retained as setup failures, not product failures.
  `a1-main-first.log` (tester commit 5b776da1; command and identity in
  `a1-first-proof.json`) fails MU-1: the worker stays recovering instead of
  needs-you. Its managed native launch reports only opencode enabled, one
  active credential, and the original Anthropic session model, with no prompt. Native observations are under
  `scratch-evidence/case-3494226662/`.

A-1's current core SHA-256 is
`89e2ff70c606936a700f7e1ad0f734f1a38d0beb9cdd0b4c8e968dbf436b7aab`;
product source is still c5e7f526. The earlier core digest above belongs to A-2/A-3.
The synthetic Anthropic credential has no real API access and is never used for
inference; the real copied credential supplies the remaining OpenCode catalog.

Alice's ruling `msg_qzgrj54qaj1br13dfjnkbpvzc4` keeps A-1 end to end and classifies
the original dry-run problem as setup. Read-only live observations found Gil's
21:54:15Z launch with the same `mcp:{teamup:{...}}` env-var shape and the native
log's `mcp connected` (24 tools) at 21:54:16Z. Installing the project plugin alone
did not repair the isolated dry run; allowing native network access did
(`dry-run-7.log`). No live process or configuration was changed. Native policy
experiments did not reliably hide the provider on managed Start, so they are
retained separately as `a1-main-setup-config.log` and `a1-main-setup-policy.log`.

Alice's MC-4 amendment (`msg_at6p3z38cnpwagatstq3sfm0bg`, notes02eabd9)
extends A-3 to recovering. AV-5 explicitly adds no A-2 acceptance change; A-2
does not restart the host. Bob's host head 067bf09b is input for Dave's
composition, not an acceptance authorization.

The amended A-3 cases were committed before execution. Final case source is
bf020fe4; `a3-mc4-main-first.log` and `a3-mc4-main-first/` record eight failures:
every card still puts the whole reason in its badge (expected zero badges
containing the reason, received one). `a3-mc4-first-proof.json` records the
command, heads, exclusions and resource evidence. Peak memory 1,371,004,928 /
10 GiB, OOM delta zero, margin 87.23%. Product source remains the frozen main
c5e7f526; the frontend and browser-test paths are unchanged on current main
524c5582 (verified by an empty diff).

Retained separately: `a3-mc4-setup-resource/` has the load-floor stop before
cases, with no verdict; `a3-mc4-initial/` has four valid needs-you failures and
four recovering failures caused by the tester using the spec's illustrative
Reconnecting label instead of the existing Recovering label. The final helper
checks the required reason/badge separation directly without deciding a label
rename. Full reason visibility, text rectangles inside the card, position
below the badges, Close separation, bounds and axe assertions remain intact.
No test was changed to make main pass.

A-2's final oracle now says `go back to 1.0.`, per Alice's text correction. Its
carried first-main failure remains decisive before that final string because
the warning and final needs-you transition were absent; A-2/A-3 were not rerun.

The repair-page driver, post-repair native check, A-3's dialog/bounds/axe checks
and A-2's no-retry assertion remain unexercised until their prerequisites pass.
These observations are fail-first evidence, not acceptance or a full browser run.

Cleanup: owned scratch processes/containers ended, copied credential homes and
builds removed, and the temporary node_modules link removed. Sanitized logs and
native observations are retained under the evidence root (scratch-evidence/);
the test-at334 branch/worktree remain for composition. Acceptance waits for
Dave's exact composed head.

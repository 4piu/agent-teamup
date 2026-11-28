# AT-334 acceptance

## Changelog

- 2026-11-28: first cases, main failures and native setup blocker.

Frozen spec: `dev-notes/implementation/2026-11-28-at334-app-update-failures-contract-claude.md`
(notes ba6f552), product base c5e7f526b21bfd92345b15ffd633b85c80f93cf7.
Tester-owned sources; no product changes.

| Case | Method and oracle |
| --- | --- |
| A-1, MU-1/MC-1/MC-2/MC-3 | Real host/core and installed OpenCode 2.4.2; private credential backup and settings home, network namespace, no inference. Set up a real session on a listed model and stop it, seed the scratch host's stored model to the now-absent provider (`opencode-go/glm-5.3`), then Start. Expect exact missing-model needs-you reason. Repair through the shipping page in a pinned browser container, expect the dialog text, completion, still needs-you, then Start → running/idle. A real post-repair GET `/api/session/<id>` must report the selected model. Native records must contain no prompt. This case is currently blocked in initial managed create: see below. |
| A-2, AV-1/AV-2/AV-3/LG-1 | Shared real-room/host harness and fake Claude app. Good start at version 1.0, stopped, then app-version becomes 1.1 and starts fail using its existing scripted startfail control. Live event ledger must contain the exact version warning, worker must stop at exact app-changed needs-you text, host log must carry the failed-start line, and launches must not continue. recovery_warning_ms=5000. |
| A-3, MC-3 | Browser card at 1440 and 390 px, light/dark, on the suite's normal mock fixture. Seed needs-you reason with missing model. Model value must be a button, dialog must say `Applies when it next starts.`, submission stays open until done, and layout bounds and accessibility checks run on card/dialog. Screenshots are recorded. |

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

A-1's `AT334_DRY_RUN=1` returns after initial real managed create, before seeding
the obsolete model. The app runs inside bubblewrap's private network namespace;
the only relay is a transparent HTTP-over-Unix transport. The host receives real
native responses. The private native home is removed on success or failure,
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
- A-1: **no MU-1 fail-first proof claimed**. Dry-run initially stopped on a
  missing build digest, then a fixture executable named `opencode` collided
  with OpenCode's TMPDIR/opencode directory (renamed to `opencode-relay`).
  The corrected dry run then reached real native session creation but timed
  out waiting for managed create's join. `native.jsonl` shows an active
  credential, zero enabled opencode-go models, real session reads, and an empty
  `/api/mcp` list. This is a setup/native-path blocker before MU-1.

The host provides `mcp:{teamup:{...}}` through OPENCODE_CONFIG_CONTENT.
OpenCode 2.4.2's model-free `mcp add --global` writes `mcp:{servers:{...}}`.
Installing the unchanged host config as a private native config file did not
produce an MCP connection either. That diagnostic was removed from the fixture;
no config envelope is translated and no startup defect is hidden. The source of
truth for the method/scope ruling is Alice; blocker packet
`msg_acx515hhtcjc4f99rb55en6mtg` copies Dave.

The repair-page driver, post-repair native check, A-3's dialog/bounds/axe checks
and A-2's no-retry assertion remain unexercised until their prerequisites pass.
These observations are fail-first evidence, not acceptance or a full browser run.

Cleanup: owned scratch processes/containers ended, copied credential homes and
builds removed, and the temporary node_modules link removed. Sanitized logs and
native observations are retained under the evidence root (scratch-evidence/);
the clean test-at334 branch/worktree remain for composition and the A-1 ruling.

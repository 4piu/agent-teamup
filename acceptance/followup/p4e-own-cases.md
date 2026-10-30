# P4e-own tester cases

Changelog: 2026-10-30 — Alice msg_s8bhfaaazqj3c5wh05h93dccv4 corrects CapacityAndRoute to the fixed-window R-28/R-29/DT-37 oracle; original candidate failure retained as a tester oracle error.

2026-10-30 — slice-level fail-first cases at redesign386e4fdb, task msg_2922may6m4d8ajcdymnm95bqvc. P6 acceptance preempted the initial checkpoint and later stopped under its context ruling; no native Copilot run.

Oracle source: frozen dev-notes42938c9, `implementation/interfaces/p4e-own.yaml`, with the assigned C-1/C-3/C-7/C-8 shared-delivery scenarios. No source-code behavior is used as an oracle. Existing test harnesses provide setup only. Build tag `p4eown` keeps these tester-owned files out of ordinary root runs. No product or developer-test edits.

```sh
go test -tags p4eown -count=1 -timeout 8m -run '^TestP4eOwn' -v ./cmd/teamup-core
```

Run from a normal user with an owned short disk-backed HOME/TMPDIR/GOTMPDIR, explicit existing GOMODCACHE/GOCACHE, scrubbed TEAMUP/OPENCODE/CLAUDE_CODE environment and GOMAXPROCS=2. The real-core harness starts and removes its own disposable room and invokes the project-selected executable. Generated-extension cases use a scripted bridge and model-free native SDK peer. Never attach to the user's Copilot for these cases.

| Case | Boundary and required outcome |
| --- | --- |
| C1NormalBatch | v2 real connector; two normal admissions2s apart, one ordered FMT31 batch at5s±1s, exactly batch_id/prompt; unread before matching accepted, both Seen after, not acknowledged, no extra handover |
| C3UrgentFlush | normal mail waiting, urgent admission; landing within1s includes both messages; accepted marks both Seen |
| C7RestartWaiting | connector process loss before handover; same member after restart, one landing with the waiting message once; accepted then Seen/no duplicate |
| C8RestartInFlightNewID | process loss after mail.land/before result; unread persists, restart lookup is uncertain, re-rendered landing has new batchID and same message once; accepted then Seen/no duplicate |
| Version1Refusal | valid old-version hello: exit1, no outbound frame, exact reinstall diagnostic on stderr |
| RefusedOutcomeText | refused result with matching batch ID keeps mail unseen; exact `Copilot didn't accept the mail: fixture denied.` in file and stderr |
| CapacityAndRoute | configured batch bound262144, aggregate message input over196608; one landing stays≤196608 UTF-8 bytes; whole shown IDs only get Seen, counted IDs stay unread, exact R-29/DT-30 overflow count and no backfill landing; exact capacity line on stderr and connector log, route `copilot/enqueue` and boundary text |
| ExtensionOutcomes/resolve-unreadable-return | exact session.send prompt/source/mode; resolve to an object whose application fields throw if read; accepted with original batch ID, no reason |
| /reject | rejected Error.message becomes refused reason |
| /reject512 |600 ASCII bytes truncate to exactly512 bytes |
| /reject-no-message | rejection without message uses String(error) |
| /missing-send | no function gives refused `session.send is unavailable` |
| /uncertain-late-resolution | promise resolves at31s; no result through32.5s (30s timeout is real wall clock) |
| /arrival-order | two landings call session.send one at a time, prompts and result batch IDs in arrival order |

Fourteen leaf cases. On the base, the seven real-core cases reach the missing v2 boundary (the version1 case reaches the old permissive protocol instead). Extension cases execute the generated artifact but stop at its old protocol: expected native call/results are absent or its hello is version1. Later timing, Seen, restart, capacity and timeout assertions are defined but may remain unreached in the first failing run; this does not establish those properties on the candidate.

Acceptance after review still requires the real signed-in Copilot app, only newly created own sessions under scratch/P4e-own, C1/C3/C7/C8 and byte-for-byte native enqueue evidence. Run each native scenario once and delete only sessions created by this task. Current cases do not establish native compatibility, real-app capacity, managed Copilot, P6-2, landing or install readiness.

Cleanup: harness cleanup is registered before bridge use, owned processes are closed/killed/reaped, scratch rooms shut down and directories removed. Keep this tester branch/worktree and first-failure evidence until landing. Detailed run/cleanup receipt: `teamup-work/logs/P4e-own/tester/`.

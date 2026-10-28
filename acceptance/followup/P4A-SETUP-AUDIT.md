# P4a-1 setup audit (2026-10-28)

Authority: Delivery PM msg_50mza2c17j7rcb17z22w6cafe8; inherited case list notes2b9c3dbd and contractA28/A29. Product reference637cf04a. Static fixture audit only: no compile, test, model, native app or room run, and no slot requested. Earlier first failures remain preserved. W-6 acceptance preempts this work.

All13 cases use the unchanged shared followup fixture: a fresh isolated project, exact hash-pinned installed core, actual Unix HTTP server, explicit enrollment/bootstrap, and cleanup. The runner inherits the separately prepared scratch environment and fingerprints; it does not create or substitute those prerequisites.

| Case | Setup/reference comparison | Audit result |
|---|---|---|
| C-24a self-only | Two enrolled/connected agents; JSON stored through target record route before cross-member requests | Distinct subjects/handles; record success is the required product observable, not a fixture assumed present |
| C-24b raw bytes | Raw HTTP body bypasses JSON re-encoding; exact revision header | Whitespace/escape/newline bytes retained; Content-Type checked |
| C-24c CAS | Revision0 GET, initial PUT, stale request, barrier-started concurrent writes | Same last-read revision in both writes; buffered result channel; transport errors return to main test without stranding WaitGroup |
| C-24d invalid JSON | Raw invalid bytes; prior stored valid record | Invalid body is not repaired by fixture encoding; both bytes/revision compared afterward |
| C-24e replaced | Same stable subject reconnects via shared newest-wins bootstrap; old handle retained separately | Missing replacement handle is explicit setup failure; old/new handles never substituted |
| C-24f lifecycle | Shared restart stops/starts real room and clears cached socket; reconnect helper validates fresh handle; dismissal uses current member revision | Dismissal action/refusal is setup-marked; record/row lifecycle assertions remain unchanged and unexercised beyond baseline missing route |
| C-24g bounds | Valid JSON with internal whitespace, exact lengths65535/65536/65537 | Raw body length counted before request; successful writes increment expected revision |
| C-24h opaque | Real accepted addressed message and second agent; before/after message/query/summary/record snapshots | Send is setup-marked; opaque contents and no-effect oracles unchanged |
| C-28 replay/live | TestSSEInitialReplayWakePrivacyAndShutdown (internal/httpapi/phaseb_test.go:247,312-314); phaseb.go durable writer | Outer SSE durable.event; JSON event_type and exact resource_id decoded. Separate positive control emits P4A_SETUP_FAILURE on timeout; member exclusion oracle not weakened |
| C-28 replay/live, channel/config/Seen setup | createChannel/getChannel return root documents; SetChannelCohort permits agents only; SeenRequest.ids; reloadConfig requires empty body | Root fields and revision checked; no humans in cohorts; POST config:reload now has no JSON body and requires outcome applied. Overrides use S3's documented flat per-member file; their route remains a prerequisite of candidate execution |
| C-28b visibility | Same audited channels/cohorts plus real sends/Seen/newest-wins bootstrap | Own-message exclusion uses own real sender; channel leave uses cohort replacement; replacement handle checked before old-handle oracle; receipt/summary oracles unchanged |
| C-28b instructions | TestRoomResourcesMessageReplayAndOwnInbox (server_test.go:273,302), TestInstructionEmptyTextHTTPUpdate (380+), bridges_test.go:132 | Absent channel instruction GET404 not_found means revision0; first PUT expected_revision0. Existing200 document supplies revision for subsequent CAS. Room instruction GET must still200; unrelated404 is not accepted |
| Room order/receipts | Three actual accepted messages; query after_sequence is exclusive; omit order for default ascending | Only order=newest is sent explicitly; limit2 produces has_more control; Seen changes only enrichment |
| C-28b fixed-size / C-33 room budget | Actual HTTP sends, three-row checkpoint then3000 and10000; summary timed over cached real socket | Output size normalizes only decimal number widths. Budget includes HTTP roundtrip; no fixture DB inserts or native/model route |

Durable-event counters now decode JSON event_type too; they do not confuse SSE envelope names with config/instruction event types. Resource comparisons use exact resource_id instead of substring matching. The stream's ascending sequence oracle remains intact, including permitted gaps.

## Fail-closed batch control

`run-p4a-cases.py` runs only explicit unique TestP4a names against an exact SHA-pinned tester binary, serially, each once with90s test timeout. The caller must hold the heavy slot, pin the core and exact source head, isolate all writable directories, fingerprint protected files and verify cleanup.

Setup HTTP operations use `p4SetupCheck` and the explicit `P4A_SETUP_FAILURE` marker. Product HTTP refusals use `P4A_PRODUCT_FAILURE`; network failures are setup failures. Positive-control failure is explicitly setup. Shared-harness failures without a marker, panics, timeout and cleanup failures are all unclassified stops. On any setup or unclassified failure the driver writes STOP-SETUP.json and starts no later case. It never infers setup from source line numbers. An unmarked product assertion conservatively stops too; that does not change its acceptance oracle.

## Verification and limits

Gofmt and git diff --check only; Python source parsed without execution. No baseline re-run or claim that the corrected setup has passed. Existing reference tests were inspected, not re-executed. Broad product oracles after each preserved first failure remain unexercised. Current evidence aggregate remains11 entry-point/product REDs,2 pending setup proofs. This audit authorizes no run, product change, weakened case or full acceptance verdict.

## A30 update (dev-notes6b05d16e)

C-24f after dismissal now asserts the old handle's401 (no guessed error code), then opens only its owned room DB read-only, runs `VACUUM INTO` a fresh file under the fixture root, and opens that copy read-only. Exact SQL counts require client_records(member_id)=0 and members(member_id)=1. The proof saves member ID, both counts, copy path and SHA256; FU_KEEP=1 must retain the copied evidence in the combined run. The existing pre-dismissal empty/revision/write/restart byte-preservation oracles stay.

A30 item2 audit: p4a_room_test.go and p4a_queries_test.go create all messages through real HTTP and make no direct recipient inserts, historical-schema construction or no-zero assertions. Historical0001/0011/0022/0023 fixtures are untouched. The post0036 migration test owns the no-zero check; these browser/API cases add no replacement migration oracle.

Planned combined fail-first at product22a132a8: C-24f plus the two pending audited setup cases C-28 and C-28b instructions, one tester binary and pinned baseline core, each once/90s/zero retries. Existing eleven baseline REDs are reused, not re-run. Fail-closed runner stops on setup or unclassified failure. Baseline cases that already pass are recorded PASS, not forced RED. The SQL lifecycle sub-oracle is unexercised if a preceding missing record route fails first. No run until a heavy-slot grant after AT-219 acceptance.

## S3 format-version correction (2026-10-28, msg_d3y9kkz2rvzmgz90wm3h859cyr)

`p4Config` is the only P4a member-config writer. Its flat member override now includes `format_version: 2`, required by S3 `internal/configprovider/members.go:61-64` (verified at core base `22a132a8`). It still writes the same delay, reloads with an empty body and requires `outcome: applied`. Every oracle is unchanged.

Audited all file writers in `acceptance/followup`: the sole member override writer was `p4Config`; `TestFUC7bStatePathKeyIsRefused` edits a plugin section, while S1b session-manager documents and binding registries use their own version-1 schemas and are unchanged. Backup restoration copies existing bytes; other writers produce service commands, binaries, logs or SQL evidence, not member configuration. Historical-schema fixtures are unchanged. No other helper requires this member-format fix. No test, build or runtime run was performed; the developer owns the corrected run.

## Seeded instruction-revision correction (2026-10-28)

`TestP4aC28bInstructionSummary` reads the starting room and Y-channel instruction revisions before writing. The summary must report Y at its initial revision + 1 and the room at its initial revision + 2. The same GET/decode/404-channel handling is shared through `p4InstructionRevision`; `p4Instruction` still sends the identical revision-checked PUT. This retains exact current revision, grouping, order, visibility, current channel and newest-cursor-empty assertions. Evidence: developer slice-02/manifest.md and instruction-revision-readonly.json; seeded room starts at 1, so two writes mean 3.

Audit of the other twelve cases: C-24a/b/c/d/e/f/g/h assert newly enrolled members' *client record* revisions, whose frozen empty-record baseline is 0; their numeric 0/1/2 expectations are intentional and unrelated to instruction seeding. C-28 filtered replay/live and C-28b summary visibility use read-back channel revisions. RoomOrderAndReceipts and C28bFixedSizeAndC33Budget assert no instruction revision. All are unchanged. Historical-schema fixtures remain unchanged. No test/build/runtime run was performed.

## C-33 explicit setup/case deadlines (2026-10-28)

Population remains 10,000 real `POST /v1/messages` admissions through `p4Send`. No SQL shortcut, migration fixture, batching or product edit. Developer slice-03 populated 5,901 in about 89.1 s; the prior 90 s Go cap expired before the timed query. Only `TestP4aC28bFixedSizeAndC33Budget` now gets Go 300 s and driver outer 315 s (both recorded per case). The other twelve cases retain Go90/outer105.

The volume case refuses an insufficient Go deadline up front, then caps API population at 240 s and reports a `P4A_SETUP_FAILURE` before the Go alarm, leaving cleanup time. It logs population separately. The required dataset, three-versus-3,000 fixed-shape check and final count=10,000 / elapsed strictly <200 ms are unchanged; the measurement still starts after population. The observed rate predicts about151 s, so 240 s is setup headroom, not a widened summary-performance oracle. A slower population remains a setup failure and earns no budget verdict. No tests/build/runtime runs were performed.

## C-33 actor eligibility correction (2026-10-28)

Both original sessions (human sender and agent summary reader) are synchronously renewed at setup start, every20s during population, before each3/3000-row checkpoint and immediately before the final timer. Each empty-body POST /v1/session:heartbeat must return200 and an expiry beyond the next renewal. Renewal failure is P4A_SETUP_FAILURE; no reconnect or retry. The 10,000 API admissions, fixed shape and <200ms measured query are unchanged. Full source-only end-to-end audit: P4A-C33-WALKTHROUGH.md. No runs/builds. Slice-05's expired-agent401 is setup-only evidence despite its retained raw product marker.

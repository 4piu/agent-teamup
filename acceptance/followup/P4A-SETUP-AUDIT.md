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

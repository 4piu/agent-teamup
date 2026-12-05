# SCALEHOST tester cases

Contract: `implementation/2026-11-04-scalehost-host-bounds-contract-claude.md`
and `implementation/interfaces/scalehost.yaml`, frozen dev-notes `0434475`.
Current base: main `4a7b7ee7cdc90ceead402bf9214ccfaf4854680e` (original failure evidence stays attributed to `96c8d316`). Duration ruling: dev-notes `b278cb2`, separate-host method ruling `9611439`.

| Case | Observable method and oracle | Tester source |
|---|---|---|
| A-1 | Real host, 30 model-free running workers, 2,000 physical JSONL files totaling 2 GiB. Observe process rchar and heartbeat timestamps for ten minutes at `candidate_refresh_ms=60000`; fail immediately if the ten-minute read budget is already exceeded, a heartbeat is >2 s late, or a Claude list error appears. An early failure is not a ten-minute pass. | `scalehost_soak_test.go` |
| A-2 | Same physical history and worker workload, append to five files; attach a syscall observer to the actual host. A background refresh may read only those five changed heads; report at most 200 newest Claude candidates. | `scalehost_cache_test.go` |
| A-3 | Actual host/adapters with model-free native wire peers. Count distinct native list-process PIDs, separately from capability-only launches, for ten minutes at `candidate_refresh_ms=60000`; at most eleven per app including startup, plus one list-only read per event-stream opening. Every other pair of starts stays at least 60 seconds apart. | `scalehost_soak_test.go`, session-manager `acceptance/scalehost-native` |
| A-4 | Owner-signed real Codex in a scratch project, persist one owned conversation; after five seconds open Add existing in a newly paired scratch browser. Require the real refresh route's 204 and that conversation in choices within 20 s without closing. | `scalehost_browser_test.go`, `scalehost-browser.mjs` |
| A-5 | Actual host service with 30 worker actors and a Candidates implementation blocked for 15 s. Keep heartbeat, command-fetch and report timing, and exactly one coalesced extra read. This is a component slice rather than a native run. | session-manager `internal/hostservice/scalehost_acceptance_test.go` |
| A-6 | Real schema reload and report: 2,000 physical Claude transcripts; change maximum to 50, then invalid zero, preserving the accepted 50 and exposing the configuration problem. A second real-host arm feeds 2,000 native candidates through native-sized pages for each other app: precondition 200 each, then live maximum 50 each. | `scalehost_cases_test.go`, session-manager `acceptance/scalehost-native` |
| A-7 | Thirty real Codex workers, five sequential clears each, plus one owned person thread. Every clear done; read old thread, assert absence from paginated archived=false list, exact 31 unarchived project threads including new and person threads. Stop at the first decisive violation. | `scalehost_codex_test.go` |
| A-8 | Real Claude, Copilot and OpenCode workers in scratch projects: clear done, new identity differs, old conversation opens via each app's actual native transport. Browser arms assert exact kept/archived confirmation for all four offers. | `scalehost_keep_test.go`, `browser-tests/scalehost.spec.ts` |
| A-9 | Actual worker actor and SQLite operation store with fake archive failure: done plus exact host-log line. A child Go-test process is killed at the pending archive boundary and the persisted actor/store restarted: archive step runs once and operation completes. This is a component crash/restart slice, not a claim of a full host-process crash run. | session-manager `internal/worker/scalehost_acceptance_test.go` |
| A-10 | Actual authenticated room routes and independent service/member/person event streams: forbidden 403, disconnected 409, body/query 400 exact text; accepted 204 hint reaches only the targeted host service. | `scalehost_cases_test.go` |
| A-11 | Actual host with deliberately failing Codex capability process and a running model-free Claude worker. Ten minutes at `candidate_refresh_ms=60000`, at most eleven failing capability launches including startup, no two less than 60 seconds apart, Claude worker remains running. Early excess proves failure, not an hour pass. | `scalehost_soak_test.go` |

The mock handler for POST `/v1/hosts/{host_id}/candidates:refresh` is tester-owned.
Browser controls additionally retain selected conversations across new host lists,
clear vanished choices, and keep the dialog usable with the exact warning after
refusal or a 15-second unanswered refresh.

Real-app fixtures use the user's signed-in apps from owned scratch projects.
Only sessions/conversations created by these fixtures are deleted. Private homes
and model-free peers are used for the synthetic read/soak workloads. No fixture
uses the live room, Gus, another worker, or shared mock port 4179.

A-1/A-2/A-3 retain separate owned hosts and may run concurrently; A-2 retains its strace observer off A-1's rchar host. A-11 has its own host in parallel. Run A-2 in a separate test process because its observer uses a process environment setting. A-2 observes the same ten-minute window with five changed files; all file-read, head-size and report-order oracles remain unchanged.

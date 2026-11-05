# PAGEFIX1 tester cases and fail-first manifest

## Changelog

- 2026-11-05: add real-room desktop/phone cases, settled A-3 oracle, fail-first evidence and case costs.

## Assignment and result

Base product: `2afeaf92` (exact full hash in build-provenance.json). Tester code head: `21e469b75c1b7ad6ecb4645dd6f54a1c9c88db63`. Only browser-tests paths changed; committed shipping assets are the base assets. No acceptance verdict, source approval, landing or install is claimed. A-7 belongs to the developer (unit coverage); this packet owns A-1–A-6 and A-8.

The final 33 applicable entries yield **25 expected product failures and 8 passing controls**. The desktop-only A-5 entry is skipped because its contract specifies phone width. Original failures, traces, setup errors and corrected proofs are retained separately. No timing failure is called flaky.

## Cases

| Case | Method and oracle |
|---|---|
| A-1 / F-1 | Create alpha and require its open heading and focus. Separately refuse beta instruction PUT; require CH-4 text, retained dialog and beta open behind it. |
| A-2 / F-2 | Select alpha, enter a personal view and reload; alpha must open. Separate archived-alpha and throwing last-channel-read controls must open global. |
| A-3 / F-3 | Person + eight agents in team; own Everyone message, Reply all → Everyone. Dismiss eighth agent, Reply → Everyone. Add ninth agent to audience, Reply → seven individual original active recipients. |
| A-4 / F-4 | Two explicit recipient pills, Reply, Cancel → original two. Everyone, Reply all, Cancel → Everyone; no reply row. |
| A-5 / F-5 | Phone search with 45 real messages, load 40, Enter then type-and-revert before debounce. Preserve 40 results and zero new room search reads. |
| A-6 / F-6 | Hold durable send events at SSE boundary; serve real pre-send snapshot and bounded history excluding the new send. Force cursor_reset or full resync via loss + visibility activation. Observe every painted frame from send-response admission; retain message and count exactly one message-list replacement commit through read-only React DevTools observation. |
| A-8 / F-7 | For you/Mentions row, Questions row→detail→Open the message, and Open the reply. Fault one bounded history page with 500; Retry must repeat target read and pages and focus the target. Fault target document with 404; require unavailable text with no Retry (Open the reply button replaced). For you/Mentions notice is inside the affected row. |

A-3 and the Questions entry point follow Alice's 2026-11-05 spec correction. The first A-3 departure arm was superseded by that ruling; its original evidence is retained, not used as a verdict.

## Evidence and commands

Evidence root: `/home/foo/Documents/Project/teamup-work/logs/PAGEFIX1/`. `canonical-results.json` maps every applicable case to the authoritative run, duration, full errors and attachments. `build-provenance.json` records exact product/test heads, build commands and binary/shipping hashes. Each run has its command script, run.log, Playwright JSON, first-failure trace and per-room setup/cleanup JSON.

Run recipes: `run-base.sh`, `run-base-corrected.sh`, `run-base-phone.sh`, `run-base-delta.sh`, `run-base-atomic.sh` in the evidence root. Each command uses the selected base-built manager/core/Web UI, private scratch and external evidence roots, retries=0 and two independent case workers. No mock server or shared port is used.

| Run | Purpose | Wall seconds |
|---|---|
| base | First attempt; valid desktop A-1/A-2/A-4 proof; stopped after fixture issues | 70.40 |
| base-corrected | Correct instruction URL predicate, settled A-3, valid send recipient, off-channel open target | 75.85 |
| base-phone | Previously unexecuted phone A-1 alpha, A-2 and A-4 | 26.35 |
| base-delta | Correct mention span, bounded-page 500 and per-row notices; admission frame observer | 74.37 |
| base-atomic | Complete A-6 single-replacement-commit observation | 18.41 |

Initial setup errors: beta interception originally failed to match the authenticated query URL; A-6 initially lacked a real recipient; initial Mentions input used a wrong request shape. They are fixture errors, not product failures. Corrections preserve the expected behavior. Only affected or previously unexecuted cases reran; unchanged valid proofs are carried. The final code also strengthens A-8 from a target-document 500 to the contract's bounded-page 500 and scopes personal-view notices to their row.

## Cost per applicable entry

Worker hold is elapsed worker occupancy including fixture setup/teardown and assertion wait; it is not CPU time or a claim of exclusive machine ownership. Each occupied worker owns one Chromium context plus a private manager/core/Web UI room. Wall and hold are the same per-case elapsed interval.

| Viewport | Case | Outcome | Wall s | Worker hold s | Evidence run |
|---|---|---|---|---|---|
| desktop | A-1 F-1 beta opens even when instruction save fails | failed | 8.74 | 8.74 | base-corrected |
| phone | A-1 F-1 beta opens even when instruction save fails | failed | 8.91 | 8.91 | base-corrected |
| desktop | A-1 F-1 create opens alpha and focuses heading | failed | 8.76 | 8.76 | base |
| phone | A-1 F-1 create opens alpha and focuses heading | failed | 8.95 | 8.95 | base-phone |
| desktop | A-2 F-2 archived channel and throwing preference read use global | passed | 2.19 | 2.19 | base |
| phone | A-2 F-2 archived channel and throwing preference read use global | passed | 2.03 | 2.03 | base-phone |
| desktop | A-2 F-2 reload remembers last channel through a personal view | failed | 8.97 | 8.97 | base |
| phone | A-2 F-2 reload remembers last channel through a personal view | failed | 9.16 | 9.16 | base-phone |
| desktop | A-3 F-3 own Everyone reply tracks audience equality | failed | 16.86 | 16.86 | base-corrected |
| phone | A-3 F-3 own Everyone reply tracks audience equality | failed | 9.96 | 9.96 | base-corrected |
| desktop | A-4 F-4 Cancel restores explicit and Everyone addressing | failed | 16.36 | 16.36 | base |
| phone | A-4 F-4 Cancel restores explicit and Everyone addressing | failed | 16.42 | 16.42 | base-phone |
| phone | A-5 F-5 phone Enter and reverted typing keep 40 results without reads | failed | 1.93 | 1.93 | base-corrected |
| desktop | A-6 F-6 cursor_reset retains send in every painted frame | failed | 8.89 | 8.89 | base-atomic |
| phone | A-6 F-6 cursor_reset retains send in every painted frame | failed | 8.78 | 8.78 | base-atomic |
| desktop | A-6 F-6 full_resync retains send in every painted frame | failed | 8.79 | 8.79 | base-atomic |
| phone | A-6 F-6 full_resync retains send in every painted frame | failed | 8.67 | 8.67 | base-atomic |
| desktop | A-8 F-7 For you 404 notice and recovery | failed | 8.64 | 8.64 | base-delta |
| phone | A-8 F-7 For you 404 notice and recovery | failed | 8.85 | 8.85 | base-delta |
| desktop | A-8 F-7 For you 500 notice and recovery | failed | 8.78 | 8.78 | base-delta |
| phone | A-8 F-7 For you 500 notice and recovery | failed | 8.98 | 8.98 | base-delta |
| desktop | A-8 F-7 Mentions 404 notice and recovery | failed | 8.64 | 8.64 | base-delta |
| phone | A-8 F-7 Mentions 404 notice and recovery | failed | 8.93 | 8.93 | base-delta |
| desktop | A-8 F-7 Mentions 500 notice and recovery | failed | 8.79 | 8.79 | base-delta |
| phone | A-8 F-7 Mentions 500 notice and recovery | failed | 9.00 | 9.00 | base-delta |
| desktop | A-8 F-7 Open the reply 404 notice and recovery | failed | 8.74 | 8.74 | base-delta |
| phone | A-8 F-7 Open the reply 404 notice and recovery | failed | 8.94 | 8.94 | base-delta |
| desktop | A-8 F-7 Open the reply 500 notice and recovery | passed | 1.86 | 1.86 | base-delta |
| phone | A-8 F-7 Open the reply 500 notice and recovery | passed | 2.05 | 2.05 | base-delta |
| desktop | A-8 F-7 Questions 404 notice and recovery | passed | 1.69 | 1.69 | base-delta |
| phone | A-8 F-7 Questions 404 notice and recovery | passed | 1.84 | 1.84 | base-delta |
| desktop | A-8 F-7 Questions 500 notice and recovery | passed | 1.87 | 1.87 | base-delta |
| phone | A-8 F-7 Questions 500 notice and recovery | passed | 2.08 | 2.08 | base-delta |

## Limits and next step

Initial resource preflight: load 0.25, about 10 GiB RAM available, 34 GiB disk free; a later check remained below load 1 with about 10 GiB available. Phone remainder and delta runs briefly overlapped with disjoint cases, rooms and output roots. All cases are isolated; no indivisible shared resource was found. There was no prior serial run of this new case list to compare; suite-sharding work AT-276 remains untouched.

The tests use private real rooms, committed shipping assets and model-free fixture agents. Faults occur at the browser network/event boundary only. The A-6 DevTools observer reads message-array commits without invoking controller methods or changing product code; its positive control observed startup/send and exactly one replacement commit in all four base scenarios. Frame persistence fails as intended.

Ian composes this tester branch first and preserves these files unchanged. Acceptance waits for the exact independently reviewed, merge-ready shipping build; then run these cases and the contract's affected existing suites once at that head, with exploratory desktop/phone use. The developer supplies A-7 unit/type/asset evidence.

Cleanup: all test-created room processes were stopped by the fixture; every scratch room and disposable home was removed and cleanup JSON confirms unreachable room state. The tester worktree/branch, base binaries and durable logs/traces are kept for composition, acceptance and fixes until landing; Dave owns the final worktree cleanup and post-install evidence removal. No live room, owner app or native model conversation was touched.

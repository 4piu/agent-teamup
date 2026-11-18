# WORKERVIEW acceptance cases (AT-320)

## Changelog

- 2026-11-18: Alice's 73ae513 ruling keeps the existing busy-Clear refusal; B-3 verifies refusal without panel replacement, then finishes the turn and clears while idle. Correct stale page fixtures to include worker.activity:null.

- 2026-11-18: record Alice's c90f64f proof allocation: OpenCode positional overlap is proven by Uma's page-store unit and host U-5; the late-result arm remains in the browser. Remove the superseded pending-coverage note.

- 2026-11-18: Rex's 2a695f0 text check confirms the overlap row starts at 499, not the old probe's faulty 500. Extend the late-result browser arm to reload its evicted call, retain its original position/summary and apply the held failure status/output; contiguity alone is insufficient.

- 2026-11-18: adopt Alice's 2a695f0 positional-repeat/status-only distinction. B-2 names both of Rex's probes: `[[498,500]]` (lost OpenCode boundary row) and `[[400,500]]` (orphan late result). Each page records all full IDs it brought; result-only updates belong to no page.

- 2026-11-18: adopt Alice's 1b1a612 window model; B-2 adds a real-host late result whose call page was evicted. Verify the delivered result-only wire item is hidden, joins no shown page, and leaves exact contiguous ranges through another whole-page drop and older reload.

- 2026-11-18: adopt Alice's b8f8834 whole-page eviction ruling: settled windows hold at most 500 items; observed DOM high-water never exceeds 600. Retained ranges remain contiguous.

- 2026-11-18: adopt Alice's final rulings (7bc15d7), including B-5 role projection, idle/busy Clear, removal and paused live reads after eviction. Correct browser pairing readiness, message headers and direct live-member frames.
- 2026-11-18: first tester case list and model-free real-room harness at product base 8d526f8c.

The operator sees a worker's current activity, opens its saved conversation,
loads older items on scroll and sees new items while the worker works. History
stays in the app's storage. The frozen WORKERVIEW interface and rules are the
oracles. Tests are independent of developer units U-1–U-5, U-7 and U-8.

| Case | Plain-English check | Method and oracle |
|---|---|---|
| U-6 | Read the newest and preceding pages of the probe's largest Claude and Codex histories, without starting either app or writing its files. | Candidate adapter `History` seam, executables `/bin/false`; first newest then `before`; each answer <300 ms and <8 MiB actually read, ≤100 items and ≤192 KiB item JSON. `/proc/self/io` rchar delta measures all reads conservatively (the baseline counter-file read is subtracted); metadata before/after records growth without retaining owner text. No warm-up or retry. |
| U-9 | Exercise all four routes with a real core and protocol host. Validate actual activity projection and a separate `live.member` stream, read delivery, a four-kind answer page and error answer against the frozen schemas. | The current interface YAML is normalized to JSON at invocation and its hash retained. The host owns its authenticated session. A real agent attempting a conversation read is refused before looking up a nonexistent worker. No mocked success route. |
| B-1 | A busy worker runs a shell command then edits a file. Its roster row, card, panel tool rows and panel status follow; idle clears its activity and fetches the final reply. | Real core, real host, real adapter and proxy, shared model-free Claude stand-in. Stand-in executes `printf`, writes a file, appends native-shaped history records and emits live frames; two file barriers hold stages for observation. Panel tools and status observed within 3 s per stage; row/card contain exact text and tooltip. Details exposes Input and Output. The helper independently proves its stdout, actual effects and disk history before browser execution. |
| B-2 | Scroll a 5,000-item history upward, exceed the retention window, jump to latest, scroll away and receive new activity, receive 600 new items while Jump to latest suspends reads and another 600 after returning. | A real history file, real reader/relay, two-second live reads; `before` requests observed; ≤500 displayed prompt items after each drop and ≤600 at the observed DOM high-water, unique visible identities and wire IDs, oldest evicted, Jump to latest and New activity work; bottom-follow remains at bottom. |
| B-2 late result | A tool call is loaded, its page evicted by partial live pages, and its late result arrives alongside one new prompt at the 500-item boundary. | Real native JSONL and real host/relay. Confirm the wire delivers a result-only item, no Details/tool row is created, exact shown range becomes 600–1000 after a whole-page drop, and older reload restores 500–999 without a gap. A further older page restores the call between prompts 499 and 500, with the held failed result/output applied and range 401–896 retained. Desktop and phone. |
| B-2 positional overlap — Rex `[[498,500]]` probe | A first page brings 400–499; the next `after` brings 499–597 with opaque `older` for row 499. After the first page is evicted, row 499 must remain shown once through the next page's membership. Reading older ends at 498 and reconnects to 499 with no gap. | WV-19 at 2a695f0: a full positional repeat belongs to each page that brought it; display once at the earliest kept page's position. As Alice ruled at c90f64f, Uma's page-store unit proves this positional-overlap arm and U-5 covers the host side. Rex independently verifies the store probe alongside the late-result probe. The browser harness covers the late-result arm; no OpenCode browser arm is required. |
| B-2 status-only result — Rex `[[400,500]]` probe | A late result whose call page was evicted cannot resurrect that old call, claim a place in the arriving page, or create a gap. | WV-19 at 2a695f0: result-only IDs belong to no page and wait aside. The real-host late-result browser case above checks the delivered update and exact ranges; Uma's store-unit probe and Rex's independent review must pass together with the positional-overlap probe. |
| B-3a | A stopped worker's saved conversation opens. | Exact saved-conversation status, three stored prompts and Start of the conversation. |
| B-3b | The host disconnects with the panel open, then returns. | Exact disconnected text, existing items retained, no conversation read during an observed >2 s offline period; offline status clears on real host reconnect. |
| B-3c | Refuse Clear while busy without replacing the panel; after the turn ends, clear while idle, then remove it with its panel open. | Busy Clear is refused with the existing exact text and retains the panel; allowed idle Clear completion replaces it immediately; exact new-conversation text, old items removed; a later turn appears; removal closes the panel and focuses the roster heading. |
| B-3d | History becomes unreadable during live reads, then readable again. | Real file permission fault; after three failed live reads one Alert with exact Claude Code failure and Try again, old items retained; retry recovers. Alert and header stay pinned while items scroll. |
| B-4 | Use the panel on desktop and a 390 px phone. | 560 px side sheet/full-screen phone, viewport height; only item area scrolls, pinned header/footer, no document scrolling, Details expands with aria-expanded and Input/Output, prompt Markdown stays literal, reply Markdown is sanitized, failed tool icon is named, Close returns focus; screenshots retained. B-3d covers pinned Alert. |
| B-5 | Only the operator can open Conversation, and only while the managed worker's host is online. | Real operator running/stopped and real offline host. Non-operator menu uses the existing page fixture's role projection, with a seeded online managed worker, as Alice ruled. Actual route refusal remains separate in U-9 and Bob's U-8. |

Dedicated `.case.ts` files are collected by `playwright.workerview.config.ts` only, so the general browser gate does not invoke this real-host harness without its private binaries and homes.

All browser cases run on desktop and phone; conformance runs once on desktop.
Each case has its own real room, private homes, ports, files and evidence. Two
workers may run cases in parallel. No actual native app, signed-in account,
real model or live-room copy is used by B-1–B-5 or U-9.

## Commands

From the tester worktree, after committing the tester files:

```sh
/usr/bin/python3 acceptance/workerview/run-browser.py --head <exact-head> \
  --scratch <new-card-scratch-path> --evidence <new-card-log-path> \
  --node-modules <existing-webui-node-modules> \
  --interface <current-frozen-workerview.yaml>
python acceptance/workerview/run-scale.py --head <exact-head> \
  --scratch <new-card-scratch-path> --evidence <new-card-log-path> \
  --inputs <probe-path-metadata.json>
```

The browser runner builds the real Go binaries and tester fixtures, uses the
candidate's committed shipping assets unchanged, saves binary/interface hashes,
checks resources, and runs Playwright 1.63 in the existing isolated container.
No test retry. Setup failures are recorded separately from product assertions.
U-6's runner builds a temporary exact-head source archive with the tester helper;
it never adds a command to the product tree. A base missing the frozen History
seam fails at compilation before any history read.

When Dave schedules exact-reviewed composed acceptance, run U-6, U-9, B-1–B-5,
the full sharded browser gate and screenshot catalog against the ratchet. Keep
original baseline and any setup corrections separate. Do not call this fail-first
handoff acceptance, Ready, or install authorization.

## L-1 install smoke plan (not executed)

After separate owner authorization for the exact installation and smoke, use
one existing busy managed Claude worker and one existing managed Codex worker,
chosen with Dave so no turn is created or existing worker interrupted. In the
operator browser verify an activity line; open each Conversation panel, confirm
the latest turn's prompt/reply/tool rows, and observe appended tool/text activity
while the worker continues its existing assignment. Close the panels. Record
installed build, the two existing member identities, observed activity, newest
cursor advancement, timing and screenshots. Do not send a new prompt or change
worker state. A worker that is not busy is a setup/precondition wait requiring
Dave to schedule an eligible existing worker; it is not a pass. L-1 remains
pending until the actual authorized live use succeeds.

Cleanup: runners stop their owned containers, Web UI clients, test rooms and
fake apps and remove private scratch homes/history/source archives. Tester
branch/worktree is retained for composition and fixes until landing; durable
logs/traces/case screenshots remain under logs/AT-320/tess until installation
smoke passes and Dave performs card cleanup. No existing app conversation is
created, modified or archived by the model-free tests.

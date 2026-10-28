# AT-221 current mapping — P7 A26

Authority: P7 A26, following A6.4/A8/A9/A15-A17. All seven former live Retry cases are re-expressed, not skipped. There are still 13 cases per width (26 total). Product/shipping content remains cffbcd46. Ordinary failed-read Retry checks (C-10) stay unchanged.

| Retired oracle | Current at-least-as-strict A26 oracle |
|---|---|
| C-2 click starts one snapshot + one stream and waits for first snapshot | One automatic reopen, same cursor, **zero** snapshot/history reads and zero probes; quiet SSE headers suffice (A8.1), connection normal and loss notice cleared |
| C-3 snapshot failure settles Retry | Cursor replay adds two pending items while preserving all prior IDs, body text and order; no missing/duplicate/stale body; zero full snapshot/history reads |
| C-3 history failure settles Retry | Same item-completeness check with each durable replay frame duplicated, asserting each ID once; no full snapshot/history reads |
| C-3 pre-snapshot stream failure settles Retry | Eight strictly serial attempts, seven pre-open failures, seven and only seven guarded instruction probes, no snapshot/history reread; cursor identical on all attempts; intervals 250/500/1000/2000/4000/8000/10000/10000 ms, proving doubling and the 10 s cap |
| C-7 one click owns one request each | One pending automatic reopen held longer than the first two backoff delays; still exactly one request in flight, same cursor, zero full rereads/probes |
| C-7 double click deduplicates work | Three loss/recovery rounds with rapid repeated cut/restore signals while each attempt is held; exactly one attempt per round and maximum one active request, zero full rereads/probes |
| User Retry stays visible while pending | Sole loss notice within 1 s, remains through a 1.1 s pending reopen and clears on stream open, no manual Retry, no success banner, exactly one reopen |

Backoff samples use real browser/network timers. Each lower bound allows 40 ms of wall-clock/scheduling measurement tolerance; each upper bound is configured delay + 1 s. Raw timestamps, expected delays and counts are attached. The longer 60 s test deadline permits the two 10 s capped intervals and does not enlarge any retry delay oracle. All ordinary cases retain original 30 s case / 5 s expect timeouts.

The shared mock fault helper closes only existing room event responses. Its quiet stream flushes real SSE headers, and its replay emits stored durable message envelopes after the requested cursor (optionally twice). It supplies data/faults, never page state or product methods. Other mock behavior is unchanged. Each case first proves an opened stream; failed initial connect is never substituted for stream loss.

The six other cases retain their original attachment/ordinary-read/lease assertions; the attachment/live-failure prerequisite uses A6.4's sole notice. This is mock test maintenance, not real-room acceptance.

## Historical first mapping at 74f535b6


Base: redesign cffbcd4655f1d70514b950a058e181eb444bbd62. Test maintenance only; shipping assets unchanged. Each of the 13 cases runs once at desktop and 390 px, serially, zero retries, using a private mock port.

## Assertion mapping

The authority is `dev-notes/implementation/2026-10-27-p7-webui-contract-claude.md`.

- Every exact `Disconnected.` lookup in the stream-failure setup and cases becomes `Lost the live connection. Reconnecting…`: A6 item 4 and A9 item 2 say this is the only notice after stream loss. Header `Disconnected` is not the notice and is not substituted as an oracle.
- C-3's additional `Can't reach the room.` prerequisite becomes the same sole notice under A6 item 4/A9 item 2. The later explicit-retry failure assertions remain unchanged.
- C-2's title names stream opening, not the first valid snapshot: A8 item 1 and A10 item 1 establish connected at stream open, including a quiet stream. Its existing `data-state=connected` assertion is retained.
- All explicit Retry/Retrying assertions, count checks (snapshot=1, history=1, stream=1; C-2 snapshot/stream=1), click/double-click mechanics, pending gates, attachment limits checks, lease checks and existing timeouts are retained. No test is skipped or marked expected-failure.

## Unresolved contract conflict, deliberately retained for the run

The old fixture aborts the event request after the initial snapshot/history. That is a stream failure. A9 item 2 requires cursor recovery and the sole notice, so the current page exposes no explicit Retry on this route. A15 first bullet and A16/A17 require cursor resume and a small guarded probe on a failed reopen, not the former full snapshot/history reread.

Consequently seven cases at each width still demand a removed action: C-2; C-3 snapshot/history/pre-snapshot stream (3); C-7 one/double click (2); and user retry pending (1). Retaining their old click/request-count oracles while remapping them to automatic stream recovery is contradictory. Changing the fixture to an unrelated initial snapshot failure would avoid the actual stream-loss path; this change does not do that. The authorized single run records the first failure for a design/scope ruling, rather than weakening these oracles.

The eighth former failure, attachment sending while live events fail, needs only the A6/A9 notice mapping; all attachment oracles remain unchanged. The five formerly passing cases remain unchanged.

This is mock-only maintenance evidence, not real-room acceptance. Raw run output, JSON per-case results and cleanup/isolation evidence are under `teamup-work/logs/P7/AT221/`.

## Review T1: restore the scrolled-back precondition

Both C-7 variants now first prove that populated history is scrollable, set `#message-scroller.scrollTop = 0`, cross two paint frames and require top=0 before the first loss. Every recovery round requires top=0, the same first message ID and its same relative row offset (within 1 CSS pixel), with before/after evidence attached. A26's counts remain exactly unchanged: one attempt per round, max one in flight, same cursor, and **zero snapshot, history and probe reads**. No older-page count exclusion is introduced: this fixture's programmatic scroll is the original precondition, not a wheel/touch paging gesture. Any unexpected paging request still fails the unchanged zero-history count. The S5/I1 tab-lifetime case is unchanged.

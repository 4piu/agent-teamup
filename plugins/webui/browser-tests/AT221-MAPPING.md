# AT-221 connection-retry mapping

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

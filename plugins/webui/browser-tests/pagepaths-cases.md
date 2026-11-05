# PAGEPATHS / JUMPTO tester case list

2026-11-05: ruling 110f386 adds answered question detail Open the reply to
A-4c, desktop/phone. Seed an answered operations question with its stored
reply ID, open its detail from Answered while global is the selected channel,
fault the reply older-page read, retain Questions detail and its control with
failure/Retry, then Retry to operations with focus/centring and all3 reads.
Dave msg_93362bcp7vhwm5rxsc0r16pm7c: final-head run selects4 previous
Search/attachments keys +2 Open the reply +14 original navigation keys,
once each; two isolated shards, zero retries. Other passing evidence carried.

2026-11-05: Alice approves the Search method correction: assert the dropdown
status line text and Retry separately, retaining exact failure text and all
Retry assertions. At 720874e9 rerun the four failed A-4c keys plus Teamup mail
and reply quote (four keys), whose shared open-failure helper changed. Carry
the other 16 passes: their product paths are unchanged by this delta. Two
isolated shards, zero retries; previous first failures retained.

2026-11-05: B-3 sweep 0f50de9 adds A-4c for Search, attachments, Teamup
mail and reply quotes (each desktop/phone), failed cross-channel open then
Retry, source failure visible and current window unchanged. Search/Settings
close only after success. A-4c uses the existing JUMPTO A-3 centre tolerance.
Alice's b554491 ruling defines centring in A-4b/A-4c as wholly inside
#message-scroller, with centre delta at most 25% of its height. The phone
held-paging method closes Channels before Jump to latest. The expanded
exact selection is 14 prior failed keys + A-4b (2) + A-4c (8) = 24; parallel
shards have separate ports/homes/output and retry zero, shared mutable mock
exclusive within each shard. Earlier 16-key failures remain preserved.

2026-11-05: owner ruling 78ae086 adds JUMPTO A-4b: a cross-channel
unread badge open fails its older-page read, retains the current channel and
window with the failure/Retry there, then Retry repeats the whole open and
centres/focuses the target. A-10 methods start a new channel-entry episode
before reaching the next unread and explicitly load older before history
Retry. Existing assertions are retained. Run the 14 prior failures plus A-4b
once per viewport where selected, using isolated shards with separate ports,
homes and output; one worker per shard, retries zero. The mutable mock is
exclusive within each shard. This bounded run has 16 project/file/title keys.

2026-11-05: A-10 uses Alice’s b2cf4e8 ruling: shared mock events and write
responses match the core; Answered supports before_sequence in every mode.
Unread fault/delay controls target /unread; counts and first targets derive
from history read_state. Removed search targets answer 404 on their ID read.
PS-6 requires no inbox read and one unread summary at startup; all badge,
target, sizing and user-visible failure assertions are preserved. Composer
setup and the two attachment oracles remain as committed at a6aa9b0d.

2026-11-04: A-10 follows Alice’s 1cbbd88 first-page merge oracles: new-file
refresh keeps all 55 loaded rows behind the new row (56); removal keeps the
other 99 in order; both continue older paging without gaps or duplicates.
Composer setup settles Seen, the following unread summary and actual message
reads, preserving all sizing assertions (Alice’s 19:19 ruling).

2026-11-04: A-12 selects Newest first before the burst, establishing that
the new file belongs to the first page whose refresh the case checks.

Changelog: 2026-11-04 first cases from frozen PAGEPATHS 28c3ec3,
9cb6c41/b278cb2 and JUMPTO 41186bd. Base main 58aac898 (owner branch rename; no source change).
2026-11-04: f16def0 defines A-6 agent presence/activity/worker churn plus one
human automatic Away; fixture corrections preserve the original run separately.

The slice cases use the shared mock room and committed shipping assets. They
are browser/interface proofs, not a real-core or live-room acceptance claim.
The PAGEPATHS volume fixture has 100000 + 9×10000 messages, 50000 unread,
30 agents, 5000 answered batches and 10000 attachments. JUMPTO's fixture is
6500 messages with attachments at the three specified depths.

| Contract case | Executable / required oracle |
|---|---|
| PAGEPATHS A-1 | pagepaths.spec: jump ~2500 pages back; cursor_reset; ≤1 snapshot/3 history, anchor offset, ≤300 shown. |
| A-2 | 600 arrivals over a 60s disconnected stream; reconnect; snapshot + ≤2 history +1 unread, latest and exact badges. |
| A-3 | No inbox; one unread summary; exact badges and first-unread target. |
| A-4 | 20 agents mark 3000 global messages Seen in 60s, 40 shown; no hidden-message reads, ≤40 single reads or one bounded refresh. |
| A-5 | >40 distinct shown among 5000 replay hints; one refresh, no single-message storm. |
| A-6 | 30 agents, three member events each over60s; member reads only. Presence offline→online, idle↔busy and running↔stopped; one human automatic Away (f16def0); mail pause is excluded. |
| A-7 | Traverse2000 attachments;95 plain and5 file announcements, one per200ms; refresh only for files, ≥5s spacing, one first page/totals, ≤300 retained. |
| A-8 | Answered newest first and before cursor;200 plain arrivals cause0 reads,3 question events cause3 first-page reads, ≤300 retained. |
| A-9 | 1500 arrivals/200ms +1500 member events; forcedGC at300/1500; DOM≤1.2×,heap≤1.5×,≤300rows,clickp95≤100ms last500,≤6000 requests. |
| A-10 | At later reviewed batch: existing full default browser cases MB1–10/10.3–10.6/CO21–22/R34–40, unchanged results; asset rebuild equality is developer gate. Not re-run for fail-first authoring. |
| A-11 | Owner afternoon exploration, install smoke, not gate; not automated or claimed by Tess. |
| JUMPTO A-1 | jumpto.spec three separate depths ×desktop/390px phone; focus/reveal≤2s, exactly target +two20-row pages, both pages start together, ≤40rows. |
| A-2 | From oldest target, three newer pages have ordered contiguous IDs, no duplicates; latest jump and arrival shown. |
| A-3 | Unread2000back centred/focused≤2s; hold Seen admission at the network seam to observe badge unchanged until Seen. |
| A-4 | Target404 and older-page500: visible error and unchanged window. |
| A-4b | unread-navigation.spec `JUMPTO A-4b:` ×desktop/phone: from global, fail ops around older read with 500; global rows unchanged, error/Retry on global; Retry re-reads target and both pages, ops target centred/focused. |
| A-4c | jumpto-cross-channel.spec ×four origins×desktop/phone: fault older-page read, failure and Retry at source, unchanged current rows/channel and retained Search/Settings; Retry opens destination, focused/centred, overlays close. |
| A-5 | Already-shown target revealed with no room GET. |
| A-6 | Reviewed batch: existing attachments/search/for-you/unread-navigation and pagescale A3–5 +shipping asset equality. Existing MB8 wording follows B1. |
| A-7 | Owner old-attachment Show message, install smoke, not gate. |

Timed arrival method: arrival-frame-observer records durable-event receipt to
visible animation frame in page. JUMPTO activation-to-focused-reveal uses an
in-page click listener and RAF; no Playwright absent-row query/ARIA diagnostics
occur during either timed span. The gap case waits in-page for its latest row.
A9 click latency is pointerdown through two RAFs, observed in page.
Other waits that use toBeVisible on initially absent targets are untimed setup
(connection/history, attachment/Questions controls, unread entry) and the
refusal text in A4. Existing timed absent-target waits: connection-retry.spec.ts:50–52, uifix-cases.spec.ts:55–57, w6-connection.real.spec.ts:111–113/129–130/172/192–194/217–219/273–282/307/335, w3.real.spec.ts:40–44; related timed text wait profile-settings.spec.ts:69–71. Their source audit is catalogued
in logs/PAGESCALE/tess/accept-de2af7d1/timed-polling-audit.md; they are not
reclassified as defects without evidence or changed in this card.

Run: TEAMUP_MOCK_PORT=<owned> PAGEPATHS_OUT=<absolute.jsonl> npx playwright
test -c playwright.pagepaths.config.ts --workers=1 --retries=0. The dedicated
config includes PAGEPATHS desktop and JUMPTO desktop+phone. The five-minute
PAGEPATHS volume cases are excluded from the default broad suite; JUMPTO
journeys are included there. All raw requests append as they occur to
<PAGEPATHS_OUT>.requests.jsonl; failures also attach the current trace.

A-12: 60 arrivals/100ms with oldest-only file outside latest page: open Attachments refreshes exactly once and shows file; second plain burst with files closed/Answered open reads neither list.

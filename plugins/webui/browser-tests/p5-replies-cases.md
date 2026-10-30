# P5-2 browser cases

Changelog:
- 2026-10-30 — match injected responses by pathname, assert interception, and drive the paused live-state coalescer; Uma's candidate traces identified both fixture defects.
- 2026-10-30 — initial tester cases for Dave's frozen P5 assignment.

Sources: product base `080626f1644bfd94a4688ab1e4c69ae5a7105517`, dev-notes
`85af829`, `implementation/2026-10-27-p5-replies-contract-claude.md`,
`implementation/interfaces/p5.yaml`, and `implementation/system/documents.yaml`.
The actor is the paired person (`human_self`); the hidden Teamup sender is
absent from the member list. Its private-mail cohort contains only that person.

| Case | Oracle | Contract |
|---|---|---|
| Own Teamup mail | Open the person's Teamup channel, read their mail, and retain usable layout at desktop and 390px. | C-14, R-29 |
| Sender label | Mail says Teamup although the system member is hidden. | C-14, R-16, R-29 |
| Reply disabled | Reply and Reply all are disabled, including the phone action sheet. | C-14, R-18, R-29 |
| Seen ordinary mail | Presentation of an incoming message posts its ID to inbox:seen; no retired route is called. | C-14, R-28 |
| Seen private mail | Presentation in the person's Teamup channel posts its ID to inbox:seen; no retired route is called. | C-14, R-28, R-29 |
| Refused stale draft | A 409 teamup_mail send response displays the exact refusal within one second and keeps the draft. | C-14, R-18, R-29; p5.yaml errors.reply_to_teamup |
| No deadline action | A past reply_by and null reply_state do not show Overdue. | C-3, R-11, R-40 |
| Reminded | reminded shows Overdue even with a future reply_by. | C-3, R-11, R-40 |
| Notified | notified shows Overdue even with a future reply_by. | C-3, R-11, R-40 |
| Replied | replied shows Replied without Overdue, even with a past reply_by. | C-3, R-11, R-40 |
| Browser clock | Crossing reply_by locally leaves a null reply_state free of Overdue. | C-3, R-40 |
| Live receipts | message.read_state.updated refetches the message; reminded/notified show Overdue, replied clears it. | C-3, R-11, R-40; p5.yaml events |
| Route boundary | The browser allowlist admits inbox:seen and excludes inbox:acknowledge, notices, inbox/summary and room-actions. | C-1, R-22, R-23, R-34, R-36 |

The 13 cases run on desktop and phone (26 executions), one worker, no retries.
The fixtures use exactly the new nullable ReadState fields (`member_id`,
`seen_at`, `reply_state`, `replied_at`) and InboxPage counts (`unseen_total`,
`unseen_urgent`), without legacy acknowledgment/notice fields. Every browser
case checks its paired-cookie-scoped history response before its UI oracle;
fixture IDs are mock-local, not real-server admission inputs. Deadlines and
the browser clock are fixed to 2026-10-30 UTC. The Seen response and send
refusal are explicit test doubles for the new interface. Interceptors are
matched independently of the tab/load query; each Seen/refusal case also
asserts its intended response was injected. The live-state case advances
the existing 50 ms read-state coalescer after each SSE hint; the separate
clock-crossing oracle remains unchanged. Retired routes are
checked in the product allowlist and in browser request observations; actual
HTTP 404 coverage is Theo's real-server C-1 responsibility.

Fail-first execution uses committed base assets without rebuilding them.
This suite proves presentation failures on the base, not backend deadline
actions, receipt persistence, private-mail authorization, real-server browser
acceptance, exploratory acceptance, migration, native apps, installation or
live-room behavior. Those remain required in their assigned stages.

Evidence: `teamup-work/logs/P5/Tess/`. Uma receives this tester commit first
and unchanged. New runtime findings return to the tester; developers do not
edit these cases.

Cleanup: execution scratch and dependency link are removed before handoff;
the branch/worktree remain for Uma's composition and tester fixes until landing,
and gate logs/traces remain until installation and live smoke pass.

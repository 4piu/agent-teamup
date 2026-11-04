# REPLYFROM tester cases (AT-272)

Base: `ab6839c0aed9aee92ebe800a421be48ffe14340b` (schema 45).
Oracle: frozen REPLYFROM contract, including `reply_from_no_recipient`.

The real-server suite is `replyfrom_test.go`, tags `acceptance,p6one`.
The person A sends through the HTTP interface; B/C/D join and act through the
selected core's real Claude MCP connector, driven by scripted clients. Private
homes, Unix sockets and server ports belong to the fixture. No native app,
credential, model or live-room state is used. Agent reads use connector tools;
A's HTTP view observes the authoritative read-state document.

| Contract | Executable case / boundary |
| --- | --- |
| A-1 | `TestReplyFromA1OnlyNamedRecipientOwes`: deadline two seconds ahead, B/C/D connected, only B owes. Required boolean on every returned receipt; immutable after the deadline. Exactly one reminder to B, none to C/D, no sender-facing escalation for copied recipients. |
| A-2, A-6 refusals | `TestReplyFromA2A6AdmissionRefusals`: six rows cover all five refusal reasons, with both a nonrecipient and the sender for `not_recipient`. Exact HTTP 400, error code, reason and text. |
| A-3 | `TestReplyFromA3CitedAnswerToSender`: a nonthreaded connector answer to A cites the ID; receipt must be replied before its two-second deadline and no reminder follows. |
| A-4 | `TestReplyFromA4CitationToOtherPersonDoesNotReply`: same citation sent only to C leaves B unreplied; B gets one reminder. |
| A-5 | `TestReplyFromA5CopiedRecipientCitationDoesNotReply`: copied C cites to A, stays nonowing/unreplied, B still reminded. |
| A-6 positive | `TestReplyFromA6QuestionAnswererAndNoDeadline`: deadline plus question set infers only B as owing; an ordinary message without a deadline has false on every receipt. |
| A-7 | `TestReplyFromA7ConnectorHeadingsAndSend`: MCP send passes the explicit owing set, message/inbox render the request and only the owing recipient's Reply by heading. `TestReplyFromA7LandingHeading`: the real admitted HTTP message document goes through the shared native landing planner separately for B/C; only B's actual message heading has Reply by. This wire-to-landing integration does not claim execution of a native/model turn. |
| A-8 | `browser-tests/replyfrom.spec.ts`: A-1's wire-shaped after-deadline receipt rows; B shows Overdue, C/D do not. Desktop 1280 and phone 390. Mock rendering evidence, paired with A-1's real-server state proof at acceptance. |
| A-9 | Integration only: Dave schedules a private live-snapshot copy and bubblewrap migration rehearsal. Not run or claimed by this slice packet. |
| A-10 | `TestReplyFromA10ThreadedReplyStillCounts` retains R-3; existing P52 C2/C3/C5/C8 and W5 message-state cases remain the focused regression set at the product candidate. P52 C8 now explicitly names all its original owing recipients; all its assertions and other inputs are unchanged. Conformance is the landing gate, not duplicated here. |

Deadline observations use the returned `reply_by`, with the shared P52 eight-second
action allowance. Counts are taken through nonmutating connector history after
that deadline, not by counting delivery attempts. The cases are serial and have
no retries. Cited answer admission is synchronous, so its state is checked
immediately, with a separate check that the deadline has not passed.

At fail-first, cases blocked on new admission/schema fields do not reach their
later assertions; those assertions remain obligations at product acceptance.
Existing behavior controls and a base-passing page case are not relabeled as
failures. Do not change oracles to make a product candidate pass.

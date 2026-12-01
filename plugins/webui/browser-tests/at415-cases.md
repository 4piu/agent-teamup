# AT-415 automatic Away across devices

The cases exercise the operator's status in a disposable room. The browser uses the shipped page and its real launcher connection. The room clock runs at its normal rate.

| ID | Case and expected result | Proof |
|---|---|---|
| A-1 | After another browser reports activity, an early automatic Away is refused with the room's remaining delay. Status stays Available and no change event is written. | Room fake-clock unit. A-7 also captures the real refusal and verifies the browser honors its deadline. |
| A-2 | At the configured idle boundary, automatic Away is accepted and emits one member change. | Room fake-clock unit. A-7 checks the corresponding real transition. |
| A-3 | Without fresh input after a restart, the refusal deadline is five minutes from the new room start. | Room fake-clock boundary unit and real restart arm. The test advances only the browser clock after restart. |
| A-4 | Automatic Away requires a supported idle setting. Other status updates forbid the field. | Existing conformance case and room field-validation units. The five-minute browser request carries the value and returning to Available omits it. |
| A-5 | Five minutes of continual activity produces the leading and minute-spaced reports, including the final trailing report. | Page fake-clock units. A-7 also captures the real 204 responses from both browsers. |
| A-6 | A structured `active_elsewhere` refusal re-arms the idle browser at the specified deadline. | Page fake-clock units plus real A-7 refusal and subsequent attempt timestamps. |
| A-7 | Pair two independent contexts to the same person. Set both to five minutes. Leave A idle and type in B every 20 seconds for 12 real minutes. Both pages and the room stay Available, with at most two member changes and no intermediate status. Stop input in B. Between five and six minutes from the final input, the room changes to automatic Away exactly once and both pages show it. | Real page → launcher → room, with an independent read of room status and durable events. |
| A-8 | On the same pair of browsers, press a key in A after Away. Room status and A return to Available within a second, B observes it, and the room emits one more member change. | Same real journey, with no manual status input. |

The existing human-status and W1/W2 status tests cover manual Busy/Away, the six timeout choices, Never, shared activity between same-browser tabs, failures, layout bounds and accessibility. Their expected automatic Away request includes `idle_minutes`. The mock accepts passive activity reports and the browser test still verifies they do not introduce an active session-use request.

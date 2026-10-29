# P4d-own model-free fail-first cases

Changelog: 2026-10-29 — apply P4 acceptance fetch_interval_ms2000 to real-room fixture; preserve D-4 timing and same-ID assertions (a98fe450; first default30000 failure retained). Earlier: 2026-10-29 — reconcile native acceptance and managed exclusions to704e6d4f; add assigned legacy join/resume reconciliation and ReplayMode stand-in. Earlier: initial cases at product base7e9293fb; retired-epoch helper corrected before real-room assertions; all first failures preserved externally.

Inputs only: dev-notes704e6d4f, `implementation/system/connector.md` §4.2/§5 and `implementation/interfaces/p4d-own.yaml`. These tests add no production behavior. Build tag `p4down` excludes the new cases from ordinary root runs. The separately assigned legacy join/resume reconciliation remains in its existing root test.

Run once, no retry, from the repository root:

```sh
umask 022
go test -tags p4down -count=1 -timeout 15m -run '^TestP4dOwn' -v ./cmd/teamup-core ./opencodebootstrap
```

Use a normal user and a private short `/tmp`, HOME, XDG directories and IPC. Real-room cases explicitly set `fetch_interval_ms: 2000`, as prescribed by the P4 delivery contract’s Acceptance settings; each case supplies its normal delay. D-4 observes the35s uncertainty timeout plus the2s fetch retry interval within its unchanged34..38s bound. The runtime harness creates/installs/stops its own real room and selected project executable. The generated-plugin harness uses a scripted bridge and fake native Session/event API; no model or real OpenCode is called. No shared ports or live room. Fail-first runner and evidence: `teamup-work/logs/P4d-own/tester/`.

| ID | Go case suffix | Normative oracle |
|---|---|---|
| D-1 | C15IdleBatchAcceptedSeen | §4.2 hand-over; real idle room, two normal messages2s apart,5s delay±1s, one ordered FMT31 batch,queue; not Seen before accepted result; both Seen afterwards, never acknowledged; no extra handover |
| D-2 | BusyDelivery/normal | bridge_frames.land.delivery: real room says busy, normal mail handed to peer at once asqueue; accepted makes Seen |
| D-3 | BusyDelivery/urgent | same, urgent usessteer |
| D-4 | Uncertain35SecondsSameBatch | connector_outcomes.no_result_within_ms35000: silent peer, not Seen; same batchID,delivery and original message (stored batch is re-rendered, attempt increments) after35s (34..38s scheduling bound), accepted then Seen once |
| D-5 | RefusedDiagnosticsNewestTen | connector_outcomes.refused and §5:12 refusals, each exact `OpenCode didn't accept the mail: <reason>.`, not Seen; append-order RFC3339UTC lines, mode0600, same lines onstderr; status `Recent problems:` last10 newestfirst |
| N-1 | PluginNativeOutcome/resolve-no-event | native_call: exact root sessionID,id=`msg_`+26-char batch suffix,text byte-for-byte,queue,resume:false; resolution to matching inbox id+sessionID accepts without any enqueue event |
| N-2 | PluginNativeOutcome/steer | same native interface withsteer forwarded unchanged |
| N-3 | PluginNativeOutcome/event-first | enqueue event while native promise held cannot accept; matching resolved item then accepts |
| N-4 | PluginNativeOutcome/wrong-event-id | unrelated enqueue event does not gate matching resolved inbox item; accepted |
| N-5 | PluginNativeOutcome/wrong-return-id | resolved item has wrong id: no result through31s; native30s window observed in real wall clock |
| N-6 | PluginNativeOutcome/unresolved | one matching event,unresolved call: no result through31s |
| N-7 | PluginNativeOutcome/wrong-return-session | resolved item has wrong sessionID: no accepted result through31s |
| N-8 | PluginNativeOutcome/reject | rejection reason passed exactly in refused land_result, same batchID |
| N-9 | PluginNativeOutcome/reject512 |600 ASCII bytes rejected: reason exactly first512bytes |
| N-10 | PluginNativeOutcome/replay | accepted result lost at bridge; resend same batchID; nativeID unchanged, one native item, two accepted results |
| N-11 | RemovedWakeAndDrain | obsolete mailbox.wake never submits; status remains usable; own tools attach without any managed acquisition; managed wake/drain source is permitted behind managedMode (§4.2); no global-source absence assertion |

The reconciled legacy TestOpenCodeBridgeExplicitJoinAndResumeBlackBox retains explicit join,identity-only pin,read/acknowledge/send,startup resume and separate-session isolation; its obsolete summary-wake flow is withdrawn under §4.2 and replaced by these tagged delivery cases. The tester-owned p4a2 stand-in gains ReplayMode returning ReplayNewID mechanically; that future seam does not exist on the base and its tagged package cannot compile until implementation lands.

Native and connector halves are separate discriminating boundaries: real-room cases assert actual frame production, outcomes, Seen and diagnostic sinks; generated-plugin cases assert actual generated plugin calls/results against a fake native API. This fail-first packet is not a real-OpenCode integration verdict. Sixteen leaf cases total. On the base, D cases fail at the removed mailbox.wake before their later acceptance/timer/diagnostic checks, N-1..N-10 fail at missing native call, and N-11 fails because own route still submits obsolete wakes. Later assertions are defined but unreached on the failing base.

## Real OpenCode integration items, not executed

- I-1 Person-run OpenCode root session: D-1 plus N-1/N-3 against actual native inbox records/events; exact nativeID,resume:false,one item,Seen, no duplicate.
- I-2 User-owned `opencode serve`: same root-session flow through its real service; user owns lifecycle, no manager/acquisition gate or drain fence.
- I-3 Real busy normal/urgent: queue/steer handed over immediately, matching resolved native inbox item establishes acceptance (enqueue event is diagnostic only), no extra native item; room Seen only on accepted handover.
- I-4 Lost bridge result/native retry:35s same-batch resend against real native idempotency, exactly one item; reconnect own bridge/session remains usable.
- I-5 Real rejection: diagnostic reaches exact §5 file and stderr, native refusal text and recent10 ordering shown by status; no chat/conversation diagnostic injection.

Cleanup: the runner removes its own rooms/processes/namespace temp directories and scratch HOME; branches/worktrees and evidence stay until landing. Detailed receipt is in the external packet.

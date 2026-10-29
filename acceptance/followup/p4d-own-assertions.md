# P4d-own tester assertion reconciliation

Changelog: 2026-10-29 — reconcile f3b3b42 to704e6d4f and assigned legacy cases; no production edits.

Sources: `system/connector.md` §4.2/§5, `interfaces/p4d-own.yaml` at704e6d4f; ownership assignment msg_fdg5ckzt2zgn5fr3pncj1t7pjm. Git diff from7e9293fb is the exact assertion diff; the initial tester-only oracles remain in commit8d6219c2 and the first raw run remains in the evidence folder.

| Previous assertion | Current disposition and reason |
|---|---|
| Native resolution alone cannot accept; matching enqueue event required | Superseded by704e6d4f native_call.accepted_when. Matching resolved item accepts with no event; native id and sessionID must match. Event-before-resolution still cannot accept. |
| Matching event missing for31s is uncertain even with correct native result | Withdrawn. A correct result accepts without an event. Replaced with wrong returned id and wrong returned sessionID cases, both uncertain. |
| Duplicate enqueue events imply uncertain | Withdrawn: enqueue events are no longer the acceptance oracle. Real repeated nativeID may emit no event. Replay case requires same item/id and accepted result twice. |
| All generated plugin source lacks mailbox.wake,submitWake,drainingSessions | Withdrawn: managed code explicitly retains wake/drain behind managedMode. Own runtime still must ignore obsolete mailbox.wake, attach without a managed acquisition, and keep status usable. Developer retains managed drain coverage in developer-owned tests. |
| Uncertain replay prompt bytes identical | Corrected:704e6d4f re-renders stored batch under sameID with attempt+1. BatchID,delivery and original message retained; exact rendered bytes need not match. |
| Legacy TestOpenCodeBridgeExplicitJoinAndResumeBlackBox: normal wake equals unread summary and kindnormal | Withdrawn under §4.2. D-1 instead checks one ordered FMT31 mail.land batch,queue and accepted→Seen. No summary/privacy fallback. |
| Same legacy case: priority wake kindpriority | Withdrawn under §4.2. D-3 instead checks busy urgent mail.land deliverysteer. |
| Same legacy case: restart pending mail stays unread and next wake summarizes two unread | Withdrawn: own delivery uses stored batches and accepted/uncertain results, not wake coverage. D-4 checks same-batch replay after35s and native N-10 checks one item. |
| Legacy identity helper requires authority_epoch in bridge.membership pin | Corrected to P3 identity-only member_id. This was a fixture precondition failure, not product evidence. Only this case/new P4d fixture use the corrected reader; other legacy fixtures are unchanged. |

Retained legacy assertions: ready while unjoined; status asks to join; onboard unattached; no member until explicitjoin; joined_ready/push and membership event; exactly one join intent/revision; status identity excludes channel IDs; onboard identity shape; admitted incoming mail unread before accepted handover; inbox includes exact ID/body and does not acknowledge; explicit acknowledgment changes state; agent send admits with receipt and appears in history; startup reattach retains member and join state; another root cannot inherit enrollment; exactly one agent member. New protocol events are ignored by this identity/tool case, whose own delivery assertions live in tagged P4d cases.

Mechanical shared seam: `acceptance/followup/p4a2_connector_test.go` standIn gains `ReplayMode() localroom.ReplayMode { return localroom.ReplayNewID }`. No assertion changed. That type/constant is introduced by developer implementation; its p4a2seam-tagged package is intentionally not compiled on the earlier base where the type does not exist.

No developer-owned owner/steer/policy tests were edited. Real OpenCode integration is listed separately in the case list and was not run.

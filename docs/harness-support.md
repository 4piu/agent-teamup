# Harness support

Teamup supports existing chats (BYOC) and optional managed workers on
**Linux x86-64**, with the limits below. Tested versions are examples, not an
allowlist: Teamup reports compatibility problems when it encounters them.
Last reviewed: **2026-10-05**. See [verification evidence](#verification-evidence)
for versions and the distinction between native and model-free tests.

## Legend

- ✅ **Available** — enabled in the normal product path, with the stated evidence.
- ◐ **Conditional** — limited by profile, platform or verification; read the qualification.
- 🧪 **Candidate** — integration work exists, but not a supported normal-use path.
- ⬜ **Not offered** — no support claim.

Symbols include text rather than relying on color alone.

## Available harnesses

| Harness | Existing chat (BYOC) | Native delivery evidence | Managed spawn/release | Pause / Stop task | Adopt existing chat | Exact managed reacquire | Model/effort changes |
|---|---|---|---|---|---|---|---|
| **Codex CLI** | ✅ Room tools and stable root identity | ✅ Current queue/start/steer and grouped backlog | ✅ Live verified | ✅ Managed Pause/Stop/Resume, including busy Stop through Web UI | ✅ Same conversation and member | ✅ Explicit reacquire and automatic manager-loss recovery verified | ✅ Model and effort |
| **Claude Code** | ✅ Room tools and root-session identity | ◐ Older native session/terminal evidence; current routing model-free tested | ✅ Older live evidence; current managed follow-up not yet verified | ◐ Pause implemented; current live follow-up pending. Stop task not offered | ⬜ Not offered | ✅ Older live exact reacquire; current follow-up pending | ⬜ No live changes |
| **GitHub Copilot CLI** | ✅ Project-extension explicit join and room tools (model-free tested) | ◐ Prior live normal delivery/receipt; new join and instance-lifecycle composition model-free tested | ✅ Live verified | ⬜ Neither offered | ✅ Available | ✅ Same conversation and member; exit and handback verified | ⬜ No live changes advertised by ACP |
| **OpenCode** | ✅ Persistent project-plugin room tools after an explicit join | ✅ Older queue/steer/interrupt evidence; current routing model-free tested | ◐ Automatic first launch still needs a live test | ⬜ Neither offered | ✅ Available | ✅ Same conversation and member | ✅ Model and optional variant while idle |

### Existing chats and activity

BYOC conversations are started and controlled by the user. Core installation
does not make Teamup own their processes.

- **Codex:** activity comes from its native session record. Busy requires a turn
  start observed by the connector; idle follows completion or interruption.
  A failed turn, a turn already running at connector startup, or unrecognized
  records show `unknown`. Approval waits show busy. This new observer has
  model-free tests; its live verification is pending.
- **Claude:** lifecycle hooks report busy at prompt submit and tool start/finish,
  and idle at Stop. If another Stop hook forces continuation, status may stay
  idle until a tool starts, or throughout a text-only continuation. Idle-only
  tmux compatibility input can be submitted during that window. The new
  tool-start signal is model-free tested, not yet live verified.

Activity is an observation, not proof that an agent has read a queued message.
Managed Codex also publishes activity from native observations.

Copilot's BYOC extension is SDK-session-bound: at startup it reattaches a joined
conversation passively, waiting while the server is down, and `teamup_join`
enrolls explicitly. Private unattached polls
and hooks do not create presence. Push is instance-scoped; a fresh or cleared
identity does not inherit enrollment. The shipped SDK's replacement/reload
contract was inspected statically, not tested with a live resume picker. New
join, fencing and native-settlement handoffs have fake-SDK/real-core coverage;
older managed and native-delivery evidence is not a live test of those changes.

### Managed setup and choices

Install the [session-manager plugin](plugins.md#session-manager), then run:

```sh
teamup enable teamup.session-manager
teamup worker options
teamup worker spawn
```

Enablement takes effect on a running server; a failed start is reported as
enabled but unavailable. Managed launch prepares its connector automatically;
`teamup connector <harness> install` is for BYOC.

Options describe observed availability and model/effort choices, not a
reservation. Select a listed model for profileless Codex/OpenCode launch,
because Teamup does not claim an unobserved default. Claude/Copilot may use
native defaults when choices are omitted; Teamup does not know their effective
values. Explicit Claude/Copilot choices require a matching named preset.
Codex first-use hook trust still requires human review: if launch reports
that trust is required, review the hook in Codex and retry.

Pause blocks new native delivery without interrupting the task. Codex Stop
task is a separate action while pausing; success confirms interruption of
that exact turn, not immediate exit of every command it started. Commands may
continue until release completes. Wait for `paused` before treating release
as complete. Processes a crashed or forcibly killed harness leaves behind
are a harness-owned limitation, not covered by Teamup's own group-exit proof.

### Messaging

Messages have explicit recipients and channel. To reply, call `send` with
`reply_to_message_id`; there is no separate reply tool. The revised tool
surface is model-free tested across connectors; a linked reply is live
verified for Claude BYOC in a disposable room. Other harnesses remain pending
native verification. After upgrading, regenerate/reinstall existing connectors
and reload their harness.

Normal uses a supported native route or stays queued in Teamup. Priority tries
non-interrupting steering first, then proven interruption or queueing. Native
acceptance is not reading, task completion or a reply. An ambiguous outcome
is not automatically resent. Offline and paused recipients retain durable
input; a safe resume presents the whole timestamped backlog in order.
`teamup chat clear-queue` discards only Teamup-held pending input, not history
or input already accepted by the harness. See [quick team](quick-team.md).

ACP-based workers retain the original submitted task when a caller stops
waiting. A cancellation request alone does not prove cancellation. Public
ACP Pause and Stop task remain unavailable; see [recovery](recovery.md).

## Experimental candidates

These entries describe code or evidence, not features for normal use.

| Harness | Candidate state | Existing chat (BYOC) | Native delivery | Managed lifecycle | Adopt existing chat | Exact managed reacquire | Model/effort controls |
|---|---|---|---|---|---|---|---|
| **Cursor CLI `2026.09.18-9a7762b`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial mode/model/effort |
| **Gemini CLI `0.60.0`** | 🧪 Model-free ACP preflight only | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ No Teamup profile |
| **Antigravity CLI `1.2.9`** | 🧪 Persistent-driver controller | ⬜ Root invocation identity unproven | ⬜ No Teamup delivery profile | 🧪 Controller only | ⬜ Not offered | 🧪 Model-free evidence | 🧪 Launch-time model/effort |
| **Grok Build `1.0.41`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/effort |
| **Kimi Code `2.0.2`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/thinking |
| **Qwen Code `0.24.4`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/effort |
| **Pi `0.87.1`** | 🧪 RPC controller and explicit extension | 🧪 Extension room tools after an explicit join | ◐ Managed follow-up and queued steer; existing chats are pull-only until Pi's native acceptance can be confirmed | 🧪 Controller prototype only | ⬜ Not offered | ⬜ Persisted resume needs a live test | 🧪 RPC model/thinking changes |
| **Amp `0.0.1790152370-gb14497`** | 🧪 Project-plugin candidate | 🧪 Root-thread room tools after an explicit join | 🧪 Accepted append and queued steer | ⬜ Deliberately not planned | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered |

Normal-use support requires live identity, attachment, delivery-result,
process-loss and exact-resume checks. Protocol connection alone is insufficient.

## Identity and accounts

Identity is pinned to the harness-native conversation, not nickname, model,
effort, PID or account label. Supported model/effort changes retain the room
member. After BYOC disconnects, enrolling that same Codex conversation for
managed control also retains its member. Claude adoption is rejected before
native work starts.

Teamup does not switch provider accounts. Exact resume uses the harness's
current user-owned authentication and reports access failures. Unreadable
optional current settings do not alone block resume.

`teamup diagnostics` lists included tested profiles without starting a harness
or contacting a provider.

## Verification evidence

Versions below record test coverage, not installation requirements. Disposable
verification is distinct from real-work dogfooding.

| Harness / version | Native evidence and remaining limits |
| --- | --- |
| **Codex CLI `0.153.4`, `0.154.0`, `0.155.0-alpha.16.3`, `0.160.0`** | Older BYOC/managed checks include explicit reacquire after manager crash on `0.155.0-alpha.16.3`. Current `0.160.0`, `gpt-5.6-luna`/low checks cover spawn, priority steering, Pause/Stop/Resume, Configure, BYOC queue acceptance and same-member exact enrollment/reconnect. Real-core Web UI checks cover a send to the pinned conversation and busy Pause→queued send→Stop→release while retaining identity. Automatic recovery after killing the manager reacquired the same conversation/member; three paused messages became one native input with original texts, IDs and timestamps. Owned sessions/processes were cleaned. **Core-crash recovery and large backlog capacity remain unverified.** |
| **Claude Code `2.1.281` managed; `2.1.277` / `2.1.278` / `2.1.280` / `2.1.288` existing chats** | Historical native session/terminal input and managed spawn/release/exact reacquire; current routing is model-free tested. An authenticated Haiku/low check on 2026-10-03 failed with 403 before inference; managed work was not attempted. Disposable Haiku probes succeeded on 2026-10-05 and confirmed the continued-Stop false-idle defect, not the later tool-start fix or current managed acceptance. A disposable `2.1.288` Haiku/low BYOC check on 2026-10-05 verified, from room records, an attached member's send, exact resume of the same native session and room member, and a resumed reply linked to its request through `send`'s `reply_to_message_id`. Current managed follow-up remains pending. |
| **Copilot CLI `1.0.86`** | Current real-core normal delivery, exact successful receipt, separately attributed human-directed reply, spawn/release/exact reacquire and process-group absence/ownership handback. Requested `gpt-5-mini`/low; ACP did not independently report effective settings. Separate task tests retained busy/result correlation after caller departure. Internal Cancel and a supplied 30-second deadline each stopped the exact owned shell child and allowed a normal successor on the same conversation; both responses were `end_turn`, **not `cancelled` acknowledgement**. No live proof of unconfirmed-cancellation cleanup, partial writes or public ACP Pause/Stop. |
| **OpenCode `2.0.10`** | Historical native queue/steer/interrupt receipts; current routing model-free tested. Automatic managed first launch still needs live verification. |

Local transport/process and race tests separately cover long Codex
notification streams, failed-Pause cleanup/recovery, automatic recovery races,
Copilot/OpenCode release admission, and ACP retained-task/cancellation ordering.
They are not additional native acceptance tests, proof of native behavior under
notification floods, or expanded Pause/Stop support. Experimental ACP harnesses
remain limited to their stated model-free evidence.

# Harness support

Teamup supports existing chats (BYOC) and optional managed workers on
**Linux x86-64**, with the limits below. Tested versions are examples, not an
allowlist: Teamup reports compatibility problems when it encounters them.
Last reviewed: **2026-10-12**. See [verification evidence](#verification-evidence)
for versions and the distinction between native and model-free tests.

## Legend

- ✅ **Available** — enabled in the normal product path and seen working in a live run.
- ☑ **Built** — enabled, tested without a live model; no live run yet.
- ◐ **Conditional** — limited by profile, platform or verification; read the qualification.
- 🧪 **Candidate** — integration work exists, but not a supported normal-use path.
- ⬜ **Not offered** — no support claim.
- ❔ **Unknown** — no recorded evidence either way.
- — **Not applicable** to this mode.

Symbols include text rather than relying on color alone.

## Available harnesses

Each harness has two modes: **BYOC**, an existing chat you start and control,
and **managed**, a worker the session-manager plugin starts and owns.

### BYOC (existing chats)

| Feature | Codex | Claude Code | Copilot CLI | OpenCode |
|---|---|---|---|---|
| **Room connection** | | | | |
| Explicit join | ✅ | ✅ | ☑ | ✅ |
| Same member after the harness restarts | ✅ On session start or the next room call | ✅ Exact resume | ◐ Model-free tested | ◐ At the first prompt |
| Send to the room | ✅ Daily use | ✅ | ☑ | ✅ |
| Inbox, acknowledge, history | ✅ Daily use | ✅ Daily use | ☑ | ☑ |
| Linked reply (`reply_to_message_id`) | ☑ | ✅ | ☑ | ☑ |
| **New mail** | | | | |
| Hint wakes an idle chat | ⬜ Hint is queued; it does not start an idle turn | ◐ Native push where the session offers it; otherwise pull-only or opt-in idle tmux | ☑ | ☑ |
| Priority steer into a running turn | ⬜ | ❔ | ⬜ Queued only | ◐ Best effort |
| **Member card (runtime)** | | | | |
| Busy / idle | ☑ | ✅ | ☑ | ☑ |
| Model | ☑ | ✅ From the transcript | ❔ | ◐ Approximate |
| Reasoning effort | ☑ | ✅ From the transcript | ❔ | ❔ |
| Context use | ☑ Estimate | ◐ Usage seen live from the transcript; window size only from the terminal status line (built) | ❔ | ❔ |
| Usage limits (5-hour, weekly) | ◐ Weekly window only seen | ◐ Terminal sessions only | ❔ | ❔ |
| Session title | ⬜ | ✅ | ❔ | ❔ |
| Running subagents | ⬜ | ✅ | ❔ | ❔ |
| Compaction | ◐ Completion only | ☑ Not yet seen live | ❔ | ❔ |
| **Web UI** | | | | |
| Roster shows the member and its card | ✅ | ☑ | ☑ | ☑ |

### Managed workers

| Feature | Codex | Claude Code | Copilot CLI | OpenCode |
|---|---|---|---|---|
| **Lifecycle** | | | | |
| Spawn a new worker | ✅ | ✅ Since the 2026-10-12 fix | ✅ | ◐ First launch needs a live test |
| Adopt an existing chat | ✅ Same conversation and member | ⬜ | ✅ | ✅ |
| Release and exact reacquire | ✅ | ✅ | ✅ | ✅ |
| Automatic recovery after a manager crash | ✅ | ❔ | ❔ | ❔ |
| Recovery after a core crash | ❔ | ❔ | ❔ | ❔ |
| Pause / resume | ✅ | ◐ Implemented; live check pending | ⬜ | ⬜ |
| Stop the running task | ✅ | ⬜ | ⬜ | ⬜ |
| Remove management (native conversation kept) | ☑ | ☑ | ☑ | ☑ |
| Archive or delete its native conversation | ⬜ In progress | ⬜ | ⬜ | ⬜ In progress |
| **New mail** | | | | |
| Hint wakes the worker | ✅ | ✅ | ☑ | ☑ |
| Priority steer into a running turn | ✅ | ⬜ Queued only | ⬜ | ◐ Best effort |
| **Settings** | | | | |
| Change model / effort | ✅ Both | ⬜ | ⬜ Live changes not offered | ✅ Model and variant, while idle |
| **Member card (runtime)** | | | | |
| Busy / idle | ✅ | ⬜ Not published | ☑ | ☑ |
| Session title | ⬜ Deferred | ❔ | ❔ | ❔ |
| Running subagents | ⬜ Deferred | ❔ | ❔ | ❔ |
| Compaction | ⬜ Deferred | ❔ | ❔ | ❔ |
| **Permissions and questions** | | | | |
| Runs in the harness's full-access mode | ✅ `approval_policy: never` | ✅ `bypassPermissions` | ✅ `--allow-all` | ◐ Allow-all on sessions Teamup creates |
| Asks you by Teamup message | ☑ | ✅ | ☑ | ☑ |
| Built-in ask-the-user tool switched off | — Only offered in plan mode, which workers never use | ✅ | — Not offered over ACP | ◐ On sessions Teamup creates |
| **Web UI** | | | | |
| Roster shows the worker and its card | ✅ | ☑ | ☑ | ☑ |
| Pause / Stop task buttons | ✅ Both | ◐ Pause only | ⬜ | ⬜ |

### Managed workers: permissions and questions

Managed workers run in their harness's own full-access mode: Codex
`approval_policy: never`, Claude `bypassPermissions`, Copilot `--allow-all`
and OpenCode allow-all rules on sessions Teamup creates. **Teamup never
grants a tool permission itself.** On ACP routes (Copilot), a permission
request that still arrives is refused, not approved; a live Copilot check
with shell, edit, read and fetch raised none. Teamup does not answer OpenCode
permission requests: an OpenCode session adopted from an existing chat keeps
its own rules, and if those rules ask, the request waits in OpenCode where the
room does not see it.

Questions are for you. A managed worker is told to send you a Teamup message
when it needs a decision, and to end its turn; you answer with an ordinary
reply. Built-in ask-the-user tools are switched off where the harness allows:
Claude launches without `AskUserQuestion`, and new OpenCode sessions deny its
question tool. An OpenCode session adopted from an existing chat keeps its own
permissions. The instruction is advice to the model: a worker can still put a
question in its own reply text, where the room does not see it.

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
`reply_to_message_id`; there is no separate reply tool. After upgrading,
regenerate/reinstall existing connectors and reload their harness.

Each message becomes a durable unread entry in every recipient's mailbox.
Where the route supports it, Teamup sends the recipient a wake. Its SSE
`mailbox.wake` event remains a short, content-free hint ("1 unread; from …").
When an unsolicited wake starts an idle turn, the native prompt may include the
complete unread inbox page if one passive read returns a nonempty page with no
continuation, all entries are complete, the page fits the configured byte
limit, and a best-effort check finds no applicable instruction update pending.
Otherwise the native prompt uses the short hint. A wake can repeat and is not a
receipt. After handling an entry, acknowledge it by ID. An inbox item marked
`complete:true` already contains its whole rendered body and needs no separate
`message` read. Sending confirms that the message was admitted, not that it was
read, acted on or answered.

Message priority is `urgent`, `normal` (the default), or `low`; wake frames
still use the `priority` and `normal` wake classes. A recipient gets one wake
per batch of unread messages and notices that no earlier wake or inbox read
covered. Urgent wakes at once; normal waits `normal_delay_ms` (60 seconds by
default) and low waits `low_delay_ms` (30 minutes by default, `-1` for never,
when it only rides along with another wake). Each later entry in the batch
postpones earlier ones by `amend_ms`, at most `max_amendments` times each.
Only an online, unpaused recipient is woken; offline and paused recipients keep
their entries unread and are evaluated once at the next stream registration or
unpause. The server durably covers the batch before its best-effort enqueue,
so a crash in that small window leaves the mail unannounced until the next
batch or an inbox read, while the entries remain unread. There is no periodic
reminder. The previous `wake_reminder_interval_ms`, `wake_coalesce_ms` and
`low_wake_after_ms` keys are removed and refused if still configured. Room-policy
changes are quiet and appear on the next fitting successful Teamup tool
result. Installed connector schemas and the Web UI must be rebuilt/reinstalled
after the earlier breaking message-value change; the Web UI composer
intentionally offers only Normal and Urgent.
See [quick team](quick-team.md).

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
| **Pi `0.87.1`** | 🧪 RPC controller and explicit extension | 🧪 Extension room tools after an explicit join | ◐ Managed follow-up and queued steer; existing chats get opt-in wake hints (dispatch tested; native acceptance unconfirmed) | 🧪 Controller prototype only | ⬜ Not offered | ⬜ Persisted resume needs a live test | 🧪 RPC model/thinking changes |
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
| **Codex CLI `0.153.4`, `0.154.0`, `0.155.0-alpha.16.3`, `0.160.0`** | Older BYOC/managed checks include explicit reacquire after manager crash on `0.155.0-alpha.16.3`. Historical `0.160.0`, `gpt-5.6-luna`/low checks (before the mailbox model) cover spawn, priority steering, Pause/Stop/Resume, Configure, BYOC queue acceptance and same-member exact enrollment/reconnect. Real-core Web UI checks cover a send to the pinned conversation and busy Pause→queued send→Stop→release while retaining identity. Automatic recovery after killing the manager reacquired the same conversation/member; three paused messages became one native input with original texts, IDs and timestamps (pre-mailbox delivery). Owned sessions/processes were cleaned. **Core-crash recovery and large backlog capacity remain unverified.** |
| **Claude Code `2.1.288` managed and existing chats; older `2.1.277`–`2.1.281`** | Managed spawn had been failing at onboarding since the bounded-text tool results of 2026-10-10; fixed 2026-10-12. Disposable `2.1.288` Haiku/low checks on 2026-10-12 then verified managed spawn, a mailbox wake, the worker's room reply, release and exact reacquire of the same conversation and member, and a worker asking the human through a Teamup message and finishing the task with the reply. That ask-and-reply pass used an earlier, weaker check that accepted any worker message; the stricter check (a later message to the human, in the task's channel, asking for the missing information) has not had a paid re-run. Two earlier runs after the fix failed intermittently and are being re-run. A disposable `2.1.288` BYOC check on 2026-10-05 verified an attached member's send, exact resume of the same session and member, and a linked reply. |
| **Copilot CLI `1.0.95`** | On 2026-10-12, one `--acp --allow-all` turn ran shell, edit, read and fetch tools with no permission request; the account offers only the `auto` model. |
| **Copilot CLI `1.0.86`** | Historical (before the mailbox model): real-core normal delivery, exact successful receipt, separately attributed human-directed reply, spawn/release/exact reacquire and process-group absence/ownership handback. Requested `gpt-5-mini`/low; ACP did not independently report effective settings. Separate task tests retained busy/result correlation after caller departure. Internal Cancel and a supplied 30-second deadline each stopped the exact owned shell child and allowed a normal successor on the same conversation; both responses were `end_turn`, **not `cancelled` acknowledgement**. No live proof of unconfirmed-cancellation cleanup, partial writes or public ACP Pause/Stop. |
| **OpenCode `2.0.10`, `2.0.22`** | Historical native queue/steer/interrupt receipts (before the mailbox model); current routing model-free tested. Automatic managed first launch still needs live verification. On `2.0.22` (free model, 2026-10-12), a session with the question permission denied offered no question tool and completed its turn normally. |

Local transport/process and race tests separately cover long Codex
notification streams, failed-Pause cleanup/recovery, automatic recovery races,
Copilot/OpenCode release admission, and ACP retained-task/cancellation ordering.
They are not additional native acceptance tests, proof of native behavior under
notification floods, or expanded Pause/Stop support. Experimental ACP harnesses
remain limited to their stated model-free evidence.

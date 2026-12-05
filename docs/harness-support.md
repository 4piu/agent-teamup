# Harness support

Teamup supports existing chats (BYOC) and optional managed workers on
**Linux x86-64**, with the limits below. Tested versions are examples, not an
allowlist: Teamup reports compatibility problems when it encounters them.
Last reviewed: **2026-12-05**. See [verification evidence](#verification-evidence)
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

| Feature | Codex | Claude Code | Copilot CLI | OpenCode | Antigravity |
|---|---|---|---|---|---|
| **Room connection** | | | | | |
| Explicit join | ✅ | ✅ | ☑ | ✅ | ✅ [Own-session check](#agy-own) |
| Same member after the app restarts | ✅ On the first turn or next room call | ✅ Exact resume | ◐ Model-free tested | ◐ At the first prompt or room call | ✅ On a room call for the same conversation ([own-session check](#agy-own)) |
| Send to the room | ✅ Daily use | ✅ | ☑ | ✅ | ☑ [Room tools](#agy-tools) |
| Inbox, Seen, history | ✅ Daily use | ✅ Daily use | ☑ | ☑ | ☑ [Room tools](#agy-tools) |
| Linked reply (`reply_to_message_id`) | ☑ | ✅ | ☑ | ☑ | ☑ [Room tools](#agy-tools) |
| **New mail** | | | | | |
| Starts an idle turn on new mail | ⬜ Native queue waits for the next turn | ◐ Native push where the session offers it; otherwise pull-only or opt-in idle tmux | ☑ | ◐ While the session's bridge is active | ◐ In tmux; with hooks only, idle mail waits for your next prompt ([own-session check](#agy-own)) |
| Priority steer into a running turn | ⬜ Queued only | ❔ | ⬜ Queued only | ◐ Best effort | ✅ Urgent at the next invocation on the hooks route ([own-session check](#agy-own)) |
| **Member card (runtime)** | | | | | |
| Busy / idle | ☑ | ✅ | ☑ | ☑ | ☑ From hooks ([activity tests](#agy-tools)) |
| Model | ☑ | ✅ From the transcript | ❔ | ◐ Approximate | ❔ |
| Reasoning effort | ☑ | ✅ From the transcript | ❔ | ❔ | ❔ |
| Context use | ☑ Estimate | ◐ Usage from the transcript; window size from the terminal status line | ❔ | ❔ | ❔ |
| Usage limits | ◐ Weekly window observed | ◐ Terminal sessions only | ❔ | ❔ | ❔ |
| Session title | ⬜ | ✅ | ❔ | ❔ | ❔ |
| Running subagents | ⬜ | ✅ | ❔ | ❔ | ❔ |
| Compaction | ◐ Completion only | ☑ | ❔ | ❔ | ❔ |
| **Web UI** | | | | | |
| Roster shows the member and its card | ✅ | ☑ | ☑ | ☑ | ❔ |

### Managed workers

| Feature | Codex | Claude Code | Copilot CLI | OpenCode | Antigravity |
|---|---|---|---|---|---|
| **Lifecycle** | | | | | |
| Create a worker | ✅ | ✅ | ✅ | ☑ | ✅ [Native lifecycle](#agy-managed) |
| Add an existing conversation | ✅ Same conversation and member | ⬜ | ✅ | ✅ | ✅ [Native lifecycle](#agy-managed) |
| Stop and start the same conversation | ✅ | ✅ | ✅ | ✅ | ✅ [Native lifecycle](#agy-managed) |
| Automatic recovery after an unplanned manager crash | ✅ | ❔ | ❔ | ❔ | ❔ |
| Automatic recovery after a core crash | ❔ | ❔ | ❔ | ❔ | ❔ |
| Pause or resume room delivery | ☑ | ☑ | ☑ | ☑ | ☑ [Room controls](#agy-room) |
| Stop a running task | ✅ | ☑ | ☑ | ☑ | ✅ [Native lifecycle](#agy-managed) |
| Clear to a new conversation | ☑ | ☑ | ☑ | ☑ | ☑ [Room controls](#agy-room) |
| Remove the worker and keep its conversation | ☑ | ☑ | ☑ | ☑ | ☑ [Room controls](#agy-room) |
| Archive or delete its native conversation on removal | ☑ Archive or delete | ✅ Delete | ✅ Delete | ☑ Delete | ✅ Delete ([native lifecycle](#agy-managed)) |
| **New mail** | | | | | |
| New mail starts a turn | ✅ | ✅ | ☑ | ☑ | ✅ [Native lifecycle](#agy-managed) |
| Priority steer into a running turn | ✅ | ⬜ Queued only | ⬜ Queued only | ◐ Best effort | ⬜ Queued only |
| **Settings** | | | | | |
| Change model / effort | ✅ Both | ☑ Model and supported effort levels | ⬜ | ✅ Model and supported variants | ✅ Model only ([native lifecycle](#agy-managed)) |
| Compact from Teamup | ☑ | ⬜ | ⬜ | ☑ | ⬜ |
| **Member card (runtime)** | | | | | |
| Busy / idle | ✅ | ☑ | ☑ | ☑ | ✅ [Native lifecycle](#agy-managed) |
| Context use | ☑ | ☑ | ☑ | ☑ | ☑ [Adapter tests](#agy-runtime) |
| Usage limits | ☑ | ☑ | ☑ Premium requests when metered | ☑ OpenCode Go when metered | ✅ Reported model usage windows ([daily use](#agy-usage)) |
| Session title | ❔ | ❔ | ❔ | ❔ | ❔ |
| Running subagents | ❔ | ❔ | ❔ | ❔ | ❔ |
| Compaction status | ❔ | ❔ | ❔ | ❔ | ❔ |
| **Permissions and questions** | | | | | |
| Runs with your app permissions | ✅ `approval_policy: never` | ✅ `bypassPermissions` | ✅ `--allow-all` | ◐ Allow-all on sessions Teamup creates | ☑ Auto mode with one-time MCP approvals ([adapter tests](#agy-runtime)) |
| Asks you by Teamup message | ☑ | ✅ | ☑ | ☑ | ❔ |
| Built-in ask-the-user tool switched off | — Offered only in plan mode | ✅ | — Not offered over ACP | ◐ On sessions Teamup creates | ❔ |
| **Web UI** | | | | | |
| Roster shows the worker and its card | ✅ | ☑ | ☑ | ☑ | ✅ [Daily use](#agy-usage) |
| Pause room delivery / Stop task menus | ☑ Both | ☑ Both | ☑ Both | ☑ Both | ☑ Both ([room controls](#agy-room)) |
| Open conversation history | ☑ | ☑ | ☑ | ☑ | ☑ [Transcript test](#agy-history) |

### Managed workers: permissions and questions

Managed workers run in their harness's own full-access mode: Codex
`approval_policy: never`, Claude `bypassPermissions`, Copilot `--allow-all`
and OpenCode allow-all rules on sessions Teamup creates. Antigravity runs in
auto mode. For an Antigravity permission request, Teamup picks an offered
one-time approval, or cancels if none is offered. A Copilot ACP permission
request that still arrives is refused; a live Copilot check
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
  tool-start signal is covered by model-free tests.

- **Antigravity:** hooks report conversation activity. Pressing Escape can
  leave the last observed state in place until the next hook. Inside tmux,
  Teamup submits mail to the pane. Outside tmux, hooks can inject urgent mail
  at the next invocation and hand over any mail at the end of a turn. Idle
  mail waits for you to send another prompt on that route.

Activity reports what the app has observed. Seen receipts track presentation.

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
teamup plugin enable teamup.session-manager
teamup agent hosts
teamup help agent create
```

Enablement takes effect on a running server; a failed start is reported as
enabled but unavailable. Managed launch prepares its connector automatically;
`teamup connector <harness> install` is for BYOC.

Options describe observed availability and model/effort choices, not a
reservation. Select a listed model for profileless Codex/OpenCode launch,
or choose from the app's reported options. Antigravity offers models with no
separate effort choice. Copilot does not support switching models from Teamup
while running.
Codex first-use hook trust still requires human review: if launch reports
that trust is required, review the hook in Codex and retry.

**Pause room delivery** keeps new mail in the room and leaves the current task
and app running. **Stop task** interrupts the current turn and keeps the app
running. **Stop** closes the managed app while keeping the conversation for a
later **Start**. Commands left behind by an abruptly killed app may outlive it.

### Messaging

Messages have explicit recipients and channel. To reply, call `send` with
`reply_to_message_id`; there is no separate reply tool. After upgrading,
regenerate/reinstall existing connectors and reload their harness.

Each addressed message gets a durable receipt. The unseen inbox lists messages
whose receipt has no Seen time. A tool marks whole presented messages Seen;
fetches and excerpts leave them unseen. `complete:true` means the item already
contains its whole rendered body and needs no separate message read. Sending
confirms admission; Seen confirms presentation; a reply records Replied.

Connectors keep their delivery checkpoints separately. They land mail by
priority and batch limits, and retry uncertain native handovers without
inventing room receipts. Native submission alone does not prove reading or a
reply. See [message delivery](message-delivery.md) for the current delivery and
recovery rules. The deadline action sends one private message to an agent that can act, or
an explanation to the sender. Separate idle reminders and sender notices may
arrive earlier for managed workers that owe a reply. People receive no
deadline reminders. The Teamup system member is hidden from
normal member lists, and private mail is visible only to its recipient.

ACP-based workers retain the original submitted task when a caller stops
waiting. A cancellation request alone does not prove cancellation. Check the worker's native conversation if a result is uncertain. See
[recovery](recovery.md).

## Experimental candidates

These entries describe code or evidence, not features for normal use.

| Harness | Candidate state | Existing chat (BYOC) | Native delivery | Managed lifecycle | Adopt existing chat | Exact managed reacquire | Model/effort controls |
|---|---|---|---|---|---|---|---|
| **Cursor CLI `2026.09.18-9a7762b`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial mode/model/effort |
| **Gemini CLI `0.60.0`** | 🧪 Model-free ACP preflight only | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ No Teamup profile |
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

`teamup check` lists included tested profiles without starting a harness
or contacting a provider.

## Verification evidence

Versions below record test coverage, not installation requirements. Disposable
verification is distinct from real-work dogfooding.

| Harness / version | Native evidence and remaining limits |
| --- | --- |
| **Codex CLI `0.153.4`, `0.154.0`, `0.155.0-alpha.16.3`, `0.160.0`** | Older BYOC/managed checks include explicit reacquire after manager crash on `0.155.0-alpha.16.3`. Historical `0.160.0`, `gpt-5.6-luna`/low checks (before the mailbox model) cover spawn, priority steering, Pause/Stop/Resume, Configure, BYOC queue acceptance and same-member exact enrollment/reconnect. Real-core Web UI checks cover a send to the pinned conversation and busy Pause→queued send→Stop→release while retaining identity. Automatic recovery after killing the manager reacquired the same conversation/member; three paused messages became one native input with original texts, IDs and timestamps (pre-mailbox delivery). Owned sessions/processes were cleaned. **Core-crash recovery and large backlog capacity remain unverified.** |
| **Claude Code `2.1.288` managed and existing chats; older `2.1.277`–`2.1.281`** | Managed spawn had been failing at onboarding since the bounded-text tool results of 2026-10-10; fixed 2026-10-12. Disposable `2.1.288` Haiku/low checks on 2026-10-12 then verified managed spawn, a mailbox wake, the worker's room reply, release and exact reacquire of the same conversation and member, and a worker asking the human through a Teamup message and finishing the task with the reply. That ask-and-reply pass used an earlier, weaker check that accepted any worker message; the stricter check (a later message to the human, in the task's channel, asking for the missing information) has not had a paid re-run. A disposable `2.1.288` BYOC check on 2026-10-05 verified an attached member's send, exact resume of the same session and member, and a linked reply. |
| **Copilot CLI `1.0.95`** | On 2026-10-12, one `--acp --allow-all` turn ran shell, edit, read and fetch tools with no permission request; the account offers only the `auto` model. |
| **Copilot CLI `1.0.86`** | Historical (before the mailbox model): real-core normal delivery, exact successful receipt, separately attributed human-directed reply, spawn/release/exact reacquire and process-group absence/ownership handback. Requested `gpt-5-mini`/low; ACP did not independently report effective settings. Separate task tests retained busy/result correlation after caller departure. Internal Cancel and a supplied 30-second deadline each stopped the exact owned shell child and allowed a normal successor on the same conversation; both responses were `end_turn`, **not `cancelled` acknowledgement**. That run did not cover unconfirmed-cancellation cleanup or partial writes. |
| **OpenCode `2.0.10`, `2.0.22`** | Historical native queue/steer/interrupt receipts (before the mailbox model); current routing model-free tested. The supported managed adapter's current launch path also has model-free tests. On `2.0.22` (free model, 2026-10-12), a session with the question permission denied offered no question tool and completed its turn normally. |
| <a id="agy-own"></a> Antigravity CLI `1.5.20`, own session | Native acceptance on 2026-11-30 exercised explicit join, exact reconnect, urgent handover through hooks, and queued delivery in tmux. See the [own-session cases](../acceptance/at348/CASES.md). The model-free [port tests](../internal/connectors/antigravity/port_test.go) also cover the hooks-only idle limitation. |
| <a id="agy-tools"></a> Antigravity, room tools and activity | Model-free [connector tests](../internal/connectors/antigravity/connector_test.go) exercise the shared room-tool surface, conversation identity, join and hook delivery. [Activity tests](../internal/connectors/antigravity/port_test.go) cover the busy and idle reports. The shared [send and reply tests](../internal/connectors/connectorchat/tools_test.go), [inbox tests](../internal/connectors/connectorchat/mailbox_tools_test.go) and [history tests](../internal/connectors/connectorchat/history_render_test.go) check the room tools Antigravity uses. |
| <a id="agy-managed"></a> Antigravity CLI `1.5.19`, managed | Native acceptance on 2026-11-29 exercised Create, Add existing, mail delivery, Stop task with a native cancellation result, reacquiring the same conversation after restart, model switching, and native deletion. See the [native lifecycle cases](../acceptance/followup/antigravity_native_test.go). |
| <a id="agy-room"></a> Antigravity, managed room controls | Model-free [host tests](../plugins/session-manager/internal/worker/host_actor_test.go), the [managed connection test](../internal/connectors/antigravity/managed_serve_test.go) and the [member action rules](../plugins/webui/frontend/src/member-row-state.ts) cover the shared worker commands, room tools and UI capability gating. |
| <a id="agy-runtime"></a> Antigravity, managed adapter | Model-free [adapter tests](../plugins/session-manager/internal/antigravityadapter/adapter_test.go) verify context reporting, usage parsing, prompt activity, model selection and the ACP permission response. |
| <a id="agy-usage"></a> Antigravity CLI, managed daily use | Daily use in the Teamup project room on 2026-12-05 showed two online managed Antigravity members reporting models, context use, and both 5-hour and weekly usage windows. The [usage polling tests](../plugins/session-manager/internal/antigravityadapter/adapter_test.go) exercise the reporting path with recorded provider output. |
| <a id="agy-history"></a> Antigravity, saved conversation | The model-free [transcript test](../plugins/session-manager/internal/antigravityadapter/history_test.go) reads the saved conversation without starting the app. |

Local transport/process and race tests separately cover long Codex
notification streams, failed-Pause cleanup/recovery, automatic recovery races,
Copilot/OpenCode release admission, and ACP retained-task/cancellation ordering. The table distinguishes native
acceptance from those model-free checks.

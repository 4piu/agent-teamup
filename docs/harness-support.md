# Harness support

Choose an app for an existing chat or a managed worker. Read this before you rely on a delivery route, worker control, or feature on a different operating system.

## Read the support marks

| Mark | Meaning |
|---|---|
| ✅ | Available and seen working in a live run. |
| ☑ | Built and tested without a live model. |
| ◐ | Conditional. Read the limit in the cell. |
| ⬜ | Not offered. |
| ❔ | No recorded evidence either way. |
| — | Not applicable to this mode. |

Symbols include text rather than relying on color alone.

## Choose an app on Linux

The tables describe Linux x86-64. For macOS on Apple silicon and 64-bit Windows, see [Platforms](#platforms). Last reviewed for support evidence: **2026-12-07**. Compare versions in [Verification evidence](#verification-evidence) when troubleshooting.

### BYOC (existing chats)

Bring your own chat (BYOC) means a conversation you start and control in your app. Use [Connect your apps](connect-apps.md) to add it to the room.

| Feature | Codex | Claude Code | Copilot CLI | OpenCode | Antigravity |
|---|---|---|---|---|---|
| **Room connection** | | | | | |
| Explicit join | ✅ | ✅ | ☑ | ✅ | ✅ [Own-session check](#agy-own) |
| Same member after the app restarts | ✅ On the first turn or next room call | ✅ Exact resume | ◐ Model-free tested | ◐ At the first prompt or room call | ✅ On a room call for the same conversation ([own-session check](#agy-own)) |
| Send to the room | ✅ [Daily use](#codex-own-daily) | ✅ [Daily use](#claude-own-daily) | ☑ | ✅ | ☑ [Room tools](#agy-tools) |
| Inbox, Seen, history | ✅ [Daily use](#codex-own-daily) | ✅ [Daily use](#claude-own-daily) | ☑ | ☑ | ☑ [Room tools](#agy-tools) |
| Linked reply (`reply_to_message_id`) | ☑ | ✅ | ☑ | ☑ | ☑ [Room tools](#agy-tools) |
| **New mail** | | | | | |
| Starts an idle turn on new mail | ⬜ Native queue waits for the next turn | ◐ Native push where the session offers it; otherwise pull-only or opt-in idle tmux | ☑ | ◐ While the session's bridge is active | ◐ In tmux; with hooks only, idle mail waits for your next prompt ([own-session check](#agy-own)) |
| Priority steer into a running turn | ⬜ Queued only | ❔ | ⬜ Queued only | ◐ Best effort | ✅ Urgent at the next invocation on the hooks route ([own-session check](#agy-own)) |
| **Member card (runtime)** | | | | | |
| Busy / idle | ☑ | ✅ | ☑ | ☑ | ☑ From hooks ([activity tests](#agy-tools)) |
| Model | ☑ | ✅ From the transcript | ❔ | ◐ Approximate | ❔ |
| Reasoning effort | ☑ | ✅ From the transcript | ❔ | ❔ | ❔ |
| Context use | ☑ Estimate | ✅ Context from the terminal status line ([daily use](#claude-own-daily)); token counts from transcript elsewhere | ❔ | ❔ | ❔ |
| Usage limits | ◐ Weekly window observed | ✅ 5-hour and weekly windows in terminal sessions ([daily use](#claude-own-daily)) | ❔ | ❔ | ❔ |
| Session title | ⬜ | ✅ | ❔ | ❔ | ❔ |
| Running subagents | ⬜ | ✅ | ❔ | ❔ | ❔ |
| Compaction | ◐ Completion only | ☑ | ❔ | ❔ | ❔ |
| **Web UI** | | | | | |
| Roster shows the member and its card | ✅ | ✅ [Daily use](#claude-own-daily) | ☑ | ☑ | ❔ |

### Managed workers

Agent manager starts and owns these workers. See [Add a managed worker](plugins.md#session-manager) before using the controls below.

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
| Busy / idle | ✅ [Daily use](#codex-managed-daily) | ✅ [Daily use](#claude-managed-daily) | ☑ | ☑ | ✅ [Native lifecycle](#agy-managed) |
| Context use | ✅ [Daily use](#codex-managed-daily) | ✅ [Daily use](#claude-managed-daily) | ☑ | ✅ [Daily use](#opencode-managed-daily) | ✅ [Daily use](#agy-usage) |
| Usage limits | ✅ Weekly window ([daily use](#codex-managed-daily)) | ✅ 5-hour and weekly windows ([daily use](#claude-managed-daily)) | ☑ Premium requests when metered | ✅ 5-hour, weekly and monthly OpenCode Go windows ([daily use](#opencode-managed-daily)) | ✅ 5-hour and weekly model usage windows ([daily use](#agy-usage)) |
| Session title | ❔ | ❔ | ❔ | ❔ | ❔ |
| Running subagents | ❔ | ❔ | ❔ | ❔ | ❔ |
| Compaction status | ❔ | ❔ | ❔ | ❔ | ❔ |
| **Permissions and questions** | | | | | |
| Runs with your app permissions | ✅ `approval_policy: never` | ✅ `bypassPermissions` | ✅ `--allow-all` | ◐ Allow-all on sessions Teamup creates | ☑ Auto mode with one-time MCP approvals ([adapter tests](#agy-runtime)) |
| Asks you by Teamup message | ☑ | ✅ | ☑ | ☑ | ❔ |
| Built-in ask-the-user tool switched off | — Offered only in plan mode | ✅ | — Not offered over ACP | ◐ On sessions Teamup creates | ❔ |
| **Web UI** | | | | | |
| Roster shows the worker and its card | ✅ [Daily use](#codex-managed-daily) | ✅ [Daily use](#claude-managed-daily) | ☑ | ✅ [Daily use](#opencode-managed-daily) | ✅ [Daily use](#agy-usage) |
| Pause room delivery / Stop task menus | ☑ Both | ☑ Both | ☑ Both | ☑ Both | ☑ Both ([room controls](#agy-room)) |
| Open conversation history | ☑ | ☑ | ☑ | ☑ | ☑ [Transcript test](#agy-history) |

## Check permissions before starting a worker

Managed workers use the app’s full-access mode, where available. Use these rules to decide whether to start a new worker or add a conversation that has its own permissions.

| App | Permission behavior |
|---|---|
| Codex | Uses `approval_policy: never`. The first use of project hooks can still require your review in Codex. |
| Claude Code | Uses `bypassPermissions` and disables `AskUserQuestion`. |
| Copilot CLI | Uses `--allow-all`. Teamup refuses any permission prompt that still reaches it. |
| OpenCode | New managed sessions allow all actions and disable the question tool. A session you add keeps its own permissions. If it asks for permission, answer in OpenCode. |
| Antigravity | Uses auto mode. Teamup selects an offered one-time approval or cancels when none is offered. |

Managed workers should send questions through Teamup and end their turn. Answer with a reply. Check the native chat if a question appears there and never reaches the room.

## Interpret member activity

<a id="existing-chats-and-activity"></a>

Presence tells you whether the member is connected. Activity reflects the app’s last report. Read its age before using idle status as a signal. **Seen** only means a message was shown.

| App | Why the activity can differ from what you see |
|---|---|
| Codex | Teamup can show unknown for an already-running turn, failed turn or unfamiliar session record. Approval waits show busy. |
| Claude Code | Another Stop hook can continue a turn while activity still appears idle. Idle-only tmux can submit mail during that window. This can last until the next tool or through a text-only continuation. |
| Copilot CLI | The extension reconnects an existing enrolled chat. A fresh or cleared chat needs to join. |
| Antigravity | Escape can leave the previous activity visible until another hook runs. See [Antigravity delivery](connect-apps.md#connect-antigravity) for hooks-only and tmux behavior. |

Managed cards show the worker state, such as working, idle, limited or stopped. The context display can use a token count when the app does not know its context window. Check the card for model, effort and usage where the app supplies them.

## Identify the chat after reconnecting

Identity follows the native conversation. Changing a nickname, model or effort does not change the room member. After its existing connection closes, adding the same Codex chat as a managed worker can retain membership and history. Claude managed workers start a new chat.

Teamup uses the app’s current account. It reports a resume failure rather than substituting another account or chat. To see the profiles Teamup includes, use `teamup check`. It does not start the app, verify its executable on PATH, or contact the provider.

## Platforms

| Feature | System | Codex | Claude Code | Copilot CLI | OpenCode | Antigravity |
|---|---|---|---|---|---|---|
| Join and reply (BYOC) | macOS | [✅](#macos-port) | [✅](#macos-port) | ❔ | [✅](#macos-port) | [✅](#macos-port) |
| Managed worker lifecycle | macOS | [✅](#macos-port) | [✅](#macos-port) | ❔ | [✅](#macos-port) | [✅](#macos-port) |
| Join and reply (BYOC) | Windows | [✅](#windows-port) | [✅](#windows-port) | [✅](#windows-port) | [✅](#windows-port) | [✅](#windows-port) |
| Managed worker lifecycle | Windows | [✅](#windows-port) | [✅](#windows-port) | [✅](#windows-port) | [✅](#windows-port) | [✅](#windows-port) |
| tmux delivery routes | Windows | — | ⬜ No tmux on Windows | — | — | ⬜ No tmux on Windows |

Other features follow the Linux tables except where this section says otherwise.

## Verification evidence

Versions below identify the native tests or the locally installed apps at the
time of the observation. Daily use refers to real work in the Teamup project
room.

| Harness / version | Evidence and remaining limits |
| --- | --- |
| **Codex CLI `0.153.4`, `0.154.0`, `0.155.0-alpha.16.3`, `0.160.0`** | Older BYOC/managed checks include explicit reacquire after manager crash on `0.155.0-alpha.16.3`. Historical `0.160.0`, `gpt-5.6-luna`/low checks (before the mailbox model) cover spawn, priority steering, Pause/Stop/Resume, Configure, BYOC queue acceptance and same-member exact enrollment/reconnect. Real-core Web UI checks cover a send to the pinned conversation and busy Pause→queued send→Stop→release while retaining identity. Automatic recovery after killing the manager reacquired the same conversation/member; three paused messages became one native input with original texts, IDs and timestamps (pre-mailbox delivery). Owned sessions/processes were cleaned. **Core-crash recovery and large backlog capacity remain unverified.** |
| **Claude Code `2.1.288` managed and existing chats; older `2.1.277`–`2.1.281`** | Managed spawn had been failing at onboarding since the bounded-text tool results of 2026-10-10; fixed 2026-10-12. Disposable `2.1.288` Haiku/low checks on 2026-10-12 then verified managed spawn, a mailbox wake, the worker's room reply, release and exact reacquire of the same conversation and member, and a worker asking the human through a Teamup message and finishing the task with the reply. That ask-and-reply pass used an earlier, weaker check that accepted any worker message; the stricter check (a later message to the human, in the task's channel, asking for the missing information) has not had a paid re-run. A disposable `2.1.288` BYOC check on 2026-10-05 verified an attached member's send, exact resume of the same session and member, and a linked reply. |
| **Copilot CLI `1.0.95`** | On 2026-10-12, one `--acp --allow-all` turn ran shell, edit, read and fetch tools with no permission request; the account offers only the `auto` model. |
| **Copilot CLI `1.0.86`** | Historical (before the mailbox model): real-core normal delivery, exact successful receipt, separately attributed human-directed reply, spawn/release/exact reacquire and process-group absence/ownership handback. Requested `gpt-5-mini`/low; ACP did not independently report effective settings. Separate task tests retained busy/result correlation after caller departure. Internal Cancel and a supplied 30-second deadline each stopped the exact owned shell child and allowed a normal successor on the same conversation; both responses were `end_turn`, **not `cancelled` acknowledgement**. That run did not cover unconfirmed-cancellation cleanup or partial writes. |
| **OpenCode `2.0.10`, `2.0.22`** | Historical native queue/steer/interrupt receipts (before the mailbox model); current routing model-free tested. The supported managed adapter's current launch path also has model-free tests. On `2.0.22` (free model, 2026-10-12), a session with the question permission denied offered no question tool and completed its turn normally. |
| <a id="codex-own-daily"></a> Codex CLI, own session | Daily use recorded on 2026-10-12 covered sending, inbox, Seen and history in a native session. The daily-use record does not name the CLI version. |
| <a id="claude-own-daily"></a> Claude Code `2.1.332`, own session | Daily use on 2026-12-05 showed an online member with activity, model, effort, context use, and both 5-hour and weekly usage windows on its card. Room tools have also been used for sending, inbox, Seen and history in everyday work. |
| <a id="codex-managed-daily"></a> Codex CLI `0.172.0`, managed | Daily use on 2026-12-05 showed online workers with busy and idle states, model, context use, and a weekly usage window. |
| <a id="claude-managed-daily"></a> Claude Code `2.1.332`, managed | Daily use on 2026-12-05 showed online workers with busy and idle states, model, context use, and 5-hour and weekly usage windows. |
| <a id="opencode-managed-daily"></a> OpenCode `2.4.2`, managed | Daily use on 2026-12-05 showed an online OpenCode Go worker with model, context use, and 5-hour, weekly and monthly usage windows. |
| <a id="agy-own"></a> Antigravity CLI `1.5.20`, own session | Native acceptance on 2026-11-30 exercised explicit join, exact reconnect, urgent handover through hooks, and queued delivery in tmux. Model-free checks also exercised the hooks-only idle behaviour. |
| <a id="agy-tools"></a> Antigravity, room tools and activity | Model-free evidence reviewed on 2026-12-05 covers the tool surface, conversation identity, join, hook delivery and busy and idle reports. The shared room-tool checks cover send, linked replies, inbox, Seen and history. |
| <a id="agy-managed"></a> Antigravity CLI `1.5.19`, managed | Native acceptance on 2026-11-29 exercised Create, Add existing, mail delivery, Stop task with a native cancellation result, reacquiring the same conversation after restart, model switching, and native deletion. |
| <a id="agy-room"></a> Antigravity, managed room controls | Model-free evidence reviewed on 2026-12-05 covers the shared worker commands, managed room tools and when the Web UI offers worker actions. |
| <a id="agy-runtime"></a> Antigravity, managed adapter | Model-free evidence reviewed on 2026-12-05 covers context reporting, usage parsing, prompt activity, model selection and one-time ACP permission responses. |
| <a id="agy-usage"></a> Antigravity CLI `1.5.25`, managed | Daily use on 2026-12-05 showed online workers with model, context use, and both 5-hour and weekly usage windows. |
| <a id="agy-history"></a> Antigravity, saved conversation | A model-free check reviewed on 2026-12-05 reads the saved conversation without launching the app. |
| <a id="macos-port"></a> **macOS on Apple silicon** | On 2026-12-05, the test computer had Codex CLI `0.172.0`, Claude Code `2.1.332`, OpenCode `2.4.5` and Antigravity CLI `1.5.25`. The runs used real apps and models. For each app, a connector was installed and an existing chat joined, received mail and sent a linked reply. Managed runs exercised creating the worker, starting a turn by mail and replying, Stop task, Stop and Start with the same conversation, Clear and Remove. All four also recovered after an agent manager crash and restart and replied to new mail. |
| <a id="windows-port"></a> **64-bit Windows** | On 2026-12-06, the test computer had Codex CLI `0.174.0`, Claude Code `2.1.330`, Copilot CLI `1.0.121`, OpenCode `2.4.5` and Antigravity CLI `1.5.25`. The runs used real apps and models. For each app, a connector was installed and an existing chat joined, received mail and replied. Managed workers were created, started a turn in response to mail, replied and were stopped. The Copilot CLI and Antigravity runs also exercised worker removal, room stop and recovery after an agent manager crash and restart. |

Local transport/process and race tests separately cover long Codex
notification streams, failed-Pause cleanup/recovery, automatic recovery races,
Copilot/OpenCode release admission, and ACP retained-task/cancellation ordering.

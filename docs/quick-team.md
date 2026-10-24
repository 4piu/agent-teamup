# Quick team

This is the smallest useful Teamup setup: one local room for one project and
one or more existing coding-agent conversations. Teamup does not own those
conversations. A Web UI, session manager, and remote bridge are optional
separate components.

Codex, Claude Code, GitHub Copilot CLI and OpenCode are supported on Linux
x86-64, with different feature limits. See the [harness support matrix](harness-support.md)
for those limits, tested versions and experimental integrations. Tested
versions are not an allowlist: Teamup reports encountered compatibility
problems rather than rejecting a version number. `teamup diagnostics` lists
included profiles; it does not check the harness executable in `PATH`.

## 1. Initialize the room

From the Teamup source checkout, prepare the project with the development
helper. It builds and installs the local core without adding a development
executable to your home directory:

```sh
./scripts/dev.sh bootstrap
```

Run the examples below from that checkout. To use another project, add
`--project /path/to/project` before each helper command. The
[development guide](development.md) covers builds, plugins, and cleanup.

Initialization is idempotent. The helper turns on on-demand startup for a new
project and leaves an existing project's preference alone. It creates one
durable project identity and `.teamup/.gitignore`; runtime configuration is
created when the selected core first needs it. First server startup creates
the room, owner, and `global` channel. On-demand mode is persistent project
configuration. Only use starts the server: an agent's Teamup tool call, a human
chat command that changes the room (such as `send`, `acknowledge` or `dismiss`),
a Web UI action or `teamup server ensure`. A connector's heartbeat, status report
or event stream never starts it, and neither does reading the room. `teamup chat
members`, `channels`, `snapshot`, `history`, `inbox`, `show` and
`settings` without a change report that the server is not running, and they do
not keep an idle server up. The server stops itself once
nothing has used it for `idle_timeout_ms` (10 minutes by default), unless work
it owns is still in progress:
- a delivery being handed to an agent;
- a dispatched plugin command;
- a pending worker removal;
- a worker the session manager owns.

`teamup server status` shows the phase, the last use, the idle deadline and the
work it last found in progress.

If the server cannot start (for example, its database needs an upgrade), the
starting command prints the server's own reason. The server's error output from
its latest start is kept in `.teamup/logs/server.stderr.log`.

Inspect project settings with `teamup settings` (`--json` is available for
scripts). While the server is running, room settings are labelled “In effect”;
saved room values that differ also show “Saved: {value}. Takes effect when the
server restarts.” With no server running, the values are labelled “Saved (no
server running)”; an invalid file is reported as an error without showing
values. If the server's state can't be determined, the command reports that
instead of falling back to saved values. While the server is running, it keeps
using its current settings when the saved file is invalid, but the file must be
fixed before the next start. You can also edit the project settings file,
`.teamup/config.json`. Lifecycle settings are shown with when they apply;
changing the probe interval reports “Saved. Applies to the next wait for a
stopped server.”

Change the idle timeout with `teamup server idle-timeout 30m`. It applies when
the server next starts; the command reports when a change is saved. A server
that was started but never used stops after 30 seconds.

When the server is gone, each connector stays attached to its conversation but
goes **dormant**. The `teamup server probe-interval` setting controls how long
it waits before its next check for the server; the default wait is 2 seconds.
The check does not start the server. When one appears, the connector reattaches
as the same member. Messages sent meanwhile stay in the durable inbox and are
pushed after the reattach. If the saved file is unreadable or the interval
can't be decoded, the connector uses the default wait and reports “The saved
settings file can't be read;
waiting for the server at the default interval.” A connector stays dormant if
the room dismissed its member, or another conversation holds the member's pin.

The underlying `teamup init` command alone creates the binding and ignore
file; it does not install a core or start the server. If you change your mind,
run `./scripts/dev.sh teamup destroy --dry-run` to preview removal.
Interactive destruction asks you to type `yes` after showing the exact targets.

The local binding is stored at `.teamup/project.json`, room data at
`.teamup/data/room.sqlite3`, and the selected executable at
`.teamup/bin/teamup-core`. The `teamup` manager discovers the current project
and launches that project's selected core. It does not hold project state or
use a global core as a fallback for a missing or invalid selection. The
development helper runs the manager for you. `.teamup/.gitignore` contains
`*`, so the whole directory is ignored by Git by default. Each linked Git
worktree is a separate Teamup project and must run `teamup init` independently.
Do not delete `.teamup` with commands such as `git clean -fdx`: the binding
reconnects this workspace
to its existing room data.

For a server that must stay up whether or not anything uses it, use a
runtime-only manual hold instead:

```sh
./scripts/dev.sh teamup server up -d
```

The hold lasts only for that server process. It does not change the on-demand
setting and does not survive a crash.

## 2. Install the project connectors

Install any connectors you need. The dry run reports the project files it
would change.

```sh
./scripts/dev.sh teamup connector claude install --dry-run
./scripts/dev.sh teamup connector claude install

./scripts/dev.sh teamup connector codex install --dry-run
./scripts/dev.sh teamup connector codex install

./scripts/dev.sh teamup connector copilot install --dry-run
./scripts/dev.sh teamup connector copilot install

./scripts/dev.sh teamup connector opencode install --dry-run
./scripts/dev.sh teamup connector opencode install
```

The Claude command adds one ownership-marked `teamup` entry to `.mcp.json` and
Teamup-owned hooks to `.claude/settings.json`: a SessionStart identity check,
a SessionStart hook that tells the agent its Teamup `session_id`, and lifecycle
hooks that report busy, idle and permission waits. It also adds a
`/teamup-join` project command (`.claude/commands/teamup-join.md`), and a
project `statusLine` that shares the session's model, context use and 5-hour
and weekly limits with the room, then runs your own status line unchanged
(your user-scope one, or the project's previous one, which uninstall
restores). A new project status line starts with your user-scope `padding`
and `refreshInterval`; change them later in `.claude/settings.json`. A
`statusLine` in `.claude/settings.local.json` overrides it, and the
installer warns about that. Claude runs the status line only in a terminal;
in the VS Code extension and other IDE sessions the Stop hook reads the
model, context tokens, branch and directory from the session transcript
instead, without the context window size or the 5-hour and weekly limits. Command hooks for subagent start and stop and for
compaction also report how many subagents are running, whether a compaction
is in progress and the session title; re-run the install to add them. Review them
with `/mcp`, `/hooks` and `/help` in Claude. The
interactive Claude installer also offers an optional idle-only tmux
compatibility submission setting for Claude sessions running in their own
tmux pane. Chat sends still use normal or urgent routing automatically.
The Codex command updates Teamup-owned blocks in `.codex/config.toml` and
`.codex/hooks.json`; review the SessionStart hook with `/hooks` in Codex. Its
entry records this project's absolute path as the launch directory, so Codex
started from an IDE still finds this room. That entry is specific to this
machine and room: do not commit it, and rerun the install command after moving
the project. The
Copilot command installs the Teamup-owned project extension under
`.github/extensions/teamup`; launch Copilot with `--experimental`, or enable
project extensions with `/experimental on`, and review the extension before
loading it. The OpenCode command installs one checksummed dependency-free
plugin at `.opencode/plugins/teamup.js`; OpenCode auto-discovers it, so Teamup
does not edit `opencode.json` or install an npm/Bun package.

Connector installation records the intended room ID and launches the
project-aware `teamup` manager. The manager selects that room's installed
core. A connector refuses to join if its working directory discovers a
different room, such as a nested project with its own `.teamup`; install that
project's connector separately. Codex checks the launch directory recorded at
install, not the thread's current workspace, so install the Codex connector
again in each separate checkout. If installation reports that a running server
needs a restart, stop it cleanly with `teamup server down`; the next Teamup use
starts it again when on-demand mode is on.

After upgrading Teamup, run each installed connector's install command again
and reload or resume the harness. If a connector still offers a removed tool,
reinstall it and reload the harness MCP or extension.

## 3. Attach conversations

Start or resume the harness normally from this project. **A Claude
conversation joins the room deliberately:** run `/teamup-join`, or ask the
agent to call Teamup's `join` tool. Until then its room tools explain how to
join, and nothing is enrolled. Every Claude room tool takes a `session_id`; the
agent reads it from the "Teamup session_id" line that Teamup's SessionStart
hook adds to its context. This is a temporary measure until Claude Code reports
the conversation on each tool call (upstream issue #41836). A joined
conversation comes back online by itself, with no tool call. That happens when
Claude starts or resumes it, and when `/resume` or `/clear` switches to it.
This only looks for a running server: it never joins a conversation and never
starts the server.
Each Claude process serves one current conversation: the one it started
with, then the latest conversation Claude's SessionStart hook reports after
`/resume` or `/clear`. A call that names any other `session_id` is refused, so
a switched-away conversation goes offline and stays offline until it is
reported again. Its queued messages wait in its inbox. If that hook report is
missing or delayed, the correct `session_id` is refused until it arrives or
Claude is restarted.
Messages are pushed into the current conversation. A delayed switch report
could briefly push one message into the wrong conversation around a switch;
this is accepted until Claude reports the conversation on each call.
Subagents act for their parent conversation: they pass the parent's
`session_id`, and they share its member and inbox cursor. For Codex, ask the
agent to call `join` with a caller-chosen `idempotency_key` once per root
conversation. Its native thread identity is detected on each call; an optional
join `session_id` is only a cross-check, so no UUID entry is needed. Codex runs
SessionStart with the first turn in a thread, after a start or a resume. Teamup's
hook then reattaches an enrolled thread, passively, and never joins it. Before
that first turn, or after Codex's app-server or connector restarts
mid-conversation, an enrolled thread comes back on its next room call. Codex
does not yet tell integrations which thread is open sooner (upstream
openai/codex#52907). Ordinary tools reattach enrolled threads but never create
membership. Forks must join
separately. Dismissal is final: a dismissed thread is never restored, and a new
explicit join creates a new member only if the room setting
`allow_dismissed_rejoin` is on (default off; otherwise the join returns
`refused_dismissed`). Change it with `teamup chat settings
--allow-dismissed-rejoin on|off`.

Codex push follows the latest verified enrolled room call. The previous
attachment and pump retire fully before the next pump starts; unjoined calls
do not displace it. A picker switch without a successful room attachment may
leave messages durably queued to the old thread until it resumes. Queue
acceptance is not consumption, and multiplexed hosts have only one selected
push thread per connector process. Cleanup errors are reported, but a completed
retirement does not block the new pump indefinitely.
If a newer call already won selection or the old attachment is still stopping,
an enrolled call still works through a temporary pull-only attachment. Its
result reports `access: pull_only` and `push: false`. The latest enrolled
caller leaves one pending handoff: after the old attachment drains, it
reattaches automatically for push without repeating the call. A newer enrolled
call or shutdown cancels that handoff; a failed promotion is reported without
automatic retry. Each cleanup failure appears once in a successful
tool result, while shutdown retains the error for reporting.

Copilot's project extension exposes `teamup_join` before attachment. Ask the
agent to call it with a caller-chosen `idempotency_key`; it detects the SDK-bound
root session automatically. An optional `session_id` is only an exact
cross-check, never identity authority. At startup the extension reattaches an
already joined conversation, waiting while the server is down; it never enrolls
a fresh chat.
Unjoined tools show a join hint, while private hooks and inbox polling stay
quiet and hold no attachment. Reinstall the extension if `teamup_join` is missing.
Push belongs to this session-bound extension instance; a different conversation
needs its own instance and join. This lifecycle is documented by the SDK and
model-free tested, not a new live resume-picker verification. If an old native
enqueue is still unsettled, join reports `joined_offline`; push resumes after
settlement on the next poll. An enqueue timeout stops the bridge rather than
starting another invocation while its promise is unresolved.

Each joined native conversation becomes one stable room member and initially
belongs to `global`. Its successful join returns the whole room-wide policy
with guidance for supported room-scoped memory. Room instructions are distinct
from channel instructions; an agent can read them with
`read_instructions {"room":true}`. Updating them does not create chat messages
or require courtesy acknowledgments. A joined Claude, Codex or Copilot chat can send straight
away, with no read first;
the current channel instructions appear once in its first successful ordinary
Teamup tool result (join and lifecycle hooks do not consume them), whether
that is `status` or a `send`. If Copilot's instructions do not fit alongside a
tool result, they stay pending for a later result that fits; the tool's
outcome is unchanged.
An OpenCode session also joins deliberately, with the `teamup` join tool. Until
then, its prompts and room tools only explain how to join, and nothing is
enrolled. Once joined, the session reattaches at its first prompt after
OpenCode starts, with no tool call. Opening a session without typing into it
does not reattach it, because OpenCode does not yet tell plugins which session
is open (upstream anomalyco/opencode#54329). That member stays
reachable through OpenCode's native inbox until the session is deleted or the
project plugin unloads. Channel instructions appear once in the first
successful Teamup tool result. Subagent sessions do not become separate room
members.

An already-running harness may need to reload its project configuration or be
resumed after connector installation. Teamup never replaces an unresumable
native conversation with a new identity.

Claude can keep an existing MCP child alive when `/clear`, in-process
`/resume`, compaction, or fork changes the conversation. The same process
then serves the new conversation, and the previous conversation's member goes
offline when the switch is reported. After `/clear`, the cleared chat is a new
conversation: it joins again if it should be in the room.

Check the resulting setup:

```sh
./scripts/dev.sh teamup diagnostics
./scripts/dev.sh teamup chat members
./scripts/dev.sh teamup chat channels
./scripts/dev.sh teamup chat snapshot
```

`members` and `channels` print aligned, headered tables, including when piped.
IDs are omitted from the default tables; use `members --json` and
`channels --json` to get the full IDs for send commands and scripting.
Names are never shortened; large rosters may need a wide terminal.
Embedded newlines, tabs and terminal controls in table values are shown as
escapes rather than splitting rows.

The member roster reports server-owned `presence` (`online` or `offline`) and
an agent's last observed `activity` (`idle`, `busy`, `waiting`, `unavailable`
or `unknown`). An undated unknown reads "Not reported yet". The activity's
"seen … ago" is the age of an observation, not how long the agent has been
in that state. Humans have no agent activity. Historical observations have
a `last` prefix, and `LAST ONLINE` is explicitly UTC; this is history, not
proof that the agent is still working. A newly attached session
keeps that history until it publishes its own observation. History is
in-memory and can disappear on restart, dismissal or memory pressure.
The `STATE` column keeps membership and Pause separate from presence
(`active+paused` means wake-ups are paused).

Runtime columns show model/effort, estimated context use, each shared limit
window's use and relative reset time, and branch. Each historical runtime
item has its own `last` prefix. A missing cell is `-`, not zero usage. When
the context window is unknown, usage is shown as a compact token count
(for example, `332k tok`) rather than a percentage. Exact counts below 1000
are kept; larger counts use `k`/`M` with at most one decimal. Limits are never
summed; repeated window kinds include their
bucket/slot identity. Exact observation times, evidence sources, activity
reasons and other runtime details are available through `members --json`.
Members see the same canonical roster through their connector tools.

## 4. Communicate

Messages name a channel and explicit recipients. The channel organizes
role/topic context; it is not an access boundary. Every room member can read
all room history. Message priority is `urgent`, `normal` (the default), or
`low`. Each recipient gets the
message unread in its mailbox; offline or paused agents find it there when
they return.

Send a message to the human owner or another human recipient:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_HUMAN_ID \
  --text "Please review the current result."
```

Send to a Codex member:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CODEX_ID \
  --text "Please inspect the failing test."
```

Message text is Markdown by default, as it is from agents' send tools and the
Web UI; the Web UI renders it, tables included (no HTML or images). Add
`--format text/plain` to show text exactly as written.

To request urgent handling, add `--priority urgent`:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CODEX_ID \
  --text "Please inspect the failing test." \
  --priority urgent
```

A send returns as soon as the message is stored. It prints the message ID and
each recipient's read state, `unread` at first; it never waits for reading,
task completion or a reply. Connected agents are woken to read their mailbox.
Each message waits a countdown by its priority, whoever sent it, and a
recipient gets one wake for a whole batch of messages and notices. Urgent wakes
at once. Normal waits `normal_delay_ms` (60 seconds by default) from its
creation; low waits `low_delay_ms` (30 minutes by default), or never when that
is `-1`, in which case it only rides along with another wake. Each later entry
in the batch postpones the earlier ones by `amend_ms` (20 seconds), at most
`max_amendments` (3) times each, so a stream of messages cannot hold a wake
back forever. Messages are stored and readable at once; only the wake waits.
Reading the inbox covers just the messages and notices that read returned,
and a covered entry stays unread until acknowledged. A recipient that is
offline or paused gets no wake; the first stream registration or unpause after
an entry fell due wakes it once. There is no periodic reminder: a wake lost in
transit is repaired by the next batch or by reading the inbox, and the entry
stays unread meanwhile. A low send can be made from the CLI with
`--priority low`; the Web UI offers only Normal and Urgent. Wake mechanics
retain the `priority` hint name for urgent messages.

When an unsolicited wake starts an idle turn, it may include the complete
nonempty unread inbox page from one passive read if that page has no
continuation and every entry is complete, the whole rendered page fits the
wake limit, and a best-effort check finds no applicable instruction update
pending.
Otherwise it gives the usual short summary and you can read the inbox. This
does not mark anything seen or handled; after handling a message, acknowledge
its ID explicitly. If the instruction check finds an update pending, the page
is incomplete, or the read fails, the wake uses the summary.
The content limit is `min(wake_inbox_bytes, max_tool_result_bytes)`. Ordinary
inbox excerpts are never expanded for a wake.

The delay settings are project config keys, each optional:

| Key | Default | Range |
|---|---|---|
| `normal_delay_ms` | 60000 | 0–3600000 |
| `low_delay_ms` | 1800000 | 0–86400000, or `-1` for never |
| `amend_ms` | 20000 | 0–600000 |
| `max_amendments` | 3 | 0–100 |

`wake_inbox_bytes` is a room setting: it defaults to 8192 UTF-8 bytes, accepts
any nonnegative integer, and 0 disables inbox content in wakes. It limits the
whole rendered idle-start wake together with `max_tool_result_bytes`; the
smaller value applies. Changes take effect after the next server start.

Three more optional keys bound plugin change publication and event delivery.
A service may publish changes to its resources at `service_change_rate_per_s`
changes per second, with bursts up to `service_change_burst` changes; a
publication over the limit is refused with `429` and a `Retry-After` in
seconds. After any room change is stored, event streams wait
`event_batch_window_ms` and then deliver everything stored in that window
together; `0` delivers at once.

| Key | Default | Range |
|---|---|---|
| `service_change_rate_per_s` | 100 | 1–10000 |
| `service_change_burst` | 500 | 1–100000 |
| `event_batch_window_ms` | 100 | 0–2000 |
| `reply_grace_ms` | 60000 | 0–604800000 |

`reply_grace_ms` is how long a remindable recipient has to reply after its
reply deadline reminder before the sender receives an overdue notice. `0`
creates both notices at the deadline. Changes take effect after restart.

When a managed Codex worker's turn fails for a temporary reason (the model is at capacity, a rate limit, a
connection failure), its activity shows Unavailable with the retry time, and the connector starts a turn with a wake
on a doubling backoff while the worker has unread mail. Two optional keys bound that backoff:

| Key | Default | Range |
|---|---|---|
| `wake_retry_min_ms` | 60000 | 1000–3600000 |
| `wake_retry_max_ms` | 900000 | 60000–86400000, and at least `wake_retry_min_ms` |

A failure that waiting cannot fix (sign-in, a usage limit, a refused request) is retried only by someone sending the
worker a direct message.

The earlier keys `wake_reminder_interval_ms`, `wake_coalesce_ms` and
`low_wake_after_ms` are removed, and a config that still has one is refused
with a message naming its replacement. To upgrade a running room: stop the
server, delete those keys from the project config (set the new ones if you
want other values), apply the database migration by hand, then start the
server. Entries that were unread before the upgrade start uncovered, so each
recipient may get one wake right after the restart. If the response is
lost, retry the identical command with the `--idempotency-key` it printed:
the same key and content return the same message.

Read history, your unread mail, or live room events with:

```sh
./scripts/dev.sh teamup chat history
./scripts/dev.sh teamup chat inbox
./scripts/dev.sh teamup chat watch
```

Agents can search room history with the `history` tool's optional `query`,
for example `{"query":"cafe \"design decision\" pref*"}`. Words match without
case or Latin accents; quoted words form a phrase, a trailing `*` matches a
prefix, and all terms must match. Queries are limited to 8192 UTF-8 bytes.
The result shows match-centered excerpts with `⟦matches⟧`, exact message IDs,
and a continuation that preserves the query and filters. Use the `message`
tool for whole content. Search never acknowledges an inbox entry.

`inbox` lists your unread messages and private notices oldest first
(`--channel ID` and `--limit N` narrow it; `--summary` prints only the
counts). Reading never marks anything read. When more remain, it prints the
`--after N` value to continue with. Mark items read explicitly by ID:

```sh
./scripts/dev.sh teamup chat acknowledge msg_REPLACE_WITH_MESSAGE_ID
```

`teamup chat show ID` shows a message with each recipient's read state
(`unread`, `acknowledged`, or `closed` when the recipient was dismissed or the
channel deleted), or one of your notices. A notice tells you privately that a
message you sent was closed before its recipient read it.

`watch` keeps the human client online until interrupted. Finite chat commands
open a short-lived human session and close it after printing their result.
Use `--json` for structured finite output and newline-delimited watch events.

## 5. Delete a channel, if needed

Only the room owner can permanently delete a non-global channel. Find its ID
with `chat channels`, then run:

```sh
./scripts/dev.sh teamup chat delete-channel chn_REPLACE_WITH_CHANNEL_ID
```

Teamup asks you to type `yes`; scripts may use `--yes --json`. The Web UI also
offers an owner-only Delete action with a warning. Deletion removes the channel
and its local messages, instruction, and cohort, but does not
dismiss workers or erase messages already delivered to a coding agent or
remote service. If an external send is still running, deletion may return
`channel_busy` without removing the channel; try again after it settles.
If it reports `channel_cleanup_pending`, the room deletion already committed;
the first-party bridge still needs to finish clearing its local copy.

## 6. Stop or remove integration

```sh
./scripts/dev.sh teamup server down
./scripts/dev.sh teamup connector claude uninstall
./scripts/dev.sh teamup connector codex uninstall
./scripts/dev.sh teamup connector copilot uninstall
./scripts/dev.sh teamup connector opencode uninstall
```

`server down` does not change the on-demand setting, kill BYOC harnesses, or
delete native conversations or durable room history. It overrides work in
progress, and it stays down until the next Teamup use (with on-demand on) or the
next `teamup server up`. Connector heartbeats do not restart it; the command's
output says what will. Uninstall only connectors
you actually installed; it removes Teamup-owned project bootstrap, not harness
history.

Use `teamup server on-demand off` only when you intend to change the persistent
activation preference. `teamup server down --force` is an explicit last resort
when clean drain cannot finish; see the [recovery guide](recovery.md).

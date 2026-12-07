# Quick team

This is the smallest useful Teamup setup: one local room for one project and
one or more existing coding-agent conversations. The Web UI and Agent manager
are optional plugins.

Codex, Claude Code, GitHub Copilot CLI, OpenCode and Antigravity are supported
on Linux x86-64, macOS on Apple silicon and 64-bit Windows, with different
feature limits. See the [harness support matrix](harness-support.md) for those
limits and tested versions. Tested
versions are not an allowlist: Teamup reports encountered compatibility
problems rather than rejecting a version number. `teamup check` lists
included profiles; it does not check the harness executable in `PATH`.

## 1. Initialize the room

Teamup runs on Linux x86-64, macOS on Apple silicon and 64-bit Windows.

Run the installer in the folder you want to use for your Teamup room.
These commands install the stable channel.

On macOS or Linux:

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://github.com/4piu/agent-teamup/releases/latest/download/install.ps1 | iex
```

The installer sets up the current folder, installs Teamup, connects supported
coding tools it finds on your PATH, and starts the room. In a terminal it asks
whether to add the **Web UI** and **Agent manager**, with both selected by
default. For a new project, it asks which channel to follow if you leave out
`--channel` (`-Channel` on Windows). The default is stable. Running the installer
again in an existing project keeps its channel unless you override it.

Use `--channel dev` (`-Channel dev` on Windows) to follow the dev channel.

On macOS or Linux:

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/download/dev/install.sh | sh -s -- --channel dev
```

On Windows, in PowerShell:

```powershell
& ([scriptblock]::Create((irm https://github.com/4piu/agent-teamup/releases/download/dev/install.ps1))) -Channel dev
```

On macOS and Linux, the installer puts the `teamup` command in `~/.local/bin`.
If that folder is missing from your PATH, follow the instruction printed at
the end. On Windows, the installer adds `%LOCALAPPDATA%\Programs\Teamup\bin`
to your user PATH so `teamup` works in that PowerShell window and in new ones.
If you selected the Web UI, run `teamup open` from your project folder.

These commands install only the Web UI and skip the prompts.

On macOS or Linux:

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh -s -- --plugins webui --yes
```

On Windows, in PowerShell:

```powershell
& ([scriptblock]::Create((irm https://github.com/4piu/agent-teamup/releases/latest/download/install.ps1))) -Plugins webui -Yes
```

Pass `--plugins agents` (`-Plugins agents` on Windows) for just the Agent
manager, `--plugins webui,agents` (`-Plugins webui,agents`) for both, or
`--plugins none` (`-Plugins none`) to skip both.

Run the rest of the examples from your project folder. For local builds, see
the [development guide](development.md). For updates or to switch channels,
see [Release channels and updates](#release-channels-and-updates).

Initialization is idempotent. The helper turns on on-demand startup for a new
project and leaves an existing project's preference alone. It creates one
durable project identity and `.teamup/.gitignore`; runtime configuration is
created when the selected core first needs it. First server startup creates
the room, owner, and `global` channel. On-demand mode is persistent project
configuration. Only use starts the server: an agent's Teamup tool call, a human
chat command that changes the room (such as `send`, `seen` or `dismiss`),
a Web UI action or `teamup server ensure`. Live trusted browser tabs also
keep an on-demand room awake. A connector's heartbeat, status report
or event stream never starts it, and neither does reading the room. The
`members`, `channels`, `snapshot`, `history`, `inbox` and `show` commands report
when the server is stopped and leave its idle timer alone. The server stops itself once
nothing has used it for `idle_timeout_ms` (10 minutes by default), unless work
it owns is still in progress:
- a delivery being handed to an agent;
- a dispatched plugin command;
- a pending worker removal;
- a worker the session manager owns.

`teamup status` shows the phase, the last use, the idle deadline and the
work it last found in progress.

If the server cannot start (for example, its database needs an upgrade), the
starting command prints the server's own reason. The server's error output from
its latest start is kept in `.teamup/logs/server.stderr.log`.

Every setting lives in the room's configuration folder, `.teamup/config/`
(`teamup config path` prints it): `settings.json` for the room's settings,
`templates.json` for worker templates, `plugins/<plugin-id>.json` for a
plugin's own settings, and `instructions/` for the room and channel
instructions. `teamup config show` lists every setting with its saved value,
its running value, its default and what it does; `--json` is available for
scripts. With the server stopped it says so and shows the saved values, with
the running value as `—`. A start-only setting (`idle_timeout_ms`,
`event_batch_window_ms`, `on_demand`) shows both values as “saved 1200000,
running 600000 (applies at next start)”.

Change one value with `teamup config set <key> <value>`. After editing the
files by hand, run `teamup config reload`: it applies everything at once, or,
when any file has a problem, prints “Nothing applied.” and one line for each
problem. A write is refused while a hand edit is waiting for a reload, so the
edit is never overwritten. On startup, the room reports unusable settings and
applies the valid ones. A malformed `settings.json` prevents startup.

Change the idle timeout with `teamup config set idle_timeout_ms 1800000`. It
applies when the server next starts. A server that was started but never used
stops after 30 seconds.

When the server is gone, each connector stays attached to its conversation but
goes **dormant**. The `dormant_probe_interval_ms` setting controls how long
it waits before its next check for the server; the default wait is 2 seconds.
The check does not start the server. When one appears, the connector reattaches
as the same member. Messages sent meanwhile stay in the durable inbox and are
pushed after the reattach. A connector stays dormant if
the room dismissed its member, or another conversation holds the member's pin.

The underlying `teamup init` command alone creates the binding and ignore
file; it does not install a core or start the server. If you change your mind,
run `teamup delete --dry-run` to preview removal.
Interactive destruction asks you to type `yes` after showing the exact targets.

The local binding is stored at `.teamup/project.json`, room data at
`.teamup/data/room.sqlite3`, and the selected executable at
`.teamup/bin/teamup-core`. The `teamup` manager discovers the current project
and launches that project's selected core. It does not hold project state or
use a global core as a fallback for a missing or invalid selection.
`.teamup/.gitignore` contains `*`, so Git ignores the whole directory by
default. Each linked Git worktree is a separate Teamup project and must run
`teamup init` independently.
Do not delete `.teamup` with commands such as `git clean -fdx`: the binding
reconnects this workspace
to its existing room data.

For a server that must stay up whether or not anything uses it, use a
runtime-only manual hold instead:

```sh
teamup start
```

The hold lasts only for that server process. It does not change the on-demand
setting and does not survive a crash.

## 2. Install the project connectors

Use these commands if you add a coding tool after setup or need to connect one
manually. The dry run reports the project files it would change.

```sh
teamup connector claude install --dry-run
teamup connector claude install

teamup connector codex install --dry-run
teamup connector codex install

teamup connector copilot install --dry-run
teamup connector copilot install

teamup connector opencode install --dry-run
teamup connector opencode install

teamup connector antigravity install --dry-run
teamup connector antigravity install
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
tmux pane on macOS and Linux. Windows has no tmux, so an idle session's
mail waits for its next prompt. Chat sends still use normal or urgent routing
automatically.
The Codex command updates Teamup-owned blocks in `.codex/config.toml` and
`.codex/hooks.json`; review its SessionStart, PermissionRequest, PostToolUse and Stop hooks with `/hooks` in Codex. Its
entry records this project's absolute path as the launch directory, so Codex
started from an IDE still finds this room. That entry is specific to this
machine and room: do not commit it, and rerun the install command after moving
the project. The
Copilot command installs the Teamup-owned project extension under
`.github/extensions/teamup`; launch Copilot with `--experimental`, or enable
project extensions with `/experimental on`, and review the extension before
loading it. The OpenCode command installs one checksummed dependency-free
plugin at `.opencode/plugins/teamup.js`; OpenCode auto-discovers it, so Teamup
does not edit `opencode.json` or install an npm/Bun package. The Antigravity
command adds Teamup’s MCP entry and hooks under `.agents/` and allows
`mcp(teamup/*)` in your Antigravity user settings. Restart Antigravity and
choose **Yes, I trust this folder** if asked.

Connector installation records the intended room ID and launches the
project-aware `teamup` manager. The manager selects that room's installed
core. A connector refuses to join if its working directory discovers a
different room, such as a nested project with its own `.teamup`; install that
project's connector separately. Codex checks the launch directory recorded at
install, not the thread's current workspace, so install the Codex connector
again in each separate checkout. If installation reports that a running server
needs a restart, stop it cleanly with `teamup stop`; the next Teamup use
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
`refused_dismissed`). Change it with `teamup config set allow_dismissed_rejoin true|false`.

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
is open (upstream anomalyco/opencode#54329). The bridge stops after an idle interval. The next prompt in that session
can reconnect it. Channel instructions appear once in the first successful
Teamup tool result. Subagent sessions do not become separate room members.

Ask Antigravity to call the Teamup `join` tool with a caller-chosen
`idempotency_key`. Teamup uses the session ID reported by Antigravity. A
previously enrolled conversation can reattach on its next Teamup tool call.
See the [support matrix](harness-support.md#existing-chats-and-activity) for
the differences between hooks-only and tmux delivery. The tmux route is for
macOS and Linux. Windows has no tmux, so an idle session's mail waits for its
next prompt.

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
teamup check
teamup members
teamup channels
teamup snapshot
```

`members` and `channels` print aligned, headered tables, including when piped.
IDs are omitted from the default tables; use `members --json` and
`channels --json` to get the full IDs for send commands and scripting.
Names are never shortened; large rosters may need a wide terminal.
Embedded newlines, tabs and terminal controls in table values are shown as
escapes rather than splitting rows.

The member roster reports room presence (`online` or `offline`) separately
from agent activity. For an existing chat, the activity is the last
observation, such as `busy` or `idle`. "Not reported yet" means there has
been no observation. The "seen … ago" time gives the age of that observation.
For a managed worker, the column shows the worker state, such as `working`,
`idle`, `limited` or `stopped`. People have no agent activity. The `last`
prefix marks a historical observation, and `LAST ONLINE` is in UTC.
The `STATE` column keeps membership and Pause separate from presence
(`active+paused` means room mail delivery is paused).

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
teamup send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_HUMAN_ID \
  --text "Please review the current result."
```

Send to a Codex member:

```sh
teamup send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CODEX_ID \
  --text "Please inspect the failing test."
```

Message text is Markdown by default, as it is from agents' send tools and the
Web UI; the Web UI renders it, tables included (no HTML or images). Add
`--format text/plain` to show text exactly as written.

To request urgent handling, add `--priority urgent`:

```sh
teamup send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CODEX_ID \
  --text "Please inspect the failing test." \
  --priority urgent
```

A send returns as soon as the message is stored. It prints the message ID and
each recipient's read state, `not seen` at first. It never waits for reading,
work completion or a reply. Messages remain readable immediately; connectors
choose when to land mail in the agent's conversation. Urgent mail is due at
once; normal and low mail follow their configured delays. A low send uses
`--priority low`; the Web UI offers Normal, Low and Urgent.

Whole messages presented by inbox and message tools report Seen. Excerpts,
counts and raw fetches do not. Seen and reply receipts belong to the room;
connector delivery checkpoints are separate. See [message delivery](message-delivery.md)
for batch limits, priority timing and recovery.

Three more optional keys bound plugin change publication and event delivery.
A service may publish changes to its resources at `service_change_rate_per_s`
changes per second, with bursts up to `service_change_burst` changes; a
publication the bucket cannot cover yet is refused with `429`
(`rate_limited`), a `Retry-After` in seconds, and a message that names both
settings. A single publication of more than `service_change_burst` changes can
never pass, so it is refused at once with `413` (`batch_too_large`), a message
naming `service_change_burst`, and no `Retry-After`: send smaller batches or raise the
setting. After any room change is stored, event streams wait
`event_batch_window_ms` and then deliver everything stored in that window
together; `0` delivers at once.

| Key | Default | Range |
|---|---|---|
| `service_change_rate_per_s` | 100 | 1–10000 |
| `service_change_burst` | 500 | 1–100000 |
| `event_batch_window_ms` | 100 | 0–2000 |

The room keeps messages, receipts, reactions and attachments for its whole life,
but its internal change log, which brings reconnecting apps and pages up to date,
keeps a bounded window. An app or page that was away longer than
`event_retention_ms`, or that missed more than `max_replay_events` changes,
reloads its whole view in one step instead of catching up change by change.
A request retried with the same key within `idempotency_ttl_ms` returns its
first result; after that it is a new request. All three apply live, at the next
hourly cleanup or the next reconnect.

| Key | Default | Range |
|---|---|---|
| `event_retention_ms` | 604800000 (7 days) | 3600000–31536000000 |
| `max_replay_events` | 5000 | 100–1000000 |
| `idempotency_ttl_ms` | 86400000 (24 hours) | 3600000–31536000000 |

Reply deadlines act once, without a grace step. At the deadline an agent that
can act receives one private Teamup reminder; otherwise the sender receives
one private Teamup message explaining why. People never receive deadline
reminders. A reply, including a late reply, records Replied.

Before the deadline, the room can remind an idle managed agent that owes a
reply, then notify the sender if the reply is still outstanding. See
[early idle reminders](message-delivery.md#early-idle-reminders).

A managed worker with a known usage reset time can wait for that reset. The
Web UI’s **Try now** action lets an operator retry sooner. Inspect the
worker’s reported reason if it needs attention.

If a send response is lost, retry the identical command with its printed
`--idempotency-key`. The same key and content return the same message while
the key is still retained.

Read history, your unread mail, or live room events with:

```sh
teamup history
teamup inbox
teamup watch
```

Agents can search room history with the `history` tool's optional `query`,
for example `{"query":"cafe \"design decision\" pref*"}`. Words match without
case or Latin accents; quoted words form a phrase, a trailing `*` matches a
prefix, and all terms must match. Queries are limited to 8192 UTF-8 bytes.
The result shows match-centered excerpts with `⟦matches⟧`, exact message IDs,
and a continuation that preserves the query and filters. Use the `message`
tool for whole content. Search excerpts do not mark a message Seen.

`inbox` lists your unseen messages oldest first (`--channel ID` and
`--limit N` narrow it). A fetch leaves Seen unchanged. When more remain, it
prints the `--after N` value to continue with. The human CLI can mark messages
Seen explicitly by ID:

```sh
teamup seen msg_REPLACE_WITH_MESSAGE_ID
```

`teamup show ID` shows a message and each recipient's Seen and reply
state. `seen` reports `seen` or `not_found` for each ID, preserving the first
Seen time on repeats. A new send starts at `not seen`; replies show their time
and a deadline action shows `overdue`. Teamup mail appears in its recipient's
inbox and private Web UI view. It cannot be replied to or composed manually.
Removed recipients are identified from membership, without a closure notice.

`watch` keeps the human client online until interrupted. Finite chat commands
open a short-lived human session and close it after printing their result.
Use `--json` for structured finite output and newline-delimited watch events.

## 5. Delete a channel, if needed

Only the room owner can permanently delete a non-global channel. Find its ID
with `teamup channels`, then run:

```sh
teamup delete-channel chn_REPLACE_WITH_CHANNEL_ID
```

Teamup asks you to type `yes`; scripts may use `--yes --json`. The Web UI also
offers an owner-only Delete action with a warning. Deletion removes the channel
and its local messages, instruction, and cohort, but does not
dismiss workers or erase messages already delivered to a coding agent.

## 6. Stop or remove integration

```sh
teamup stop
teamup connector claude uninstall
teamup connector codex uninstall
teamup connector copilot uninstall
teamup connector opencode uninstall
teamup connector antigravity uninstall
```

`teamup stop` does not change the on-demand setting, kill BYOC harnesses, or
delete native conversations or durable room history. It overrides work in
progress, and it stays down until the next Teamup use (with on-demand on) or the
next `teamup start`. Connector heartbeats do not restart it; the command's
output says what will. Uninstall only connectors
you actually installed; it removes Teamup-owned project bootstrap, not harness
history. Antigravity uninstall leaves the user-level Teamup permission rule
in place.

Use `teamup config set on_demand false` only when you intend to change the persistent
activation preference. `teamup stop --force` is an explicit last resort
when clean drain cannot finish; see the [recovery guide](recovery.md).

## Release channels and updates

- **Stable** follows numbered releases such as `v0.1.0`.
- **Dev** also considers the preview build published when `main` is pushed to GitHub.
  Teamup picks the newest version available for your computer in the channel.

Run the update from your project folder.

```sh
teamup update
```

This updates the `teamup` command, the project's core, and the installed
first-party plugins using the project's current channel. If the room is
running, use `teamup stop` before updating the core.

The following command switches the project to the dev channel and updates it.

```sh
teamup update --channel dev
```

Use `teamup update --channel stable` to switch the project to stable. This
records the channel and installs the newest stable release available for
your computer, which may be older than your dev build. Until a stable
release is available, changing the channel leaves the installed versions in
place.

When `teamup status` finds a newer version, it adds an `Update available:`
line with the versions and ends it with `Run: teamup update`. In the Web UI,
room operators see an update dot on **Settings** and the **Plugins** tab when
an installed first-party plugin has an update. On phones, look for the dot
on **More** and its **Settings** item. Open **Settings → Plugins** to see
which plugin can be updated.

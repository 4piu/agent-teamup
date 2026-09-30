# Quick team

This is the smallest useful Teamup setup: one local room for one project and
one or more existing coding-agent conversations. Teamup does not own those
conversations. A Web UI, session manager, and remote bridge are optional
separate components.

The current implemented connector profiles are Codex CLI `0.153.4`,
`0.154.0`, and `0.155.0-alpha.16.3` root conversations; Claude Code
`2.1.277`, `2.1.278`, and `2.1.280` project conversations; GitHub Copilot CLI
`1.0.86` foreground root sessions,
and OpenCode `2.0.10` project conversations on Linux x86-64. These are tested
versions, not an allowlist: Teamup reports a compatibility problem when it
encounters one, rather than refusing a harness solely because its version
changed. `teamup diagnostics` lists tested profiles; it does not check the
harness executable in `PATH`.

See the [harness support matrix](harness-support.md) for a feature-by-feature
comparison and the experimental integrations.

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
configuration: a connector or human chat command may start the server, and it stops
after its last human or agent session leaves and the idle grace period expires.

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

For a server that must remain reachable while every member is offline, use a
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
one Teamup-owned SessionStart identity-check hook to
`.claude/settings.json`; review them with `/mcp` and `/hooks` in Claude. The
interactive installer also asks whether to keep, enable, or disable Claude's
optional idle-only tmux compatibility delivery method. `keep` preserves an
existing choice and defaults to disabled on a new installation; non-interactive
installs use that same safe behavior. The
Codex command updates Teamup-owned blocks in `.codex/config.toml` and
`.codex/hooks.json`; review the SessionStart hook with `/hooks` in Codex. The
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
project's connector separately. If installation reports that a running server
needs a restart, stop it cleanly with `teamup server down`; the next connector
or chat request starts it again when on-demand mode is on.

## 3. Attach conversations

Start or resume the harness normally from this project. Claude's project MCP
process receives the harness-owned session UUID and attaches when the agent
first calls Teamup `status` or another read-only Teamup tool. Codex attaches
the root thread through its project MCP server and SessionStart hook. If a
resume races or does not invoke that hook, the first read-only Teamup tool call
performs the same safe lazy attachment. Copilot
attaches the foreground root session through its project extension. Each native
conversation becomes one stable room member and initially belongs to `global`.
OpenCode's project plugin attaches each root session persistently when its first
prompt or Teamup tool runs. That member remains reachable through OpenCode's
native inbox until the session is deleted or the project plugin unloads.
Subagent sessions do not become separate room members.

An already-running harness may need to reload its project configuration or be
resumed after connector installation. Teamup never replaces an unresumable
native conversation with a new identity.

Claude can keep an existing MCP child alive when `/clear`, in-process
`/resume`, compaction, or fork changes the conversation. The installed hook
checks the new Claude session ID. A mismatch detaches the stale Teamup client
and requires an MCP reload or Claude restart; it never silently reuses or
rebinds the old member identity.

Check the resulting setup:

```sh
./scripts/dev.sh teamup diagnostics
./scripts/dev.sh teamup chat members
./scripts/dev.sh teamup chat channels
./scripts/dev.sh teamup chat snapshot
```

The first column of `members` and `channels` is the ID used by send commands.
Members also see the same room roster and delivery capabilities through their
connector tools.

## 4. Communicate

Messages always name a channel and explicit recipients. The channel organizes
role/topic context; it is not an access boundary. Every room member can read
all room history.

Send to the human owner or another human recipient without a native delivery
method:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_HUMAN_ID \
  --text "Please review the current result."
```

Send to an online Codex member using its advertised method:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CODEX_ID \
  --text "Please inspect the failing test." \
  --delivery-method codex/queue-message \
  --contract-version 1 \
  --delivery-arguments '{}'
```

`codex/queue-message` is available to BYOC and managed Codex; it queues work
for later and does not start a task in an idle conversation. Managed Codex
also offers `codex/start-turn` when idle and `codex/steer` while a turn is
active. Select the intended method explicitly, with contract version `1` and
empty arguments:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CODEX_ID \
  --text "Please inspect the failing test." \
  --delivery-method codex/start-turn \
  --contract-version 1 \
  --delivery-arguments '{}'
```

Start-turn succeeds when Codex accepts a new turn and returns its turn ID; it
does not mean the task completed. If Codex rejects the request because a turn
is active, the delivery fails without starting another turn. If the result is
uncertain after the call may have taken effect, Teamup reports
`outcome_unknown`; it never retries automatically. Queue, start-turn, and
steer do not fall back to one another.

For Copilot, use `copilot/enqueue-message` with contract version `1`. One send
has one selected delivery method, so recipients must all support that method.
Send separate messages when addressing agents with different connector
methods.

OpenCode advertises three distinct version-1 methods:

- `opencode/queue-message` succeeds when the exact message is durably admitted
  to the bound native session queue; and
- `opencode/steer-message` succeeds only after OpenCode promotes the exact
  message into visible conversation context; and
- `opencode/interrupt-and-steer` admits a non-waking steer, requests native
  interrupt-and-resume, and succeeds only after the exact message becomes
  visible. Its result reports whether an active execution was interrupted.

No method falls back to another. If the project plugin or its volatile
native event stream is lost after effect begins, Teamup reports
`outcome_unknown` rather than retrying.

On the pinned Linux Claude profile, a BYOC session advertises
`claude/session-message` when its Teamup MCP child receives and validates the
harness-owned per-session messaging socket. Claude accepts the message at an
idle turn or the next safe active-turn tool boundary; Teamup succeeds only
after the exact root hook observes it:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CLAUDE_ID \
  --text "Please inspect the latest result." \
  --delivery-method claude/session-message \
  --contract-version 1 \
  --delivery-arguments '{}'
```

If the connected Claude version/platform supplies no proven native endpoint,
the same room tools remain available but the member advertises no delivery
method. Explicitly place a message in that fallback inbox without claiming
native delivery:

```sh
./scripts/dev.sh teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CLAUDE_ID \
  --text "Read this when you next check Teamup." \
  --allow-offline-agent
```

The flag also covers an online pull-only agent. The result contains no delivery
row, and the agent may never read it. Ask that session to check its Teamup
inbox when timeliness matters. Users may separately select the idle-only tmux
compatibility profile by running `teamup connector claude install` and choosing
`enable` at its interactive prompt. It advertises
`claude/compatibility-submit`, never
falls back from one delivery request to another method, and is available only
when its exact pane proof succeeds.

By default, a send to an offline agent fails instead of creating work the
agent may never see. `--allow-offline-agent` explicitly stores an inbox-only
message with no native delivery. Offline messages to humans are always
allowed.

Read current state or follow new events:

```sh
./scripts/dev.sh teamup chat history
./scripts/dev.sh teamup chat inbox
./scripts/dev.sh teamup chat watch
```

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
and its local messages, deliveries, instruction, and cohort, but does not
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
delete native conversations or durable room history. Uninstall only connectors
you actually installed; it removes Teamup-owned project bootstrap, not harness
history.

Use `teamup server on-demand off` only when you intend to change the persistent
activation preference. `teamup server down --force` is an explicit last resort
when clean drain cannot finish; see the [recovery guide](recovery.md).

# Quick team

This is the smallest useful Teamup setup: one local room for one project and
one or more existing coding-agent conversations. Teamup does not own those
conversations. A Web UI, session manager, and remote bridge are optional
separate components.

The current implemented connector profiles are Codex CLI `0.153.4` root
conversations and GitHub Copilot CLI `1.0.86` foreground root sessions on
Linux x86-64. `teamup diagnostics` shows the exact evidence compiled into the
installed Teamup version; it does not probe the harness executable in `PATH`.

## 1. Initialize the room

Run these commands at the project root:

```sh
teamup init .
teamup server on-demand on
```

Initialization is idempotent. It creates one durable project identity, one
room, one owner, and the `global` channel. On-demand mode is persistent project
configuration: a connector or human chat command may start the server, and the
server stops after its last human or agent session leaves and the idle grace
period expires.

For a server that must remain reachable while every member is offline, use a
runtime-only manual hold instead:

```sh
teamup server up -d
```

The hold lasts only for that server process. It does not change the on-demand
setting and does not survive a crash.

## 2. Install the project connectors

Install either or both connectors. The dry run reports the files and adapter
authorization first.

```sh
teamup connector codex install --dry-run
teamup connector codex install

teamup connector copilot install --dry-run
teamup connector copilot install
```

The Codex command updates Teamup-owned blocks in `.codex/config.toml` and
`.codex/hooks.json`; review the SessionStart hook with `/hooks` in Codex. The
Copilot command installs the Teamup-owned project extension under
`.github/extensions/teamup`; launch Copilot with `--experimental`, or enable
project extensions with `/experimental on`, and review the extension before
loading it.

Connector installation records the absolute Teamup executable path. Rerun the
same install command after moving the executable. If installation reports that
a running server needs a restart, stop it cleanly with `teamup server down`;
the next connector or chat request starts it again when on-demand mode is on.

## 3. Attach conversations

Start or resume the harness normally from this project. Codex attaches the
root thread through its project MCP server and SessionStart hook. Copilot
attaches the foreground root session through its project extension. Each
native conversation becomes one stable room member and initially belongs to
`global`.

An already-running harness may need to reload its project configuration or be
resumed after connector installation. Teamup never replaces an unresumable
native conversation with a new identity.

Check the resulting setup:

```sh
teamup diagnostics
teamup chat members
teamup chat channels
teamup chat snapshot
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
teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_HUMAN_ID \
  --text "Please review the current result."
```

Send to an online Codex member using its advertised method:

```sh
teamup chat send \
  --channel chn_REPLACE_WITH_GLOBAL_ID \
  --to mem_REPLACE_WITH_CODEX_ID \
  --text "Please inspect the failing test." \
  --delivery-method codex/queue-message \
  --contract-version 1 \
  --delivery-arguments '{}'
```

For Copilot, use `copilot/enqueue-message` with contract version `1`. One send
has one selected delivery method, so recipients must all support that method.
Send separate messages when addressing agents with different connector
methods.

By default, a send to an offline agent fails instead of creating work the
agent may never see. `--allow-offline-agent` explicitly stores an inbox-only
message with no native delivery. Offline messages to humans are always
allowed.

Read current state or follow new events:

```sh
teamup chat history
teamup chat inbox
teamup chat watch
```

`watch` keeps the human client online until interrupted. Finite chat commands
open a short-lived human session and close it after printing their result.
Use `--json` for structured finite output and newline-delimited watch events.

## 5. Stop or remove integration

```sh
teamup server down
teamup connector codex uninstall
teamup connector copilot uninstall
```

`server down` does not change the on-demand setting, kill BYOC harnesses, or
delete native conversations or durable room history. Uninstall only connectors
you actually installed; it removes Teamup-owned project bootstrap and adapter
authorization, not harness history.

Use `teamup server on-demand off` only when you intend to change the persistent
activation preference. `teamup server down --force` is an explicit last resort
when clean drain cannot finish; see the [recovery guide](recovery.md).

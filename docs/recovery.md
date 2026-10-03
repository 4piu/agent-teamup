# Recovery and troubleshooting

Teamup's local server is disposable; the room database and harness-native
conversations are not. Ordinary server recovery therefore starts a replacement
process and reconnects clients. It does not restore files, create a replacement
conversation, or kill a bring-your-own-chat (BYOC) harness.

The examples below use the installed `teamup` command. When running from a
source checkout, use `./scripts/dev.sh teamup` in its place.

## Inspect without changing state

Run these commands from the affected project:

```sh
teamup diagnostics
teamup server status
teamup server status --json
```

`diagnostics` is bounded, redacted, and read-only. It reports the project,
build, tested connector profiles, and project connector install state without
starting or contacting the server.

The project identity binding is `.teamup/project.json`; the directory is
ignored by Git through `.teamup/.gitignore`. If the binding is missing, do not
immediately run `teamup init`: that creates a new identity and will not locate
the prior room. Restore the original binding from a local backup or recover its
project ID from trusted diagnostics/support evidence before making changes.

## Recover a stopped or crashed server

With on-demand activation enabled:

```sh
teamup server ensure
```

`ensure` locks the project lifecycle, rejects incompatible live servers,
reconciles stale runtime metadata, and starts at most one replacement. If
on-demand activation is disabled, start an intentional manual hold instead:

```sh
teamup server up -d
```

A restart preserves members, channels, instructions, messages, inbox cursors,
and terminal delivery records. Live presence begins offline and old logical
session handles are invalid. Connectors open fresh logical sessions for the
same native subject; retry a Teamup tool from the harness, or reload/resume the
harness if it has not reconnected.

Messages addressed while an agent is offline or paused remain in its durable
pending queue. A safe resume delivers the whole timestamped backlog, in order.
To discard Teamup-held pending input while retaining room history, run
`teamup chat clear-queue --recipient MEMBER_ID` and confirm the action. This
does not retract input already executing or accepted by the native harness.

The server does not own BYOC harness liveness. If a pinned native conversation
cannot be resumed, that must be reported as a failure; do not silently attach a
new conversation under the old member identity.

With [session manager](plugins.md#session-manager) enabled, a restarted manager
checks saved native process identity and owned-process-group evidence. When it
can verify the prior controller and group are gone, it releases that
controller's ownership. Teamup does not automatically resume previously
running workers. Inspect the binding, then explicitly resume its same recorded
native conversation:

```sh
teamup worker list
teamup worker show BINDING --json
teamup worker resume BINDING --yes
```

A still-running process or group, or unreadable process evidence, keeps the
worker unavailable; `show --json` includes the reason. If process identity
was not saved before a crash (including some Claude resume-startup failures),
the manager cannot establish that the old writer is gone and exact reacquire
may remain unavailable. Recovery does not create a replacement conversation
or replay an uncertain task. If its result is uncertain, inspect the worker
and native conversation before sending new work.

## Stop deliberately

```sh
teamup server down
```

A normal stop drains work and terminates only Teamup-started service plugin
processes. BYOC harnesses and their native histories remain outside the server
lifecycle. `down` leaves the persisted on-demand setting unchanged.

Use this only after reviewing the consequence of unfinished effectful work:

```sh
teamup server down --force
```

Once native execution may have begun, a lost connector or forced shutdown
cannot prove that no effect occurred. Such a delivery becomes
`outcome_unknown`, not `failed`. Teamup v1 intentionally forbids redelivery of
that same message/recipient after `outcome_unknown`; inspect the harness-side
result before deciding whether to send a new instruction.

## Diagnose connector bootstrap

```sh
teamup diagnostics
teamup connector claude install --dry-run
teamup connector codex install --dry-run
teamup connector copilot install --dry-run
teamup connector opencode install --dry-run
```

An `invalid` install state means the project files are incomplete, malformed,
or conflict with non-Teamup configuration. Inspect them before changing
anything. A missing connector launcher is repaired by rerunning the applicable
install command. The installed project connector records its intended room ID.
If its working directory now discovers a different room, reinstall the
connector for the intended room. Follow any server restart notice printed by
the command.

Teamup does not reject a harness solely because its version differs from a
tested profile. Compare the version you run with the tested profiles printed
by `diagnostics` when investigating a compatibility problem.

The Claude command checks the ownership-marked Teamup entry in `.mcp.json`,
the Teamup-owned SessionStart identity-check hook in
`.claude/settings.json`. Partial, conflicting, malformed, or unsafe entries
produce `invalid`. A running Claude session may need an MCP reload or restart
after repair.

The OpenCode command checks the checksummed Teamup-owned
`.opencode/plugins/teamup.js` file. A foreign or modified file at that exact
path is never overwritten or removed. Reload or restart an already-running
OpenCode project location after repair. If a managed launcher opens the wrong
project on OpenCode `2.0.10`, verify that both its process working directory
and `PWD` name the intended project.

An attached OpenCode root session owns one child Teamup bridge. Deleting the
native session or unloading the project plugin closes that bridge and makes the
member offline; a later exact-session prompt or Teamup tool may reconnect the
same member. If the OpenCode event stream fails, the connector stops its
bridges instead of continuing to advertise an unprovable steer receipt. Reload
the project location after checking OpenCode logs. A queue, steer, or
interrupt-and-steer delivery that had crossed its native effect fence remains
`outcome_unknown` and is not automatically retried.

## Project-local state and unsupported formats

The current room database is `.teamup/data/room.sqlite3`. The selected
executable and its exact pin are `.teamup/bin/teamup-core` and
`.teamup/toolchain.json`. There is no automatic migration or pre-migration
snapshot restore path. If the selected executable rejects a schema, pin, or
project identity, stop and preserve the entire `.teamup` directory for
diagnosis. Do not reinitialize the project or substitute another room database
to bypass the failure.

The current source build may reject a room database created by an earlier
development build because the recorded migration checksum changed, even
though the database tables did not. Teamup will not reset or migrate it
automatically. Preserve `.teamup` and any copy of the earlier core for
diagnosis; run `destroy` only if you intend to discard that project's Teamup
state.

For intentional complete removal, run `teamup destroy --dry-run` first.
`destroy` verifies owned connector entries, stops the server through its
normal shutdown, and removes Teamup project state after confirmation. It does
not remove native harness conversations.

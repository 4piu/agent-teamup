# Recovery and troubleshooting

Teamup's local server is disposable; the room database and harness-native
conversations are not. Ordinary server recovery therefore starts a replacement
process and reconnects clients. It does not restore files, create a replacement
conversation, or kill a bring-your-own-chat (BYOC) harness.

## Inspect without changing state

Run these commands from the affected project:

```sh
teamup diagnostics
teamup server status
teamup server status --json
```

`diagnostics` is bounded, redacted, and read-only. It reports the project,
build, exact tested connector profiles, project bootstrap state, and adapter
authorization without starting or contacting the server.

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

The server does not own BYOC harness liveness. If a pinned native conversation
cannot be resumed, that must be reported as a failure; do not silently attach a
new conversation under the old member identity.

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
anything. A moved Teamup executable is repaired by rerunning the applicable
install command, which refreshes its recorded absolute path. If authorization
changes while the server is running, follow the command's restart notice.

Teamup does not probe arbitrary installed harness versions. Compare the
harness version you run with the exact supported profile printed by
`diagnostics`.

The Claude command checks the ownership-marked Teamup entry in `.mcp.json`,
the Teamup-owned SessionStart identity-check hook in
`.claude/settings.json`, and the shared adapter authorization used by both
BYOC and managed profiles. Partial, conflicting, malformed, or unsafe entries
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

## Restore a pre-migration database snapshot

Do not use this procedure for an ordinary crash. It is only for a failed or
unwanted schema migration when the retained
`room.sqlite3.pre-migration.bak` file exists.

The snapshot is a validated, transactionally consistent copy made immediately
before the most recent migration batch. Restoring it discards every room
change made after that point. Stop the server and preserve the current database
for diagnosis before copying the snapshot:

```sh
teamup server down
teamup server status
```

Confirm that status is `not_running`. Obtain the project ID from
`teamup diagnostics`, then set it explicitly below:

```sh
PROJECT_ID=prj_REPLACE_WITH_PROJECT_ID
TEAMUP_DATA_ROOT=${XDG_DATA_HOME:-"$HOME/.local/share"}
DB_DIR="$TEAMUP_DATA_ROOT/teamup/projects/$PROJECT_ID"
RECOVERY_DIR="$DB_DIR/recovery-$(date -u +%Y%m%dT%H%M%SZ)"

test -f "$DB_DIR/room.sqlite3.pre-migration.bak"
mkdir -m 700 -- "$RECOVERY_DIR"

for name in room.sqlite3 room.sqlite3-wal room.sqlite3-shm; do
  if test -e "$DB_DIR/$name"; then
    mv -- "$DB_DIR/$name" "$RECOVERY_DIR/$name"
  fi
done

cp -- "$DB_DIR/room.sqlite3.pre-migration.bak" "$DB_DIR/room.sqlite3"
chmod 600 "$DB_DIR/room.sqlite3"
```

Keep the recovery directory and retained snapshot until the restored room has
been verified. Start the project with a Teamup executable compatible with the
snapshot's migration level. Starting the newer executable that caused the
problem may immediately retry the same migration.

```sh
teamup server up -d
teamup chat snapshot
teamup chat history
```

If verification fails, stop and preserve all files. Do not run `teamup init`
to manufacture a new project identity, delete the database, or copy another
project's database into this project. Teamup verifies the durable project ID
and fails closed on mismatches, newer schemas, changed migration checksums, and
corruption.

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

On-demand and detached starts run the room server independently of the
activating terminal's process group, from the resolved project root. Closing
or signalling that launcher does not stop the shared background server.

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

With [session manager](plugins.md#session-manager) enabled, an unexpected
server or manager loss can automatically reacquire an established running
worker. The manager first checks the saved native process identity and
owned-process-group evidence, confirms the old writer is gone, and verifies
that the same enabled service still has authority to run it. It then reacquires
the exact recorded native conversation and restores the same room member. This
does not create a replacement conversation or repeat an uncertain task.

A disposable live check with Codex CLI `0.160.0` verified automatic recovery
after killing the exact session-manager process: the old native process group
was absent, and the same binding, room member, and native conversation were
reacquired without explicit Resume. It also verified that three messages
queued while paused were delivered as one native backlog input, with the
original texts, IDs, and timestamps. Separate real-core process-fixture checks
cover automatic recovery races. These checks do not establish recovery after a
core crash or behavior at large backlog sizes.

A separate live Web UI check with Codex CLI `0.160.0` paused a busy managed
worker, kept a later message queued behind the Pause fence, then stopped the
native task. Codex confirmed the matching task was interrupted; its process
exited and the controller released into paused state while preserving the same
binding, room member, and native conversation. The exact disposable native
session was deleted after the check.

Automatic recovery is suppressed by deliberate actions: `worker pause`,
`server down` (including `--force`), and disabling the session-manager service.
After the deliberate stop or pause is resolved, explicitly resume the paused
or released binding to reacquire its same native conversation. Resume does not
replay an interrupted turn. A missing process record, a surviving or
unobservable process group, or an exact-conversation reacquire failure leaves
the worker unavailable for inspection. The manager makes at most one
automatic attempt for a lost acquisition; it does not keep retrying or
substitute another conversation. Inspect the binding and, if appropriate,
explicitly resume it:

```sh
teamup worker list
teamup worker show BINDING --json
teamup worker resume BINDING --yes
```

A still-running process or group, or unreadable process evidence, keeps the
worker unavailable; `show --json` includes the reason. If process identity
was not saved before a crash (including some Claude resume-startup failures),
the manager cannot establish that the old writer is gone and will not take
over. A failed or uncertain automatic attempt also remains visible rather than
being repeated in the background. Explicit Resume targets the same native ID;
if its result is uncertain, inspect the worker and native conversation before
sending new work.

A failed Pause keeps new native deliveries blocked while the manager retries
safe cleanup. If the controller is alive, its current task may finish; Pause
does not interrupt it. If the controller was lost, cleanup waits for verified
process termination and ownership release. Once cleanup succeeds, the worker
becomes `paused`; explicitly Resume it to reopen the same conversation. An
uncertain earlier Resume remains uncertain even after cleanup. Unverifiable
process evidence or unfinished connector cleanup leaves the worker unavailable
rather than starting another controller.

An enabled service that loses its heartbeat is stopped and restarted under the
server's existing bounded retry policy, after its old process exits. Disable or
server shutdown cancels that recovery. Inspect `teamup plugin status` if the
service remains unavailable after repeated failures.

For managed Copilot and the experimental ACP controllers, ending a caller's
wait does not end the submitted task. Healthy release waits also leave native
work running. The controller keeps its original response listener; a later
native result can settle task liveness without changing an earlier uncertain
delivery into success. After manager restart, the original live request/result
association cannot be recovered, and uncertain input is not replayed.

An internal ACP cancellation request waits for the original task's native
terminal response. If confirmation does not arrive within the default
ten-second grace, or communication fails, Teamup stops its owned controller
and verifies its process group before handing back ownership. The grace is an
engineering cleanup budget, not a native latency guarantee or a duration limit
on healthy tasks. Verified exit leaves the worker offline and does not prove
native cancellation or undo tool effects. If cleanup cannot be verified,
Teamup retains its handles and ownership evidence and reports the cause in
worker inspection or the initiating operation's result, as applicable. Inspect
the worker and native conversation before taking further action. These paths
have model-free transport/process coverage. Disposable Copilot CLI `1.0.86`
checks observed the exact shell child stop after either internal Cancel or a
supplied task deadline, while preserving the native `end_turn` result and
allowing a normal next turn on the same conversation. They did not establish
native `cancelled` acknowledgement or live cleanup after unconfirmed cancellation;
[public ACP Stop task support remains unavailable](harness-support.md).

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

If the server process is verified as belonging to this project but no longer
answers its health check, ordinary `down` refuses to act. Explicit `--force`
can terminate that exact recorded PID/start identity. Teamup still refuses to
signal a stale or mismatched process or a responding server whose identity
conflicts with the project descriptor.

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

After you move a project, `diagnostics` reports the Codex connector as
`invalid` because its launch directory still names the old location. Rerun
`teamup connector codex install` in the new location, then reload Codex's MCP
servers. Room and conversation identity do not change. A copied or
version-controlled Codex entry still points at the project it was installed
in and can attach there while that directory exists; reinstall it in each copy.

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

The current room database is `.teamup/data/room.sqlite3`. The session
manager's project-local database (by default
`.teamup/plugin-config/teamup.session-manager/active/session-manager.sqlite3`)
keeps private binding and recovery state in schema version 9. Older manager
databases are rejected without migration; preserve that file when diagnosing
a manager startup failure. The selected executable and its exact pin are
`.teamup/bin/teamup-core` and
`.teamup/toolchain.json`. There is no automatic migration or pre-migration
snapshot restore path. If the selected executable rejects a schema, pin, or
project identity, stop and preserve the entire `.teamup` directory for
diagnosis. Do not reinitialize the project or substitute another room database
to bypass the failure.

Plugin publication ownership is stored in `.teamup/plugin-bundles.json` format
version 2. Older ownership ledgers are rejected without migration or reset.
Preserve the ledger and any reported partial path: interrupted-install cleanup
removes only exact verified bytes and deliberately retains changed or truncated
files for diagnosis.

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

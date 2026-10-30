# Recovery and troubleshooting

Changelog: 2026-10-30 — P5-2 replaces acknowledgments and notices with Seen,
reply receipts and private Teamup mail.

Server processes can be replaced; room history and harness conversations
must be preserved. Recovery reconnects the same identities, never silently
creates a replacement conversation or kills a BYOC harness.

Run these commands from the affected workspace. In a source checkout,
run the same installed `teamup` command.

## Inspect without changing state

```sh
teamup diagnostics
teamup server status --json
```

Use `server status` without `--json` for a human-readable result.
Diagnostics is bounded, redacted and read-only: it describes the build,
local room and connector installation without starting/contacting the server.

The room identity is in `.teamup/project.json`. If it is missing, do not run
`init` to fix it: that creates a new identity. Preserve `.teamup` and restore
the original binding from backup; do not guess an identity. The directory is
ignored by Git through `.teamup/.gitignore`.

## Recover a stopped or crashed server

If on-demand startup is enabled:

```sh
teamup server ensure
```

`teamup server ensure` also records one use, so the server starts its normal
idle timeout rather than the 30-second grace for an unused server.

If disabled, or the server must stay up whether or not anything uses it:

```sh
teamup server up -d
```

Startup serializes lifecycle changes, reconciles stale runtime records and
starts at most one replacement. An incompatible live server is rejected.
Background starts run independently of the launching terminal's process
group, from the resolved workspace; closing that launcher does not stop them.
A manual hold lasts only for that process and does not alter on-demand config.

Room members, channels, instructions, messages, inbox cursors and terminal
delivery records survive restart. Presence starts offline and old client
session handles become invalid. Retry a Teamup tool, or reload/resume a
harness that has not reconnected. It should reconnect the same conversation.

Messages to an offline or paused member stay unseen in its inbox until whole
content is presented or Seen is reported explicitly. `teamup chat show
MESSAGE_ID` reports each recipient's Seen and reply state. Seen does not mean
the work is complete. At an unanswered agent deadline the room stores exactly
one private Teamup message: a reminder for a recipient that can act, or an
explanation to the sender otherwise. Restart reconciles due deadlines; receipt
state and the corresponding mail commit together. A later reply records
Replied without deleting that earlier mail.

### Managed workers

With [session manager](plugins.md#session-manager) enabled, unexpected server
or manager loss can automatically reacquire an established running worker.
Recovery requires saved process identity, verified absence of the old owned
writer/group, and the same enabled service. It targets the exact recorded
conversation and member, never repeats an uncertain task or substitutes a chat.
Native verification covers **Codex manager-process loss, not a core crash**;
see [verification evidence](harness-support.md#verification-evidence).

Inspect a worker that remains unavailable:

```sh
teamup worker list
teamup worker show BINDING --json
teamup worker resume BINDING --yes
```

Use Resume only after inspecting its reason and native conversation. Recovery
makes at most one automatic attempt per lost acquisition. A missing record,
surviving/unobservable group or failed/uncertain exact reacquire leaves the
worker unavailable; it is not silently retried. Some Claude resume-startup
failures have no saved process identity, so takeover cannot prove old-writer
absence. Explicit Resume targets the same native ID and does not replay an
interrupted turn. If uncertain, inspect before sending more work.

Deliberate Pause, `server down` (including `--force`) and session-manager
disable suppress automatic reacquisition. After resolving the deliberate
stop, explicitly Resume the paused/released binding.

A failed Pause keeps new delivery blocked while safe cleanup is retried.
Pause does not interrupt a live task: it may finish while release is pending.
A lost controller requires verified termination and ownership release. On
successful cleanup the worker becomes `paused`; Resume reopens the same
conversation. Earlier uncertain Resume results stay uncertain, and unfinished
connector cleanup or unverifiable process evidence blocks another controller.

For Codex, Stop task while `pausing` is separate from Pause. Success means
the exact turn was interrupted; commands it started may continue until
release completes. Wait for `paused` before treating release as complete.
Survivors of a killed/crashed harness are a harness-owned limitation; proof
that Teamup's controller group exited is not proof every descendant exited.

Enabled services that lose their heartbeat are stopped/restarted with bounded
retries, after the previous process exits. Disable or server shutdown cancels
this recovery. Use `teamup plugin status` for an unavailable service.

### ACP task cleanup

For managed Copilot and experimental ACP controllers, ending a caller's wait
or timing out a healthy release wait does not end the native task. The
controller retains the original response listener. A late result can settle
liveness without converting an earlier uncertain delivery into success.
Manager restart cannot recover that live request/result association, and
uncertain input is not replayed.

Internal cancellation waits for the original task's terminal response. If
confirmation is missing after the default ten-second cleanup grace, or
communication fails, Teamup stops its owned controller and verifies the group
before handing back ownership. This grace is an engineering cleanup budget,
not a native latency guarantee or healthy-task duration limit. Verified exit
leaves the worker offline; it does not prove native cancellation or undo effects.

Failed cleanup retains handles/ownership evidence and reports the cause in
worker inspection or the initiating result. Inspect before further action.
These paths have model-free process/transport tests. Copilot live tests saw
the owned child stop but returned `end_turn`, not cancellation acknowledgement;
live unconfirmed-cancellation escalation remains unverified.
[Public ACP Pause/Stop task remain unavailable](harness-support.md).

## Back up the room

`teamup backup [--to <dir>]` writes a consistent copy of the room's state.

A backup includes the databases of hosts running on this machine. A remote host is backed up by its own means.

## Stop deliberately

```sh
teamup server down
```

Normal stop drains work and stops Teamup-started services, not BYOC harnesses
or their histories. It leaves the on-demand preference unchanged.

If unfinished effectful work cannot drain, review that consequence before:

```sh
teamup server down --force
```

Ordinary down refuses an unresponsive process. Force may terminate only its
verified recorded PID/start identity; a stale/mismatched process or responding
server with conflicting room identity is never signalled.

After native work may have begun, disconnection or forced shutdown cannot
prove no effects: delivery becomes `outcome_unknown`, not `failed`. Inspect
the native result before choosing whether to send a new instruction.

## Diagnose connector bootstrap

```sh
teamup diagnostics
teamup connector claude install --dry-run
teamup connector codex install --dry-run
teamup connector copilot install --dry-run
teamup connector opencode install --dry-run
```

`invalid` means incomplete, malformed, unsafe or conflicting project files.
Inspect first. Rerun the applicable install command to repair a missing
launcher. Entries record the intended room ID; if their working directory
discovers another room, reinstall for the intended room. Follow any server
restart notice printed by the command.

After upgrading Teamup, rerun each installed connector's install, then reload
or resume its harness. Old generated tools/hooks need regeneration; a connector
still offering a removed tool needs reinstall/reload. This does not authorize
overwriting unrelated harness configuration.

### After a core upgrade: reconnect earlier sessions

A BYOC session's connector (`teamup-core connector ... mcp`) keeps running
across a server upgrade with its old code in memory. After a core upgrade,
**every BYOC session started earlier must reconnect its Teamup MCP server**
(Claude Code: `/mcp`, then reconnect `teamup`; Codex: restart the session).
Managed workers are restarted with the new build by the session manager.

What an old connector can show:

- It can't run new code, so it reports no build and gets no notice. It may
  refuse a value the server now accepts, or send a value the server refuses.
  The server's refusal for a priority outside `urgent`, `normal` and `low`
  says to reconnect the MCP server if you didn't choose that value.
- The installer lists such processes. After an upgrade, `teamup install` (and
  the source-checkout installer) prints each external connector process of the project's core that started
  before the upgrade (by process start time), with its PID, and the
  reconnect step. It lists, and never stops, them. Managed routes (they carry
  `--binding-id` or `--driver-socket`, or run as `hold --session-id`) aren't
  listed; Amp and Pi BYOC connectors (`hold --thread-id`) are. A process may also have
  exited between the listing and your reading it.

A connector installed from the current build reports its build when it
attaches. The server compares it with its own and shows `same`, `different`
or `unknown` for the member's current session. `different` means both builds
are clean, known and unequal; it doesn't say which is older. `unknown` means
no report (an old connector), a dirty or unstamped development build, or an
unknown revision. The Web UI flags only `different`, and the next tool result
of that session carries one notice to reconnect. A new attach resets it.

- **Codex after a move:** diagnostics reports `invalid` when the recorded
  launch directory names the old location. Run `teamup connector codex install`
  in the new location and reload MCP servers. Identity is unchanged. A copied
  or committed entry can still attach to its old room while that location
  exists: reinstall for every copy. The room-ID check does not prove the
  current thread's workspace.
- **Claude:** checks cover the ownership-marked `.mcp.json` entry and owned
  identity/lifecycle hooks in `.claude/settings.json`, including PreToolUse.
  Partial/conflicting/unsafe entries are invalid. Reload MCP or restart after
  repair. Continued Stop hooks can still cause false idle before a tool or
  throughout a text-only continuation; [activity is best effort](harness-support.md#existing-chats-and-activity).
- **OpenCode:** a foreign/modified checksummed `.opencode/plugins/teamup.js`
  is never overwritten or removed. Reload/restart after repair. For a managed
  launcher opening the wrong project on `2.0.10`, check both working directory
  and `PWD`. Each attached root session owns a child bridge: native deletion
  or plugin unload closes it; an exact-session prompt/tool can reconnect.
  Lost event streams stop bridges rather than claim unprovable steering.
  Check OpenCode logs and reload. Delivery already past its native-effect
  boundary stays `outcome_unknown` and is not automatically retried.

A version different from a tested profile is not rejected just for its number.
Compare versions in diagnostics only when investigating encountered problems.

### Optional wake traces

For a missing wake-up investigation, set `TEAMUP_WAKE_TRACE=1` in the
environment that launches the server, and for a BYOC agent also in the one
that launches its connector. It is off by default and requires those
processes to be started with the setting; it does not enable tracing in an
already running process. For example, during an explicitly planned server
restart:

```sh
TEAMUP_WAKE_TRACE=1 teamup server up -d
```

The server passes the setting to the session manager, and through it to the
connectors of managed Codex and Claude workers once they are next started.
Records are JSON lines:

| Process | Where the lines go |
| --- | --- |
| Server | `.teamup/logs/server.stderr.log` |
| Session manager (managed Claude controller and driver) | `.teamup/logs/plugins/teamup.session-manager.stderr.log` |
| Connector | the harness's MCP server stderr log (BYOC: the harness's own stderr) |

Records distinguish:

- server emission, coalescing and empty settlement;
- connector receipt, deferral, and drops of not-current or empty hints;
- a native queue, start or steer attempt and its result;
- for managed Claude, the driver admitting or refusing a wake-up and the
  controller's stream failing.

Counts are from the hint, not a later mailbox read. Records include routing
IDs, not message bodies or sender labels. An attempt or result is not proof
that an agent read or acted on a message.

Deferral is recorded once per pending hint, not every activity poll. Output
grows with wake decisions; this switch adds no retention or rotation policy.
The server log is replaced on the next server start. The plugin log keeps
64 KiB plus one previous file, so a long trace pushes its oldest records out
(see [plugins](plugins.md)). The harness controls connector log retention. Save relevant logs before
restarting. Tracing cannot reconstruct an incident that happened while it was
disabled. Unset the variable in the launch environments when the
investigation is complete.

Enable connector tracing only when the harness drains its stderr: a blocked
stderr pipe can stall the wake loop. Claude Code and Codex drain MCP server
stderr. The server also writes synchronously.

## Project-local state and unsupported formats

| State | Location |
| --- | --- |
| Room identity | `.teamup/project.json` |
| Messages and room state | `.teamup/data/room.sqlite3` |
| Managed binding/recovery state (default) | `.teamup/plugin-config/teamup.session-manager/active/session-manager.sqlite3` |
| Selected core and pin | `.teamup/bin/teamup-core`, `.teamup/toolchain.json` |
| Plugin publication ownership | `.teamup/plugin-bundles.json` |
| Web UI trusted browsers | `.teamup/plugin-config/teamup.webui/active/trusted-clients.json` |

There is no automatic migration or pre-migration snapshot restore path.
Older manager databases (current schema 9) and plugin ledgers (current format
2) are rejected, not reset. Preserve the reported file/partial path: interrupted
installation cleans only verified owned bytes, and may retain changed or
truncated files for diagnosis.

A previous development room DB may also be rejected because a recorded
migration checksum changed, even with unchanged tables. Preserve all of
`.teamup` and the earlier core if available. Do not reinitialize or swap
databases to bypass schema, pin or identity errors.

### Web UI pairing and trusted browsers

Each browser tab has its own room connection. Different tabs coexist and keep
you online while any connection remains live. An ordinary reload keeps that
tab's ID; duplicating a tab copies it and the room replaces the older
connection. The older page shows `This tab was replaced by a newer one.` Its
**Reload** action clears the copied tab ID before reloading, so both pages can
then remain connected. No message or room history is removed by replacement.

Revoking a trusted browser closes all of that browser's tab connections. Its
next request shows the trust screen; other trusted browsers keep working.
A replaced connection remains recognizable for one `connection_timeout_ms`;
after its ended bearer state is purged, its handle is unknown. Unreferenced
ended session rows are also cleaned up; history that refers to a session is
retained. Startup removes already-ended, unreferenced rows before serving.


- "Web UI already running for this project": another `teamup webui` holds
  the project. Stop it, or use its address; a crashed one releases the lock
  when its process exits.
- "Pairing may have succeeded": the answer to a pairing was lost. Open the
  project address again; if the browser is not trusted, enter the current
  code. An unused entry may remain in Settings → Trusted browsers; revoke it.
- Pairing locked: ten wrong codes were entered in this ten-minute window.
  Pairing reopens at the next scheduled window, not when a successful pair
  replaces the code. The terminal and Settings show the reset time; trusted
  browsers keep working.
- A revoked or expired browser, or one whose cookie was cleared or lost,
  pairs again with the current code. Permanent server trust does not prevent
  browser storage eviction. A new port, public URL or path prefix may also
  require pairing again.
- An unreadable or invalid `trusted-clients.json` stops the Web UI from
  starting; it is never reset. Preserve it for diagnosis. Moving it aside
  forgets every trusted browser, and each must pair again.

For intentional full removal, preview `teamup destroy --dry-run`. Destroy
verifies owned connector entries, stops the server normally and removes local
Teamup state after confirmation. It does not remove native harness conversations.

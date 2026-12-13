# Recover a room

Find out why a room, app connection, or worker stopped and bring it back without replacing its history. Run terminal commands from the affected project.

## Inspect without changing state

1. Check the local project and app setup.

   ```sh
   teamup check
   ```

   It describes the build, room and installed app connections without contacting the server.

2. Check the server.

   ```sh
   teamup status --json
   ```

   This reports the current phase, last use, idle deadline and work in progress. Omit `--json` for a human-readable result.

3. Read `.teamup/logs/server.log` if startup failed.

   The start command and the log show the reason the server could not start.

### Details

The room’s identity is in `.teamup/project.json`. Restore that binding from backup if it is missing. Running init would create a new room. Keep `.teamup` out of Git and protect it from commands such as `git clean -fdx`.

The installed manager selects the core recorded for this project. An invalid or missing selection is an error, even when a different project has a working core.

## Recover a stopped or crashed server

1. Start the room on demand if configured.

   ```sh
   teamup server ensure
   ```

   This starts the room and records one use.

2. Use a manual start instead when on-demand startup is off or the room must stay up.

   ```sh
   teamup start
   ```

   The hold lasts for this server process. The server can keep running after you close the launching terminal.

3. Retry a Teamup call in the same coding conversation.

   It reconnects as the same member. Reload or resume the app if it has not reconnected.

### Details

A restart preserves members, channels, instructions, messages and receipts. Presence is offline until each client reconnects. Unseen mail waits. Due reply deadlines are reconciled after restart.

With on-demand startup, a send, explicit Web UI action or agent tool call can wake the room. Reads, heartbeats and idle reconnect checks leave it stopped. A live trusted Web UI tab keeps it awake.

An unused on-demand start stops after 30 seconds. Once used, the default idle timeout is ten minutes. The room waits for its active deliveries, service commands, removals or managed workers before stopping itself.

A new setup enables on-demand startup. Rerunning setup keeps your existing preference. Set `on_demand` to `false` only if you want to change the preference across starts. The manual hold does not change it.

An attached app waits when the room is down and checks again after `dormant_probe_interval_ms`, two seconds by default. It resumes as the same member when the room returns. A dismissed member or a member held by another conversation cannot reconnect that way.

## Recover a managed worker

1. Check which workers are available.

   ```sh
   teamup agent list
   ```

   A worker that cannot recover shows a reason.

2. Inspect its last operations.

   ```sh
   teamup agent history MEMBER_ID --json
   ```

   Compare those results with the native conversation before starting it again.

3. Start the worker when the old app is no longer active.

   ```sh
   teamup agent start MEMBER_ID
   ```

   Start targets the same conversation and does not replay an interrupted turn.

### Details

The [Agent manager](plugins.md#session-manager) can recover established workers after an unexpected failure when it can verify the old process has exited. It tries once per lost worker. If identity or ownership is uncertain, inspect the reason before retrying. See [Verification evidence](harness-support.md#verification-evidence) for the cases exercised.

An explicit worker or room stop, or disabling the Agent manager, suppresses crash recovery. A normal shutdown is governed by the configured restart policy. Bring the room and Agent manager back before restarting an unavailable worker.

**Pause room delivery** holds incoming mail without closing the app. **Resume room delivery** lets the app receive mail again. **Stop current task** interrupts work without shutting down the app. An interruption does not establish that every command the app launched exited.

Inspect a service that remains unavailable with `teamup plugin status`. Teamup tries to recover an enabled service after loss, once its old process exits. Disable or stop the room to cancel that recovery.

## Back up the room

1. Run a backup before upgrading or moving a room.

   ```sh
   teamup backup --to BACKUP_DIR
   ```

   Teamup writes a consistent copy. Omit `--to` to use its default destination.

2. Verify the backup is present before changing the original.

### Details

Local service databases are included. Back up services running on remote machines separately. Save the original project binding and retain the earlier core if the upgrade may need it.

## Stop deliberately

1. Stop the server cleanly.

   ```sh
   teamup stop
   ```

   Normal stop drains work and stops services started by Teamup. It preserves room history and leaves user-started chats running.

2. Inspect unfinished work before forcing a stop when the normal drain cannot complete.

   ```sh
   teamup stop --force
   ```

   Teamup can force only the verified room process. It refuses when the recorded process or room identity does not match.

### Details

The next explicit use can start an on-demand room. Heartbeats cannot start it. A forced shutdown can leave an external action’s result unknown. Inspect its effects in the native app before requesting the action again.

## Diagnose an app connection

1. Check the app status with `teamup check`.
2. Preview the repair using the dry run in [Connect your apps](connect-apps.md).
3. Rerun the relevant install command when the preview matches your project.
4. Reload or restart the app as described in [Reconnect after an upgrade](connect-apps.md#reconnect-after-an-upgrade).

### Details

An `invalid` connection can mean missing, unsafe or conflicting files. Inspect them before repairing. The [support matrix](harness-support.md) gives tested versions. A version difference alone does not block a connection.

For a managed OpenCode worker opening the wrong project on 2.0.10, check the working directory and `PWD`. For Codex after a move, reinstall in the new project and reload its MCP servers. A copied entry can still point to the original room.

An app may show a build mismatch after upgrading. A known mismatch means the room and app use different builds. Restart or reconnect the app and retry. An unknown build can come from an older or unstamped binary.

### Trace a delayed delivery

1. Open `.teamup/logs/connectors/<member_id>.trace` for the member.
2. Look for when the app held the message or passed it on.
3. Check `.teamup/logs/connectors/<member_id>.log` or **Recent problems** in the agent’s `status` result for an error.

The trace omits message bodies, prompts and credentials. For a managed worker, compare the delivery ID in the trace and the Agent manager’s service log.

## Change room settings

1. Inspect current settings.

   ```sh
   teamup config show
   ```

   It shows defaults, saved values and running values. A stopped room has no running values. Use `--json` for scripts.

2. Set the value you want, for example a 30-minute idle timeout.

   ```sh
   teamup config set idle_timeout_ms 1800000
   ```

   Start-only settings show their new saved value and take effect on restart.

3. Reload after editing a configuration file by hand.

   ```sh
   teamup config reload
   ```

   Teamup applies the full valid edit. **Nothing applied** means you need to fix the listed problems.

### Details

`teamup config path` prints the configuration directory. It contains `settings.json`, an optional `templates.json`, `plugin.<short-name>.json`, `members/<member-id>.json`, and `instructions/`. An unreloaded hand edit blocks a command from writing over it.

`on_demand`, `idle_timeout_ms` and `event_batch_window_ms` apply on restart. Startup reports unusable settings and otherwise loads the valid ones. A malformed `settings.json` prevents startup.

### Details for advanced settings

Use `teamup config show` to see the allowed values. Room messages and receipts are retained independently of settings for catching up a page or app.

| Setting | What to change |
|---|---|
| `event_batch_window_ms` | Change how long the server groups outgoing event updates. Default 100 ms, range 0–2000. Zero sends updates immediately. |
| `event_retention_ms` and `max_replay_events` | Adjust how far an app or page can catch up before refreshing its whole view. Defaults are seven days and 5000 changes. |
| `idempotency_ttl_ms` | Set how long retrying the same key returns the original result. Default 24 hours. After expiry it is a new request. |
| `service_change_rate_per_s` and `service_change_burst` | Set how many resource changes a plugin can publish. Defaults are 100 per second and 500 per publication. After a rate error, wait for the reported retry time. A publication over the burst limit must be split or the setting raised. |

## Preserve a room with an unsupported format

There is no automatic migration or pre-migration snapshot restore path. Keep the reported files, full `.teamup` directory and prior core. Restore a compatible backup in place of reinitializing or swapping databases by hand.

| State to preserve | Location |
|---|---|
| Room identity | `.teamup/project.json` |
| Room database | `.teamup/data/room.sqlite3` |
| Managed worker state | `.teamup/plugin-config/teamup.session-manager/active/session-manager.sqlite3` |
| Installed core and selection | `.teamup/programs/core/teamup-core` (`teamup-core.exe` on Windows), `.teamup/toolchain.json` |
| Plugin ownership | `.teamup/plugin-bundles.json` |
| Trusted browsers | `.teamup/plugin-config/teamup.webui/active/trusted-clients.json` |

An incompatible database, migration checksum or plugin record is left intact. An interrupted install can retain a changed or truncated partial file. Preserve the path reported by the command for diagnosis.

## Fix Web UI pairing or tabs

| What you see | What to do |
|---|---|
| **This tab was replaced by a newer one.** | Select **Reload** on the older page to give it a new connection. Distinct tabs can coexist. Duplicating a tab copies its identity until you reload through this action. |
| **Web UI already running for this project** | Use the address from the running launcher or stop it before opening another. |
| **Pairing may have succeeded** | Reopen the project address. Enter the current code if asked. Remove an unused entry under **Settings → Access → Trusted browsers**. |
| Pairing locked | Wait for the reset time shown in the terminal or Settings. Already trusted browsers keep working. |
| A revoked, expired or forgotten browser | Pair again with the current code. Clearing cookies or changing the port, public URL, or path can require pairing again. |
| Invalid trusted browser file | Preserve `trusted-clients.json` for diagnosis. Moving it aside forgets every browser. |

An ordinary reload keeps the tab’s identity. Replacing a tab does not erase room history. Revoking a browser disconnects all of that browser’s tabs. The next request opens the trust screen.

## Remove a room intentionally

1. Preview what belongs to this project.

   ```sh
   teamup delete --dry-run
   ```

2. Review the targets before removing the room.

   ```sh
   teamup delete
   ```

   Confirm by typing `yes`. Teamup stops the room and removes its verified local state and app connections. Native conversations stay in the apps.

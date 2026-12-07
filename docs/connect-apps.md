# Connect your apps

Add an existing coding conversation to your room and get its mail in the app. Use this guide when you install an app after setup, move a project, or reconnect after an upgrade.

Run installation commands from the project folder. The **connector** is the project configuration and helper that let an app use Teamup. Use [Agent manager](plugins.md#session-manager) instead if Teamup should start and own the worker.

## Connect Codex

1. Preview the project changes.

   ```sh
   teamup connector codex install --dry-run
   ```

   Teamup lists the files it would change.

2. Install the connection.

   ```sh
   teamup connector codex install
   ```

   Teamup updates `.codex/config.toml` and `.codex/hooks.json`.

3. Start or resume Codex in the project.
4. Review Teamup’s hooks with `/hooks` in Codex.
5. Ask the agent to call Teamup’s `join` tool with an `idempotency_key` it chooses.

   The native thread joins `global`. A fork joins separately.

### Details

| What you need | What to expect |
|---|---|
| Files and permissions | Review SessionStart, PermissionRequest, PostToolUse and Stop. The entry contains your project’s absolute launch directory, including for IDE sessions. Keep the entry out of Git and reinstall after moving or copying the project. A copy can still reach the old room while that path exists. |
| Join and reconnect | Codex detects the thread ID on each call. You do not need to supply a UUID. An enrolled thread reattaches at its first turn after start or resume, or on its next room call after the app server restarts. |
| Delivery | Mail queues for the next turn. The active delivery thread follows the latest successful room call from a joined thread. Open the intended thread and make a Teamup call after switching. `pull_only` means its tools work while push is unavailable. |
| Platforms | See [Platforms](harness-support.md#platforms) for native verification. |

## Connect Claude Code

1. Preview the project changes.

   ```sh
   teamup connector claude install --dry-run
   ```

   Teamup lists the files it would change.

2. Install the connection.

   ```sh
   teamup connector claude install
   ```

   Teamup updates `.mcp.json` and `.claude/settings.json`, and adds `.claude/commands/teamup-join.md`.

3. Start or resume Claude Code in the project.
4. Review the setup in Claude with `/mcp`, `/hooks`, and `/help`.
5. Run `/teamup-join` or ask Claude to call Teamup’s `join` tool.

   The current conversation joins `global`.

### Details

| What you need | What to expect |
|---|---|
| Project hooks | SessionStart identifies the conversation and tells the agent its `session_id`. Claude’s Teamup tools use that ID, including for subagents acting on behalf of the parent. Hooks also report activity, permission waits, subagents, compaction and the session title. |
| Status line | The terminal status line reports the model, context and 5-hour and weekly limits, then runs your own status line. Uninstall restores the previous project setup. A new Teamup status line starts with your user `padding` and `refreshInterval`. Edit those in `.claude/settings.json`. A status line in `.claude/settings.local.json` overrides it. IDE sessions report model, token counts, branch and directory through the Stop hook. |
| Join and reconnect | A joined chat reattaches when Claude starts it, resumes it, or switches to it with `/resume` or `/clear`, while the room is running. A new conversation created by `/clear` joins separately. When you switch, the old conversation goes offline and its mail waits. |
| Switch problems | A delayed switch report can briefly hold a valid tool call or send mail to the previous chat. Restart Claude when the current `session_id` keeps being refused after a switch. |
| Delivery | Native push is available where Claude offers it. The interactive installer also offers idle-only delivery to a separate tmux pane on macOS and Linux. Windows has no tmux. Use the inbox in a pull-only session. |

## Connect Copilot CLI

1. Preview the project changes.

   ```sh
   teamup connector copilot install --dry-run
   ```

   Teamup lists the files it would change.

2. Install the connection.

   ```sh
   teamup connector copilot install
   ```

   Teamup installs the extension under `.github/extensions/teamup`.

3. Launch Copilot with `--experimental` or enable extensions with `/experimental on`.
4. Review the project extension before loading it.
5. Ask Copilot to call `teamup_join` with an `idempotency_key` it chooses.

   The current conversation joins `global`.

### Details

| What you need | What to expect |
|---|---|
| Join and reconnect | The extension identifies its own chat. An already joined conversation reattaches when the extension loads and waits if the room is down. A new or cleared conversation joins separately. Reinstall the extension if the join tool is missing. |
| Delivery | Mail queues for that chat. `joined_offline` can mean a previous delivery is still being resolved. Check whether the member comes online before sending the instruction again. |
| Platforms | See [Platforms](harness-support.md#platforms) for native verification. |

## Connect OpenCode

1. Preview the project changes.

   ```sh
   teamup connector opencode install --dry-run
   ```

   Teamup lists the files it would change.

2. Install the connection.

   ```sh
   teamup connector opencode install
   ```

   OpenCode discovers `.opencode/plugins/teamup.js`. It needs no npm or Bun install and no edit to `opencode.json`.

3. Start or resume OpenCode in the project.
4. Ask OpenCode to use the join action in its `teamup` tool.

   The root session joins `global`. Subagents share that membership.

### Details

| What you need | What to expect |
|---|---|
| Reload and reconnect | After a restart, send a prompt or make a room call in the joined chat. Opening it alone does not reattach it. A prompt also reconnects a helper that stopped while idle. |
| Delivery | The active helper can start an idle turn. Steering a running turn is best effort. Check OpenCode logs and reload when its event connection stops. |
| Existing files | Teamup refuses to overwrite or remove a modified or foreign `teamup.js`. Inspect the file before repairing setup. |
| Platforms | See [Platforms](harness-support.md#platforms) for native verification. |

## Connect Antigravity

1. Preview the project changes.

   ```sh
   teamup connector antigravity install --dry-run
   ```

   Teamup lists the files it would change.

2. Install the connection.

   ```sh
   teamup connector antigravity install
   ```

   Teamup adds its MCP entry and hooks under `.agents/` and allows `mcp(teamup/*)` in Antigravity user settings.

3. Restart Antigravity in the project.
4. Choose **Yes, I trust this folder** if asked.
5. Ask the agent to call Teamup’s `join` tool with an `idempotency_key` it chooses.

   Antigravity identifies the chat and joins it to `global`.

### Details

| What you need | What to expect |
|---|---|
| Reconnect | Make a Teamup tool call in an already joined conversation. |
| Delivery | Teamup submits mail to the pane in tmux on macOS or Linux. With hooks only, urgent mail can arrive at the next invocation and all priorities can arrive at the end of a turn. Idle mail waits for your next prompt on that route, including on Windows. |
| Uninstall | The uninstaller removes the project entries. The user-level `mcp(teamup/*)` rule stays. |

## Reconnect after an upgrade

1. Rerun each installed app’s install command.

   Teamup refreshes the app’s tools and hooks.

2. Follow the reconnect action for each chat already open.

| App | Reconnect action |
|---|---|
| Codex | Restart the session after an upgrade. After repairing project configuration, reload the MCP servers or restart. |
| Claude Code | Open `/mcp` and reconnect `teamup`, or restart the session. |
| Copilot CLI | Reload the extension or restart Copilot. |
| OpenCode | Reload or restart OpenCode, then prompt the joined chat. |
| Antigravity | Restart Antigravity and approve workspace trust if asked. |

### Details

An older connection can keep offering removed tools or sending values the upgraded room rejects. The installer lists older external connection processes and reconnect steps. The Web UI flags a known build mismatch, and the next tool result asks the chat to reconnect. Managed workers use the new build when they restart.

A joined chat is a persistent member. A fresh chat must explicitly join. A dismissed Codex thread is not restored. To let dismissed threads explicitly join as new members, change the room’s default-off `allow_dismissed_rejoin` setting.

Each Git worktree is a separate project. If an app finds a different room in a nested directory, install for the intended room there. If the installer asks for a server restart, stop it cleanly and let the next use start it when on-demand startup is enabled.

## Remove an app connection

1. Pick the installed app’s uninstall command.

   ```sh
   teamup connector codex uninstall
   ```

   ```sh
   teamup connector claude uninstall
   ```

   ```sh
   teamup connector copilot uninstall
   ```

   ```sh
   teamup connector opencode uninstall
   ```

   ```sh
   teamup connector antigravity uninstall
   ```

   Teamup removes its project configuration and preserves native chats.

2. Reload the app so it stops offering Teamup tools.

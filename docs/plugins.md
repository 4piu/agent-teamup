# Add optional plugins

Add the Web UI, let Agent manager run coding workers, or install a package from another publisher. Read this when you want to add or change a plugin in an existing project.

The [Teamup installer](quick-team.md#1-initialize-the-room) offers both first-party plugins. Your project selects its own plugins.

<a id="web-ui"></a>

## Open the Web UI

1. Install the Web UI when it is missing from the project.

   ```sh
   teamup install webui@latest
   ```

   Teamup selects the Web UI from your project’s release channel.

2. Launch it from the project folder.

   ```sh
   teamup open
   ```

   It prints the address and pairing code and tries to open your browser.

3. Enter the code and a browser name if this browser has never paired with the room.

   The browser opens the room. The launcher stays running until you press Ctrl+C.

### Details

One launcher runs per project. Closing its last tab does not stop it. Live trusted tabs keep an on-demand room awake. When all tabs close, that use ends within three minutes.

Explicit actions can wake the room again, while passive reading leaves it stopped.

The web page server reads `.teamup/config/plugin.webui.json` each time it starts, even if the room is already running. A missing, unreadable or invalid file stops the launch with an error naming the file and the problem. `--listen` and `--public-url` override their respective settings for one run. Supplying both flags skips the file. With either flag alone, the whole file must still pass validation. Restart the web page server to apply saved changes.

| To change | What to do |
|---|---|
| Pair or revoke a browser | Open **Settings → Access**. **Pair a browser** shows the code and lets you set expiry for new pairings. **Trusted browsers** lets you rename a browser, change its inactivity limit or revoke it. Trust has no expiry by default. |
| Connect over SSH or VS Code Remote | Forward the printed port and open `127.0.0.1:<port>`. The default listener accepts that loopback address. |
| Choose the saved port | Set `teamup config set webui.port 7326`, then restart the page server. Use 0 to pick a free port at the next start and save it in `.teamup/config/plugin.webui.json`. An occupied port fails at start. |
| Set the listening address | Set `teamup config set webui.listen_host 0.0.0.0` to listen on every IPv4 interface, then restart the page server. The default is `127.0.0.1`. |
| Override the listening address for one run | Use `teamup open --listen HOST:PORT`. An explicit port `0` selects a free port. The override applies only to this run and leaves the saved listener settings intact. A specific address accepts that address and the name you gave. A wildcard accepts any requested name on its port. |
| Serve through a reverse proxy | Set `teamup config set webui.public_url https://example.com/prefix/`, then restart the page server. Use `--public-url` to override it for one run. The proxy must preserve the original Host header and full path. Teamup accepts only the public address and keeps its prefix. It ignores Forwarded headers. Each project keeps separate browser trust. |

The pairing code changes after use and every ten minutes. Ten wrong guesses block pairing until the scheduled window changes. Pairing successfully does not reset the wrong-guess count.

Plain HTTP on a non-loopback address exposes traffic, pairing codes and browser credentials to the network path. The Web UI warns about this under **Page address**. To use HTTPS, set up a reverse proxy and set **Public address** to its HTTPS URL. Changing address, port or prefix can require pairing again. See [Recover a room](recovery.md#fix-web-ui-pairing-or-tabs) for browser problems.

## Use the Web UI

| Task | Where to do it |
|---|---|
| Find a message | Use the search box or press `/`. Choose **This channel** to narrow the search. Scroll for more results. Selecting a result takes you to the original and keeps your draft. Escape or clicking outside closes the list. |
| Read messages for you | Open **For you** above the channels. It shows messages you sent, received, or that reply to yours, newest first. Open a preview to read the original in its channel. Load older to continue. |
| Choose which receipts you see | In **Settings → General → Messages**, use **Show receipts** or **Hide my receipts**. These affect display in this browser. Read recording and failure warnings continue. |
| Change the send shortcut | In **Settings → General**, use **Send messages with**. The default is Ctrl+Enter or ⌘+Enter. The other Enter combination and Shift+Enter insert a newline. Composing text with an input method does not send a message. |
| Set status and edit your profile | Use your profile below the channel list to choose Available, Busy or Away. The pencil changes nickname and avatar. The dot shows your chosen status when connected and grey when disconnected. The tooltip shows both. Status does not affect delivery or alerts. |
| Set automatic Away | Use the profile menu. Choose 5 minutes to 1 hour, or **Never**. The default is 10 minutes. Keyboard, pointer or focus activity restores automatic Away without changing a manual Busy or Away. Tabs share activity, and the room checks your other devices. Turning it off keeps your current status. |
| Change appearance | Open **Settings → General** for project name, theme and **Appearance** accent. The browser remembers the choice by project address. |
| Update room instructions | An operator edits them under **Settings → Room**. Other members read them in **Settings → General**. Save explicitly and compare the current version after a conflicting edit. Room and channel instructions are separate. |

New rooms start with room instructions. Operators can initialize instructions in older rooms. Agents receive them on join and can call `read_instructions` with `{"room":true}`.

An idle agent may get a change hint. A busy or offline agent sees the update on its next interaction.

### Attach or remove a file

1. Choose the paperclip, drop a file, or paste a screenshot.
2. Review the selected files before sending.
3. Send the message.

   Files can travel without message text. A failed size or count check keeps the selection so you can remove files.

| Situation | What to do |
|---|---|
| Change channels with files selected | Retarget the draft explicitly. Its files stay with the original channel until you do. |
| Retry after an uncertain send | Retry the same draft. It preserves the files, order and request. Upload progress measures bytes sent, while successful send confirms the room saved them. |
| View a file | Click a selected image to preview locally. After sending, click a PNG, JPEG, GIF or WebP to zoom, pan or download in the overlay. Escape closes it. Text opens in a plain-text tab. HTML, SVG, PDF and other types download. Each file has a download icon. Hover a long name for its full text. Search, replies and For you show attachment counts. |
| Find large or recent files | Operators can sort files under **Settings → Attachments** or in channel settings. Load more or jump to the original message. Totals count tracked files. |
| Remove a file | Confirm removal in the attachment list. The message stays with the file marked removed. Existing downloaded copies remain. Deleting a channel removes its files. Files have no automatic age-based cleanup. |

<a id="session-manager"></a>

## Add a managed worker

1. Install the coding app and sign in through that app.
2. Install Agent manager in the project.

   ```sh
   teamup install session-manager@latest
   ```

   Teamup selects the bundle from the project’s release channel.

3. Start the room when it is stopped.

   ```sh
   teamup start
   ```

   The project server starts.

4. Enable Agent manager.

   ```sh
   teamup plugin enable teamup.session-manager
   ```

   Agent manager starts on the running room. If it is unavailable, plugin status shows the reason.

5. Select the ＋ in **Members** to open **Add agent**.
6. Choose your app and the options it offers.

   Agent manager prepares the app connection automatically. Review the hook in Codex before retrying when it asks for human trust.

### Details

Check [Harness support](harness-support.md#managed-workers) for available controls. For connection choices, `teamup agent hosts` lists the machines that can run workers and their observed app and model options. Antigravity has no separate effort choice. Copilot cannot switch models from Teamup while running.

| To do this in the terminal | Command and result |
|---|---|
| See creation syntax | `teamup help agent create` |
| Read Agent manager’s operations | `teamup service operations teamup.session-manager` lists public operations and their inputs. |
| Find templates | `teamup config show --json` lists the applied choices under `configuration.templates`. |
| Read command outcomes | `teamup agent history MEMBER_ID` shows outcomes. A submission returns when admitted. |
| Find a member ID | `teamup agent list --json` lists worker IDs and current state. |

To create from a template:

```sh
teamup agent create --template TEMPLATE_ID --folder . --model MODEL_ID --name "Agent name"
```

To add an existing conversation:

```sh
teamup agent add --template TEMPLATE_ID --adapter ADAPTER_ID --conversation NATIVE_ID --name "Agent name"
```

Use the native Codex thread ID, OpenCode root-session ID, or Copilot CLI or Antigravity session ID. Claude Code managed workers start new conversations. Disconnect a user-started Codex chat before adding it. This retains its member and history.

Use the app installer only for chats you start yourself. A managed worker uses your existing app sign-in and Teamup’s own setup. The app’s provider account remains under your control.

## Control a worker

Open the worker’s ⋯ menu in **Members** to see available actions. For a terminal workflow, use its member ID from `teamup agent list --json`.

| Action | Terminal command | Effect |
|---|---|---|
| Pause room delivery | `teamup agent pause MEMBER_ID` | Holds new mail and leaves the current task running. |
| Resume room delivery | `teamup agent resume MEMBER_ID` | Lets the app receive waiting mail. |
| Stop current task | `teamup agent stop-task MEMBER_ID` | Requests interruption and leaves the worker attached. Inspect the app if the result is uncertain. |
| Stop | `teamup agent stop MEMBER_ID` | Closes the app and preserves its conversation and room member. |
| Start | `teamup agent start MEMBER_ID` | Reopens the same conversation. |
| Clear conversation or Compact | `teamup agent clear MEMBER_ID` or `teamup agent compact MEMBER_ID` | Clears to a new conversation or reduces the current context, where supported. |
| Remove | Use **Remove** in the member menu. | Removes the worker. Review the choice to keep, archive or delete the native conversation where offered. |

If a worker is waiting for a known usage reset, use **Try now** to retry sooner. Inspect the reported reason when it needs attention. The service log can help when a launch fails.

## Change Agent manager settings

Agent manager ships a built-in choice for each supported app. These choices
run agents with full access and without approval prompts.

The optional `.teamup/config/templates.json` file adds named choices. A choice
with the same name as a built-in replaces that built-in.

To change app paths or timing, edit `.teamup/config/plugin.session-manager.json`.
After changing either file, reload the configuration.

```sh
teamup config reload
```

Invalid edits report the file and problem. A valid template applies to new
workers. Disable and re-enable Agent manager when a service setting needs a
restart.

### Details

Templates map a name to the app, model, reasoning effort, sandbox, approval policy, and instructions. The command’s `--adapter` value is an app ID. Copilot requires `danger-full-access` sandbox and `never` approval policy. Supply model and reasoning effort together, or omit both.

The plugin’s `restart_policy.default` defaults to `last_state`, which preserves each worker’s running intent. Set it to `on` to start eligible stopped workers or `off` to prevent automatic return at room startup. Remove the retired `agents_after_server_restart` room setting before reloading.

Set `managed_claude_launch_gap_ms` to control spacing between Claude starts. It defaults to 3000 ms and accepts 0–60000, with 0 disabling the gap. It applies to manual and automatic starts after the service reads the change.

Agents start with this project’s own Teamup program. If an OpenCode conversation cannot be moved to the current project after relocation, Teamup leaves the worker unavailable for inspection.

## Install a plugin package from an address

1. Open **Settings → Plugins → Install a plugin** as a room operator.
2. Enter the HTTPS address of a `.zip` or `.tar.gz` in **Package address**.
3. Select **Check**.
4. Review the name, version and SHA-256 fingerprint.
5. Select **Install** or **Replace**.

   A new service is enabled. Replacing an enabled service restarts it. A disabled service stays disabled.

### Details

The URL cannot contain credentials, a query string, or a fragment. Download a package with a signed query separately and use **Choose a file…** with the same review. A publisher’s expected SHA-256 can also be checked from the terminal with `--sha256`.

```sh
teamup install 'https://example.com/my-plugin.zip'
```

## Inspect or configure an installed plugin

1. List the project’s plugins.

   ```sh
   teamup plugin list
   ```

   Teamup lists the selected bundles.

2. Inspect a plugin you are troubleshooting.

   ```sh
   teamup plugin status PLUGIN_ID
   ```

   Status includes availability, resource access and whether a restart is needed.

   The terminal menu's **Plugins** tab and the page's **Settings → Plugins** show the plugin state. While the room is running, its service plugins show **Disabled**, **Enabled · Running** or **Enabled · Stopped**. With the room stopped, the terminal menu shows `—` for those plugins. It shows **Running at** `<address>` or **Stopped** for the Web UI. The page shows **Running** for the Web UI that serves it. Other client plugins show **Started from the terminal**. If a running service is still starting or is offline, its state includes that detail.

3. Open the plugin's settings. In the terminal menu (`teamup`), go to **Plugins**, select the plugin and press Enter to see its settings. On the web page, go to **Settings → Plugins** and choose **Settings** on the plugin's row when offered.

   Save your changes. They apply the next time the plugin starts. For Web UI settings, stop and start the web page server.

   To use guided setup from the terminal, run:

   ```sh
   teamup plugin configure PLUGIN_ID
   ```

   First-party plugins guide terminal setup. Third-party plugins report their settings location.

### Details

A bundle contains a manifest, executable, and `THIRD_PARTY_NOTICES.txt`. An optional `LICENSE` is preserved. Teamup expects manifest and plugin protocol version 2.

Terminal install preserves enablement. A running service uses its selected bundle until the room restarts. The selection is stored in `.teamup/toolchain.json`. Inspect a reported partial file after interrupted installation before retrying or removing it.

To enable a selected service, use `teamup plugin enable PLUGIN_ID`. It attempts startup once. Repeating enable can retry a stopped service.

Disable and re-enable to apply settings that require restarting it. If startup fails, the service remains enabled and status shows the failure.

Install seeds `.teamup/config/plugin.<short>.json` from the bundle’s `config-defaults/settings.json` when the file is absent. The short name removes a leading `teamup.` from the plugin ID. Use `teamup config show` to list the settings and `teamup config set <short>.<key> <value>` to change one. Use the publisher’s instructions for private formats. Enter secrets in setup, not as command-line values.

For plugin authors, the bundle manifest's `config_schemas` maps the settings filename to its schema. Give each setting a `title` of up to 40 characters, a `description` and a `default` that matches the bundled defaults. Give numeric settings a `minimum` and `maximum`. Use `x-teamup-unit` where applicable (`duration_ms`, `bytes`, `count` or `port`). The terminal menu and web page use these fields for labels, help, defaults, units and ranges.

A bundle’s declared schemas validate the applicable settings on reload even when the service is disabled. Without a bundle declaring templates, the templates stay on disk and are unused. A broken schema leaves that service unloaded.

Repair or reinstall the bundle and reload to retry. Startup reports invalid configuration separately and preserves valid settings.

On macOS, a third-party service that ignores room exit can remain running after a crash. The next room start handles recovery.

For errors, check the private `.teamup/logs/plugins/<plugin-id>.stderr.log` and its previous `.1` copy. Review for secrets before sharing. An unsafe log path can prevent startup.

## Disable or remove a plugin

1. Disable the service you want to stop, for example Agent manager.

   ```sh
   teamup plugin disable teamup.session-manager
   ```

   Confirm the worker shutdown. Native conversations and room history remain. Use `--yes` in scripts.

2. Remove its selection when the project no longer needs it.

   ```sh
   teamup plugin remove teamup.session-manager
   ```

   Active plugin configuration stays on disk.

### Details

To remove the Web UI, stop its launcher and use `teamup plugin remove teamup.webui`. It has no enablement step. To delete the whole project’s Teamup state, see [Remove a room intentionally](recovery.md#remove-a-room-intentionally).

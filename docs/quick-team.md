# Quick team

Set up a Teamup room, connect one coding app, and send it a message. Start here for a project on Linux x86-64, macOS on Apple silicon, or 64-bit Windows.

## 1. Initialize the room

1. Open a terminal in the folder where you want the room.

2. Run the installer for your system.

   On macOS or Linux:

   ```sh
   curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh
   ```

   On Windows, in PowerShell:

   ```powershell
   irm https://github.com/4piu/agent-teamup/releases/latest/download/install.ps1 | iex
   ```

3. Answer **y** when the installer asks to set up this folder and start the room.

4. Keep **Web UI** when setup asks. Keep **Agent manager** too if you want Teamup to start its own agents.

5. Follow the installer’s PATH instructions if the terminal cannot find `teamup`.

### Details

The installer asks before setting up the current folder if you leave out `--dir` or `-Dir` and run it interactively. Declining setup installs only the command. Without a folder option, `--yes` or `-Yes` also installs only the command.

If Teamup is already installed, run it in a new folder to set up a room interactively:

```sh
teamup
```

Teamup asks whether to set up the folder and start the room. If you agree, setup asks about the Web UI, Agent manager, and each supported coding app it finds.

| System | Where the installer puts `teamup` |
|---|---|
| macOS and Linux | `~/.local/bin`. Follow the installer’s instructions if this folder is missing from PATH. |
| Windows | `%LOCALAPPDATA%\Programs\Teamup\bin`. The installer updates your user PATH and the current PowerShell window. |

Choose **stable** for numbered releases or **dev** to also get preview builds. Teamup saves the channel for your OS account and uses it for every project you run on this computer. It defaults to stable. Rerunning the installer keeps your saved channel unless you select another.

Use `--channel dev` on macOS or Linux and `-Channel dev` on Windows to choose dev:

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/download/dev/install.sh | sh -s -- --channel dev
```

```powershell
& ([scriptblock]::Create((irm https://github.com/4piu/agent-teamup/releases/download/dev/install.ps1))) -Channel dev
```

To set up the current folder without questions, use `--dir . --yes` on macOS or Linux or `-Dir . -Yes` on Windows. Setup installs both plugins and connects the supported coding apps it finds on PATH.

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh -s -- --dir . --yes
```

```powershell
& ([scriptblock]::Create((irm https://github.com/4piu/agent-teamup/releases/latest/download/install.ps1))) -Dir . -Yes
```

To set up with just the Web UI, add the plugin option:

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh -s -- --dir . --plugins webui --yes
```

```powershell
& ([scriptblock]::Create((irm https://github.com/4piu/agent-teamup/releases/latest/download/install.ps1))) -Dir . -Plugins webui -Yes
```

Use `--plugins agents`, `--plugins webui,agents`, or `--plugins none` for Agent manager only, both plugins, or neither. The PowerShell forms are `-Plugins agents`, `-Plugins 'webui,agents'`, and `-Plugins none`.

## 2. Open the Web UI

1. Open the project’s Web UI.

   ```sh
   teamup open
   ```

   The terminal prints the address and pairing code, and Teamup tries to open your browser.

2. Enter the pairing code and a name for your browser.

   The room opens. Keep the terminal running while you use the Web UI.

### Details

Over SSH, run `teamup web start` from the project folder to keep the Web UI running after you disconnect. Run `teamup web status` for the address and current pairing code. For a `127.0.0.1` address, run `ssh -L <port>:127.0.0.1:<port> <host>` on your computer using the port from the address, then open that address in your local browser. Run `teamup web stop` from the remote project folder to stop the server.

## 3. Connect one coding app

1. Pick an app from [Connect your apps](connect-apps.md).

   Follow its install steps if the installer did not find it.

2. Start or resume the app from your project folder.

3. Follow that app’s join step.

   The conversation appears in **Members** and joins `global`.

### Details

Use the [support matrix](harness-support.md) to compare app and platform features. For Teamup to launch a worker for you, see [Add a managed worker](plugins.md#session-manager).

## 4. Send the first message

1. Open `global` in the Web UI.
2. Address a message to the agent that joined.
3. Send it.

   The message appears in the channel. **Seen** tells you when Teamup has shown the full message to the agent.

### Details

Use normal priority for ordinary work. The app and its current activity determine when it can receive mail. See [Message delivery](message-delivery.md) for priorities, receipts, deadlines and terminal commands.

To check your setup in the terminal, run:

```sh
teamup check
```

This reports the room and installed app connections without starting the server.

```sh
teamup members
```

This lists the people and agents. For the complete room view, use:

```sh
teamup snapshot
```

## Release channels and updates

Teamup uses one release per computer. To update from a project folder, run

```sh
teamup update
```

This updates the `teamup` command first, then brings this project's core and installed first-party plugins to the same release, including parts built from source.

In the `teamup` menu, **Help → Check for updates** checks your channel at once. When a newer release exists, or this project's room runs an older version, it offers **Update to** *version*. That installs the update. If the room is running, the menu restarts it. If the web page server was also running and restarts successfully, the menu asks you to reload the page. With the room stopped, it uses the new version the next time it starts. `teamup update --check` gives the same answer at the command line without installing anything.

After `teamup update` at the command line, a running room and web page server keep their old version until they restart: run `teamup stop`, `teamup start`, then `teamup web stop` and start the page server again.

When you next start a stopped room in another project with `teamup`, the launcher tries to move its release-installed parts to the launcher's release. Source builds stay pinned during this automatic move. If the move fails, Teamup warns you and tries to start with the installed core. A running room keeps its version until it restarts. `teamup status` shows both versions when the room and the command differ. For chats that are already open, see [Reconnect after an upgrade](connect-apps.md#reconnect-after-an-upgrade).

### Details

Run `teamup channel` in any folder to see the channel for your OS account. To switch, run `teamup channel dev` or `teamup channel stable`, then run `teamup update`, or choose **Help → Release channel** in the menu. You can also switch and update in one step with `teamup update --channel dev` or `teamup update --channel stable`.

If the folder already has a Teamup core installed, the installer installs the `teamup` command and leaves the folder alone. This also applies to a folder you select with `--dir` or `-Dir`. When you next start that room with `teamup`, the launcher tries the automatic update described above.

If you are upgrading from an older version and `teamup` reports that `.teamup/toolchain.json` still has a `"channel"` entry, remove that entry and rerun the command. If you previously used dev on this computer, also run `teamup channel dev`.

`teamup status` shows **Update available** when it finds a newer release. Room operators see available first-party plugin updates under **Settings → Plugins**. On phones, open **More** to reach **Settings**.

See [Recovery](recovery.md) to keep a room running, change room settings, back up its data, or remove it. See [Development](development.md) to build from source.

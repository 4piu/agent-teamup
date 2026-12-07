# Develop Teamup from source

Build and run Teamup from a checkout, then check your changes in a local room. Use this guide when working on Teamup itself rather than installing a release.

## Build and open a project

1. Open the repository root with Go available.
2. Build and install the manager.

   ```sh
   go run ./cmd/teamup self-update --from .
   ```

   The command installs `teamup` in `~/.local/bin` or, on Windows, `%LOCALAPPDATA%\Programs\Teamup\bin`. Add that directory to PATH if needed.

3. Set up a room from this checkout.

   ```sh
   teamup setup --from . --connect codex
   ```

   This initializes the project, installs its core, configures Codex and starts the room.

4. Start or resume Codex in the project.
5. [Join the room](connect-apps.md#connect-codex) from that conversation.
6. Check the roster.

   ```sh
   teamup members
   ```

   The joined conversation appears among the members.

### Details

Replace `codex` with `claude`, `copilot`, `opencode` or `antigravity` to connect a different app. Use `teamup snapshot` for a complete room view.

To use another project folder:

1. Open a terminal in that folder.
2. Initialize the binding.

   ```sh
   teamup init
   ```

   This creates the room binding and ignore file. It does not install a core or start the room.

3. Install the core from the checkout.

   ```sh
   teamup install --from /path/to/checkout --core
   ```

   The chosen core is installed for the current project.

4. Verify the setup.

   ```sh
   teamup check
   ```

   This reports the installed core and app connections.

Back up the room and stop its server before replacing the core. Rebuilding preserves the project binding and room data in `.teamup`. Follow [Reconnect after an upgrade](connect-apps.md#reconnect-after-an-upgrade) for open chats and [Recovery](recovery.md) for startup failures.

## Build a plugin from a checkout

1. Install Node.js and npm if you are building the Web UI.
2. Run the build and install for the plugin you want from the source project.

   ```sh
   teamup install --from . --plugin webui
   ```

   The Web UI build installs npm dependencies and builds the frontend before compiling the executable.

   ```sh
   teamup install --from . --plugin session-manager
   ```

   This builds and selects Agent manager.

3. Start the plugin using its corresponding steps in [Optional plugins](plugins.md).

   For example, `teamup open` runs the Web UI. An enabled Agent manager starts with the room.

### Details

The build prepares the bundle’s manifest, executable and notices for you. Use the absolute checkout path with `--from` when installing into another initialized project. A terminal install preserves enablement. A running server keeps using its chosen service bundle until restart.

Use `teamup plugin status PLUGIN_ID` to see when a restart is needed. Managed workers use the project’s core by default. For launch failures, inspect the reported operation and `.teamup/logs/plugins/teamup.session-manager.stderr.log`.

## Profile the room server

1. Stop the development room.

   ```sh
   teamup stop
   ```

2. Start it with profiling enabled.

   On macOS or Linux:

   ```sh
   TEAMUP_PROFILING=1 teamup start
   ```

   On Windows, in PowerShell:

   ```powershell
   $env:TEAMUP_PROFILING = "1"; teamup start
   ```

3. Request a profile as the same OS user as the server.

   ```sh
   teamup check profile cpu --seconds 10
   ```

   Teamup prints the saved path under `.teamup/logs/profiles/`.

4. Read the file with pprof.

   ```sh
   go tool pprof -top PATH
   ```

   Use `-http=localhost:0` in place of `-top` to explore the profile in a browser.

### Details

CPU recording defaults to 30 seconds and accepts 1–120 seconds. Other profile types are `heap`, `allocs`, `goroutine`, `mutex`, and `block`. Use `--out PATH` to choose another file or `--json` for structured output. Teamup refuses to overwrite an existing file.

The server reads the switch at startup. Restart without `TEAMUP_PROFILING` to turn profiling off. In PowerShell, remove the environment variable before starting again.

## Check a development build

1. Run Go’s static checks.

   ```sh
   go vet ./...
   ```

2. Run the Go tests.

   ```sh
   go test ./...
   ```

3. Clean Go build outputs if needed.

   ```sh
   go clean
   ```

   The room and installed plugins stay in `.teamup`. See [Recovery](recovery.md#remove-a-room-intentionally) to preview project removal.

### Check a Web UI change

1. Run the unit tests from `plugins/webui`.

   ```sh
   npm test
   ```

2. Run the mock-browser checks.

   ```sh
   npm run test:browser
   ```

3. Run the real-room browser checks.

   ```sh
   npm run test:browser:real
   ```

   The check uses Playwright Chromium and cleans its isolated room and binaries afterward.

### Rebuild shipping Web UI files

The helpers in `scripts/` use a shell on macOS or Linux. Run them from Bash, outside PowerShell.

1. Start Docker.
2. Rebuild from the repository root.

   ```sh
   scripts/build-webui-assets.sh
   ```

   The script uses Node 22.23.2 and npm 10.9.8 and writes `plugins/webui/assets/`.

3. Commit the generated files alongside the change.
4. Run the build command again to verify that it produces no new diff.
5. Check the private source maps from `plugins/webui` if you changed the build.

   ```sh
   npm run check:sourcemaps
   ```

   This checks the ignored `sourcemaps/` output using the same build command.

### Plan a live app check

1. Preview a run before spending model turns.

   ```sh
   ./scripts/live-test.sh copilot --dry-run
   ```

   The plan shows the tests, supported environment overrides, and estimated turns.

2. Run the plan once you are ready.

   ```sh
   ./scripts/live-test.sh copilot
   ```

   The runner stores private logs in `build/live/`.

### Details

Regular Go tests skip live checks without their gate variables. The runner reads `scripts/live-tests.tsv`. The default smoke tier checks a short app journey, or model-free launch for Codex. Use `--tier extended` for deeper routing, controls and recovery coverage.

Runs that kill a test process require `--yes`. Plans above `--max-turns` are refused (default 8). Use the estimate to plan, since it does not enforce spend. A skipped or unmatched test counts as a failure.

Example extended run:

```sh
./scripts/live-test.sh codex --tier extended --yes --max-turns 25
```

Preview a candidate app with `--candidate` and `--dry-run`. Supported model overrides such as `TEAMUP_COPILOT_LIVE_MODEL` and `TEAMUP_OPENCODE_LIVE_MODEL` are kept and shown in the plan.

## Check plugin imports

1. Keep first-party plugins on public root packages. The same restriction applies to tests.
2. Run the dependency check from the repository root.

   ```sh
   ./scripts/check-plugin-boundary.sh
   ```

   This runs the same import check as CI.

| Public package | Use |
|---|---|
| `localapi` | Make authenticated local API requests. Handle responses in the plugin. |
| `opencodebootstrap` | Prepare and install Teamup’s OpenCode project plugin. |
| `testenv` | Scrub live app endpoints in subprocess tests using `TestMain`. |

These packages use the standard library and can change. For packagers and integrators, see the [OpenAPI document](../protocol/openapi-v1.json) or use `teamup help install` for install syntax.

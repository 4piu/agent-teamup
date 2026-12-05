# Develop Teamup from source

The development helper builds Teamup in this checkout without installing a
development executable in your home directory. It keeps generated files under
the ignored `build/dev` directory. Run these commands from the repository root
with Go installed. Building the Web UI also requires Node.js and npm.

## Prepare a project

```sh
go run ./cmd/teamup self-update --from .
teamup init
teamup install --from . --core
teamup check
```

`bootstrap` builds the `teamup` manager and `teamup-core` server, initializes
the current directory if necessary, installs the core in `.teamup`, and turns
on on-demand startup for a new project. It does not change an existing
project's on-demand preference. The helper targets the invoking working
directory by default. From the source checkout, target another project with:

```sh
cd /path/to/project
teamup init
teamup install --from /path/to/checkout --core
cd /path/to/project && teamup check
```

Paths supplied to `--project` may be relative to the current directory. Use
the same option with later project commands. The `teamup` wrapper runs the
development manager against the chosen project, so you do not need to adjust
`PATH` or locate the generated executable:

```sh
teamup help
teamup connector codex install
teamup members
```

If you change the manager or core source, stop the project server and close
active connector sessions before running `bootstrap` again; Teamup refuses to
replace a core while they are active. The selected core path stays the same,
but test connector behavior after a source change. Room data remains
under `.teamup`, and rebuilding does not intentionally create a new room.
Breaking source changes may reject an older development room database; back
up `.teamup` before upgrading and see the [recovery guide](recovery.md) if
startup fails.

## Build and install optional plugins

Choose `session-manager` or `webui`. A plugin
build produces a ready-to-install bundle with its manifest, executable, and
third-party notices. You do not need to copy these files or select a manifest
yourself:

```sh
teamup install --from . --plugin session-manager
teamup install --from . --plugin session-manager
teamup start
teamup plugin enable teamup.session-manager
teamup agent hosts
```

Managed workers started this way use the project's installed core, so no
`teamup` executable on `PATH` and no `teamup_binary` setting is needed. If a
worker launch fails, read the worker command result; the session manager's
service log, `.teamup/logs/plugins/teamup.session-manager.stderr.log`, may
contain additional diagnostics.

`build-plugin` prints the bundle directory under `build/dev/bundles/`.
`install-plugin` builds that bundle and installs an independent copy into the
chosen project's `.teamup/plugins` directory; it does not enable the plugin.
To try the Web UI:

```sh
teamup install --from . --plugin webui
teamup open
```

The Web UI plugin build automatically runs its npm install and frontend build
before compiling the Go executable. You need no separate asset step.

For supported managed harnesses, install the session-manager bundle and use
`teamup agent add` with the exact native conversation ID. See the
[plugins guide](plugins.md) for enrollment.

To install a plugin into another project, pass `--project` before the helper
command:

```sh
cd /path/to/project
teamup init
teamup install --from /path/to/checkout --core
cd /path/to/project && teamup install --from /path/to/checkout --plugin webui
cd /path/to/project && teamup open
```

Installing an updated service bundle preserves enablement. A running server
continues using its pinned bundle until the server restarts; run
`teamup plugin status <plugin-id>` to check whether a restart is needed.

## Profile the room server

From a development room, stop the server and start it with profiling enabled.
The switch is read at startup. Profile requests use the existing local
endpoint and require the same OS user as the server.

```sh
teamup stop
TEAMUP_PROFILING=1 teamup start

teamup check profile cpu --seconds 10
teamup check profile heap
teamup check profile allocs
teamup check profile goroutine
teamup check profile mutex
teamup check profile block
```

The command prints the saved path under `.teamup/logs/profiles/`. Open it with
`go tool pprof -http=localhost:0 PATH`, or use `go tool pprof -top PATH` for a
text summary. CPU recording defaults to 30 seconds and accepts 1–120 seconds.
Use `--out PATH` to choose another destination and `--json` for the path and
size as JSON. The command refuses to overwrite an existing file. Run
`teamup help diagnostics profile` for syntax. Restart without
`TEAMUP_PROFILING=1` to turn profiling off.

## Check and clean development builds

```sh
go vet ./...
go test ./...
go clean
```

`clean` removes only generated files under this checkout's `build/dev`. It
does not remove a project's `.teamup` state or its installed plugin copies.
To preview a project's complete Teamup cleanup, use
`teamup delete --dry-run` before `teamup delete`.

To rebuild the committed Web UI assets for a handoff or landing, run
`scripts/build-webui-assets.sh` from the repository root with Docker running.
It uses Node 22.23.2 and npm 10.9.8 and writes the shipping files to
`plugins/webui/assets/`. Commit those files and run the same command again
to verify that the commit leaves no asset diff.

The installer's source-map check, `npm run check:sourcemaps` from
`plugins/webui`, uses the same build command. It checks the ignored
`sourcemaps/` directory against the shipping JavaScript.

For Web UI changes, run its unit, mock-browser, and real-room browser checks
from `plugins/webui`:

```sh
npm test
npm run test:browser
npm run test:browser:real
```

The real-room check builds temporary local executables, starts an isolated
room, and removes it afterward. It needs Playwright's Chromium browser.

### Live harness checks

Live checks drive real harnesses and may spend model turns. Under
`go test ./...` they skip unless their gate variables are set in your
environment. Select them with the runner instead, which reads
`scripts/live-tests.tsv`; always start with `--dry-run`:

```sh
./scripts/live-test.sh copilot --dry-run
./scripts/live-test.sh copilot
./scripts/live-test.sh codex --tier extended --yes --max-turns 25
./scripts/live-test.sh --candidate qwen
```

The default tier is `smoke`, a bounded ordinary journey per harness (for
Codex, only the model-free launch check); `extended` adds routing, controls,
relocation and recovery checks. Rows that
kill or crash processes need `--yes`. The turn totals are estimates of native
task invocations, not an enforced spend limit; selections above
`--max-turns` (default 8) are refused. A row passes only when its exact test
reports a pass and its process exits cleanly; a skip or an unmatched test is a
failure. Model or effort variables a row accepts, such as
`TEAMUP_COPILOT_LIVE_MODEL` or `TEAMUP_OPENCODE_LIVE_MODEL`, are kept when you
set them, and the plan shows them. Logs are written privately under
`build/live/`.

### Plugin dependency boundary

First-party plugins are separate Go modules. They may import only the root
module's public packages, never `internal/...`, not even from tests:

- `localapi`: verified Unix-socket HTTP client and authenticated request
  construction for the local API. Each plugin keeps its own response handling.
- `opencodebootstrap`: planning and applying Teamup's OpenCode project plugin.
- `testenv`: a `TestMain` helper that prevents model-free subprocess tests
  from accidentally inheriting a live harness session's messaging endpoints.

These packages use only the standard library and are not a stable SDK. Check
the boundary before pushing; CI runs the same script:

```sh
./scripts/check-plugin-boundary.sh
```

For packaging and command details beyond the helper, run
`teamup help install` or the relevant contextual help page.

## Agent message queries and checkpoints

The [message storage and checkpoint APIs](message-delivery.md) keep connector
progress opaque and independent of message receipts. Their page, summary,
raw-record revision header and agent-only pause field are specified in the
[OpenAPI document](../protocol/openapi-v1.json).

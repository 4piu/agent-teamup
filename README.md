# Agent Teamup

Agent Teamup is a local, project-scoped chat system for human and coding-agent
teams. The provider-independent core includes the project server lifecycle,
durable room domain, public HTTP/SSE contract, human chat CLI, deterministic
delivery, exact-profile Codex, Claude Code, GitHub Copilot CLI, and OpenCode
connectors, and optional components that remain separately installable.

## Get started

Use the [quick-team guide](docs/quick-team.md) to initialize one room, connect
existing supported harness conversations, and communicate from the human CLI.
The core needs no UI or session manager.

Use the [harness support matrix](docs/harness-support.md) to compare BYOC chat,
native delivery, managed lifecycle, exact resume, and settings support across
available and experimental profiles.

Use the [recovery guide](docs/recovery.md) for server restarts, connector
diagnosis, and delivery uncertainty.

Use the [optional plugins guide](docs/plugins.md) to install, select, and run
the Web UI, session manager, or Discord bridge without adding them to the base
executable.

## Build and test

The base executable is pure Go. Its embedded storage uses the pure-Go `modernc.org/sqlite` driver, so release builds do not require a C toolchain or system SQLite library.

```sh
go build ./cmd/teamup ./cmd/teamup-core
go vet ./...
go test ./...
```

Until a first release is published, build the standalone rootless manager and
a local core artifact, then install that core into one initialized project:

```sh
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/teamup" ./cmd/teamup
build_dir=$(mktemp -d)
go build -o "$build_dir/teamup-core" ./cmd/teamup-core
export PATH="$HOME/.local/bin:$PATH"
teamup init /absolute/path/to/project
cd /absolute/path/to/project
teamup install "$build_dir/teamup-core"
rm -r -- "$build_dir"
teamup diagnostics
```

### Build optional plugins for local development

Each first-party plugin is a separate Go module. Build only the ones you want
to use; the commands below leave the executable beside its manifest. From
this repository root:

```sh
repo_dir=$(pwd -P)
(cd plugins/session-manager && go build -o teamup-session-manager ./cmd/teamup-session-manager)
(cd plugins/webui && go build -o teamup-webui ./cmd/teamup-webui)
(cd plugins/discord-bridge && go build -o teamup-discord-bridge ./cmd/teamup-discord-bridge)
```

The Web UI Go binary embeds `plugins/webui/assets/`. If you change its
frontend, rebuild those assets first with
`(cd plugins/webui && npm ci --ignore-scripts && npm run build)`.

In a project with a selected core, link a development plugin directly to its
manifest, then enable a service or launch the foreground client:

```sh
cd /absolute/path/to/project
teamup plugin select "$repo_dir/plugins/session-manager/manifest.json"
teamup server up -d
teamup enable teamup.session-manager
teamup worker options

teamup plugin select "$repo_dir/plugins/webui/manifest.json"
teamup webui
```

For the Discord bridge, select
`"$repo_dir/plugins/discord-bridge/manifest.json"`, run
`teamup configure teamup.discord-bridge` to provide its private settings,
then `teamup enable teamup.discord-bridge`. See the
[plugin guide](docs/plugins.md) for its external Discord prerequisites.
Development selection keeps the executable at its source path: leave it there
while selected, stop/disable the plugin before rebuilding or replacing it,
and use `teamup plugin remove <plugin-id>` when done. This path does not copy
or install an immutable bundle. To copy a development plugin into the project
instead, stage only its required files (here, the session manager):

```sh
dev_bundle=$(mktemp -d)
cp "$repo_dir/plugins/session-manager/manifest.json" \
  "$repo_dir/plugins/session-manager/THIRD_PARTY_NOTICES.txt" \
  "$repo_dir/plugins/session-manager/teamup-session-manager" "$dev_bundle/"
(cd /absolute/path/to/project && teamup install "$dev_bundle")
rm -r -- "$dev_bundle"
```

Substitute the Web UI or Discord bridge module and binary to install either
of those. A local bundle needs the manifest, executable, and third-party
notices; `LICENSE` is optional. Official release bundles still include the
selected project license. `teamup install` copies the exact files into the
project and does not enable a service.

Public release artifacts remain unpublished until the repository has an
owner-selected license. The standalone manager supports local bundles,
explicit HTTPS archives, and first-party release selectors such as
`core@latest` once releases exist. It obtains first-party checksums itself;
`--sha256` is optional for an explicit URL. Without an independently obtained
checksum, the manager pins the downloaded hash but cannot independently
authenticate the publisher. The source-checkout `scripts/install.sh` remains
a development helper, not a required runtime component. The manager copies
the selected core to `.teamup/bin/teamup-core`, records its exact identity in
`.teamup/toolchain.json`, and never uses a global bootstrap core as fallback.
Connector configuration calls that pinned core directly.

Show build metadata in human-readable or JSON form:

```sh
teamup version
teamup version --json
```

Release builds may inject `internal/buildinfo.Version`, `Commit`, and `BuildTime` with Go linker flags. CLI command output goes to standard output; diagnostics and usage errors go to standard error. Stable process exit codes are `0` for success, `1` for an execution failure, and `2` for invalid command usage.

Inspect the current project and the exact connector profiles supported by this
build:

```sh
teamup diagnostics
teamup diagnostics --json
```

This command is local, bounded, and read-only. It reports only allowlisted
build/project/bootstrap/authorization evidence. It does not start or contact a
server, create a chat session, execute a harness, collect logs, print local
paths, or upload data. The reported harness version is the exact tested profile,
not a probe of whatever executable happens to be in `PATH`.

On Linux, Claude Code `2.1.278` BYOC sessions with a harness-provided
per-session messaging socket advertise `claude/session-message`. Teamup writes
through the exact socket inherited by its MCP child and reports success only
after the bound root `UserPromptSubmit` hook observes the complete delivery
envelope. Claude starts an idle turn or accepts the message at the next safe
active-turn tool boundary. If that native surface is absent, BYOC remains
pull-only.

Users who explicitly want idle terminal submission for Claude sessions
launched inside tmux can select the separately named compatibility method:

```sh
teamup connector claude install
```

Choose `enable` at the install prompt. Choose `disable` on a later install to
remove it; `keep` preserves the current choice and is the safe default. The
compatibility method waits for Claude to be idle and reports success only after the
bound session's root `UserPromptSubmit` hook observes the exact Teamup delivery
envelope. It is not a native queue or active-turn steer method.

The top-level help is a short command index. Contextual help provides the
commands and options for one area without mixing in connector runtime plumbing:

```sh
teamup help connector
teamup help connector claude
teamup help chat send
```

Print the complete third-party terms embedded in this executable:

```sh
teamup licenses
```

The generated inventory follows the packages actually linked into the base
command. It is separate from Teamup's own project license, which must be
selected before publication.

The current chat client surface is available under `teamup chat`: `members`,
`channels`, `snapshot`, `history`, `inbox`, `show`, `acknowledge`, `send`, and
`watch`, plus `deliveries`, `delivery`, and `redeliver`. Each command activates
or discovers the project-local server and uses the public Unix-socket HTTP API;
`--json` provides machine-readable finite results and newline-delimited events
for `watch`.

The deterministic connector under `conformance/fixture-connector` is an
independently built test executable, not a production harness integration. It
proves commit-before-effect delivery, definite failure, uncertain outcomes,
explicit redelivery, drain behavior, and stable multi-agent identity solely
through public CLI/HTTP/SSE boundaries.

## Local access boundary

Teamup's core API is local to the current OS user. The optional Web UI opens an
ephemeral listener on exact IPv4 loopback (`127.0.0.1`) and uses a per-launch
unguessable path and browser credentials; it is not a LAN or remote Web server.
Do not expose that listener through a reverse proxy or change it to a wildcard
bind. Remote-device access belongs in an explicitly installed bridge that owns
remote authentication and receives only its approved Teamup API permissions.

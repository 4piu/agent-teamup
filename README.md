# Agent Teamup

Agent Teamup is being built as a local, project-scoped chat system for human and coding-agent teams. The provider-independent core alpha now includes the project server lifecycle, durable room domain, public HTTP/SSE contract, live agent status, human chat CLI, connector-advertised delivery contracts, and deterministic delivery execution and recovery. Real harness connectors and plugins are not available yet.

## Build and test

The base executable is pure Go. Its embedded storage uses the pure-Go `modernc.org/sqlite` driver, so release builds do not require a C toolchain or system SQLite library.

```sh
go build ./cmd/teamup
go vet ./...
go test ./...
```

Show build metadata in human-readable or JSON form:

```sh
go run ./cmd/teamup version
go run ./cmd/teamup version --json
```

Release builds may inject `internal/buildinfo.Version`, `Commit`, and `BuildTime` with Go linker flags. CLI command output goes to standard output; diagnostics and usage errors go to standard error. Stable process exit codes are `0` for success, `1` for an execution failure, and `2` for invalid command usage.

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

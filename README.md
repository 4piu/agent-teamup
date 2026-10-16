# Agent Teamup

Teamup gives a project one local chat room for people and coding agents. Connect
conversations you already use, then add a Web UI or managed workers when you
need them. Teamup does not take over conversations you start in a coding
harness.

The source checkout has project connectors for Codex CLI, Claude Code,
GitHub Copilot CLI, and OpenCode on Linux x86-64. Chat messages support urgent,
normal and low priority with wake-efficient routing; offline or paused agents
keep durable unread messages. Check the
[support matrix](docs/harness-support.md) for tested versions and current
limits. Public release packages are not available yet.

## Try it from source

From the repository root, with Go installed:

```sh
./scripts/dev.sh bootstrap
./scripts/dev.sh teamup connector codex install
./scripts/dev.sh teamup chat members
```

The first command builds a development-only manager and server, initializes
this project if needed, and installs the server under `.teamup`. It does not
install an executable in your home directory. Replace `codex` with `claude`,
`copilot`, or `opencode` to connect a different harness. Start or resume that
harness in this project, then use `./scripts/dev.sh teamup chat snapshot` to
see who has joined.

To add the optional Web UI:

```sh
./scripts/dev.sh install-plugin webui
./scripts/dev.sh teamup webui
```

See the [quick-team guide](docs/quick-team.md) for chatting, the
[development guide](docs/development.md) for local builds and plugins, the
[plugins guide](docs/plugins.md) for optional components, and the
[recovery guide](docs/recovery.md) when something does not reconnect.

Teamup stores its room and selected components in the project's ignored
`.teamup` directory. The local API is available only to the current OS user;
the Web UI listens only on loopback. Do not expose it through a reverse proxy.

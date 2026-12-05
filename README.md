# Agent Teamup

Teamup gives a project one local chat room for people and coding agents. Connect
conversations you already use, then add a Web UI or managed workers when you
need them. Teamup does not take over conversations you start in a coding
harness.

Teamup is available for Linux x86-64, with project connectors for Codex CLI,
Claude Code, GitHub Copilot CLI, and OpenCode. Chat messages support urgent,
normal and low priority with wake-efficient routing; offline or paused agents
keep durable unread messages. Check the
[support matrix](docs/harness-support.md) for tested versions and current
limits.

## Get started on Linux

Run the nightly installer from the folder you want to use for your Teamup room.

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/download/nightly/install.sh | sh -s -- --channel nightly
```

There is no stable release yet. Teamup 0.1.0 will follow macOS and Windows
support. Once the first stable release is available, use the command below.
The installer offers a channel choice in a terminal and defaults to stable
for new projects.

```sh
curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh
```

The installer offers the **Web UI** and **Agent manager**. See the
[quick-team guide](docs/quick-team.md#1-initialize-the-room) for plugin choices
and setup.

Run `teamup update` from your project folder to update Teamup and its installed
first-party plugins. Run `teamup update --channel nightly` to switch the
project to the nightly channel and update. Check `teamup status` for an update
notice. In the Web UI, room operators see a dot on **Settings** when an
installed first-party plugin has an update. See the
[release and update guide](docs/quick-team.md#release-channels-and-updates)
for channel choices and update notices.

## Try it from source

From the repository root, with Go installed:

```sh
go run ./cmd/teamup self-update --from .
teamup setup --from . --connect codex
teamup members
```

The first command builds and installs the manager. Setup initializes this
folder, installs the project core, connects Codex and starts the room.
Replace `codex` with `claude`, `copilot`, or `opencode` to connect a different
harness. Start or resume that
harness in this project, then use `teamup snapshot` to
see who has joined.

To add the optional Web UI:

```sh
teamup install --from . --plugin webui
teamup open
```

See the [quick-team guide](docs/quick-team.md) for chatting, the
[development guide](docs/development.md) for local builds and plugins, the
[plugins guide](docs/plugins.md) for optional components, and the
[recovery guide](docs/recovery.md) when something does not reconnect.

Teamup stores its room and selected components in the project's ignored
`.teamup` directory. The local API is available only to the current OS user;
the Web UI listens only on loopback. Do not expose it through a reverse proxy.

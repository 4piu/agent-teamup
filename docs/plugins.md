# Optional plugins

The `teamup` examples below use the user-level manager from the
[quick-team guide](quick-team.md). It dispatches to the selected project's
`.teamup/bin/teamup-core`; calling that core explicitly is equivalent.

Teamup's optional components are separate bundles selected by each project.
The manager downloads release/URL bundles only when asked; it never enables
them as part of installation. A local bundle install
copies a validated bundle into `.teamup/plugins`, records the exact selection
in `.teamup/toolchain.json`, and leaves service enablement as a separate,
project-specific permission decision. No user-level plugin registry is used.

No release bundles are published yet because Teamup's root project license has
not been selected. The manager accepts a local bundle directory or `.tar.gz`
archive, an explicit HTTPS archive URL, or a first-party package selector
when releases become available.

## Install or update a bundle

Build or unpack a first-party bundle into a directory containing
`manifest.json`, its declared executable, `LICENSE`, and
`THIRD_PARTY_NOTICES.txt`. From an initialized, pinned project:

```sh
cd /absolute/path/to/project
teamup install /absolute/path/to/unpacked-bundle
teamup plugin list
```

The manager copies files into an immutable digest-named project path and
selects that exact manifest. It does not launch or enable the plugin. For a
first-party release it fetches the published checksum automatically. For an
explicit HTTPS URL, `--sha256` is optional: without an independently obtained
checksum, Teamup records the downloaded hash but does not independently
authenticate the publisher.

The source directory can be removed after a successful local install. `plugin
list` shows only this project's selected bundles. For local development,
`plugin select /absolute/path/to/manifest.json` selects an external manifest
without copying it; keep that directory in place while selected.

To update, first close a foreground client or disable/stop the service in this
project, then install the new local bundle. An enabled selection cannot be
replaced. For an external development selection, use `--replace` explicitly:

```sh
teamup plugin select /absolute/path/to/new/manifest.json --replace
```

## Web UI

The Web UI is a foreground client. Install or select it, enter an initialized Teamup
project, and run:

```sh
teamup webui
```

`teamup plugin run teamup.webui` is equivalent. A client is not project-enabled
and is never auto-started. Closing its last browser session ends the launcher
after a short grace period; `Ctrl-C` also stops it. Its listener is an
unguessable, per-launch IPv4 loopback URL. Do not expose it through a LAN bind
or reverse proxy.

## Session manager

The [harness support matrix](harness-support.md) compares the available and
experimental profiles feature by feature.

The session manager supports external Codex CLI/App Server `0.153.4` and
`0.154.0`, Claude Code `2.1.278`, GitHub Copilot CLI `1.0.86`, and OpenCode
`2.0.10` managed profiles on Linux x86-64. Codex support is exact-version, not
a semver range; the example retains the `0.153.4` baseline. Install and
authenticate the selected harness in its normal user-owned store first.
Teamup neither bundles nor copies provider credentials.

Create a private JSON configuration outside the repository. Replace the
workspace, model, and executable values with canonical absolute paths and an
actual model/effort pair reported by that Codex version:

```json
{
  "format_version": 1,
  "profiles": {
    "default": {
      "adapter": "codex-app-server",
      "supported_version": "0.153.4",
      "workspace": "/absolute/path/to/project",
      "codex_binary": "/absolute/path/to/codex",
      "teamup_binary": "/absolute/path/to/project/.teamup/bin/teamup-core",
      "model": "replace-with-a-supported-model-id",
      "reasoning_effort": "low",
      "sandbox": "danger-full-access",
      "approval_policy": "never",
      "allow_external_clients": true
    }
  }
}
```

`allow_external_clients` is optional and Codex-only. Omit it for the stable
dedicated-stdio topology. When enabled on exact `0.153.4` or `0.154.0`, the
manager owns one private App Server while allowing Codex's native TUI to attach
to a ready binding. Find the binding ID through `worker.list`, `worker.inspect`,
or the Web UI, then run the selected session-manager executable directly:

```sh
/absolute/path/to/teamup-session-manager codex attach \
  --config /absolute/path/to/session-manager.json \
  --binding bnd_replace_with_exact_binding_id
```

This profile is experimental because Codex labels its remote transport
unsupported. It does not change binding identity or transfer controller
ownership to the TUI. Exiting the TUI leaves Teamup control alive. Releasing
the binding, stopping the manager/server, or a manager crash disconnects the
TUI but preserves the native conversation; Codex may remain open retrying the
now-absent endpoint until you exit it. Teamup never kills that user-owned TUI.
Only ready, persisted workers are attachable; zero-turn and ephemeral threads
are not. Plan-mode `request_user_input` stays owned by the initiating TUI.
MCP elicitation and permission-supervised attachable profiles are not supported.

For a manager-owned Claude conversation, install the shared Claude connector
and use a Claude profile instead. The command authorizes the adapter and also
installs the BYOC entry in the project's `.mcp.json` plus its identity and
lifecycle hooks in `.claude/settings.json`. On the pinned Linux profile the
BYOC connector advertises native session messaging when Claude provides its
verified per-session endpoint, and otherwise remains pull-only.
Claude enrollment and live model/effort changes are not supported; spawn, idle
release, and exact acquire are supported:

```sh
cd /absolute/path/to/project
teamup connector claude install
```

```json
{
  "format_version": 1,
  "profiles": {
    "claude": {
      "adapter": "claude-stream-json",
      "supported_version": "2.1.278",
      "workspace": "/absolute/path/to/project",
      "claude_binary": "/absolute/path/to/claude",
      "teamup_binary": "/absolute/path/to/project/.teamup/bin/teamup-core",
      "model": "haiku",
      "reasoning_effort": "low",
      "sandbox": "danger-full-access",
      "approval_policy": "never"
    }
  }
}
```

The managed Claude profile uses a request-local, strict MCP configuration and
does not consume the project BYOC entries. Those entries are for user-started
Claude sessions, which can use room tools but advertise no inbound native
delivery method. The hook fails closed if an in-process Claude transition no
longer matches the MCP child's original identity. Restart an already-running
Teamup server after changing the adapter authorization.

For a manager-owned Copilot conversation, authorize/install the shared Copilot
connector and use the pinned ACP profile:

```sh
cd /absolute/path/to/project
teamup connector copilot install
```

```json
{
  "format_version": 1,
  "profiles": {
    "copilot": {
      "adapter": "copilot-acp",
      "supported_version": "1.0.86",
      "workspace": "/absolute/path/to/project",
      "copilot_binary": "/absolute/path/to/copilot",
      "teamup_binary": "/absolute/path/to/project/.teamup/bin/teamup-core",
      "model": "auto",
      "reasoning_effort": "low",
      "sandbox": "danger-full-access",
      "approval_policy": "never"
    }
  }
}
```

This managed profile supports spawn, redacted-reference enrollment of an
existing persistent conversation, idle release, exact acquire, persistent
room tools, and `copilot/execute-prompt` v1 inbound delivery through a
binding-scoped loopback HTTP MCP bridge. Delivery succeeds only when the exact
ACP prompt reaches a terminal result; it is not a durable queue or steer
receipt. Live model/effort discovery and mutation remain unsupported. The
project extension installed by the same command remains the separate BYOC
enqueue profile. Copilot `1.0.86` also returns `end_turn` after interrupting a
live tool with ACP cancellation, so the manager does not expose that ambiguous
signal as a cancel or interrupt operation.

For a manager-owned OpenCode conversation, install the shared project plugin
and use the pinned service profile:

```sh
cd /absolute/path/to/project
teamup connector opencode install
```

```json
{
  "format_version": 1,
  "profiles": {
    "opencode": {
      "adapter": "opencode-service",
      "supported_version": "2.0.10",
      "workspace": "/absolute/path/to/project",
      "opencode_binary": "/absolute/path/to/opencode",
      "model": "provider/model-id",
      "reasoning_effort": "native-variant-id",
      "sandbox": "danger-full-access",
      "approval_policy": "never"
    }
  }
}
```

The manager starts one authenticated, exact-loopback `opencode serve --stdio`
controller per acquired binding. It creates or loads only the pinned root
session, then asks the installed project plugin to attach that session without
submitting a synthetic prompt. Release stops the owned service and makes the
member offline while preserving OpenCode's native conversation; acquire loads
the exact conversation and must recover the same Teamup member. Multiple
managed workers in the same project are supported. Their project plugin
advertises native queue, steer, and interrupt-and-steer delivery with the same
receipts as BYOC OpenCode sessions. The manager can also enroll an exact
pre-existing root session by redacted reference. Live model/variant mutation
is not yet exposed for OpenCode.

The manager creates `session-manager.sqlite3` beside the configuration by
default. An optional `state_path` may name another canonical absolute path or a
path relative to the configuration. Keep the configuration directory private;
the state database is created as an owner-only regular file.

After installing the bundle, enable it in the selected project:

```sh
cd /absolute/path/to/project
teamup enable teamup.session-manager \
  --startup with-project --config /absolute/private/path/session-manager.json
teamup server up -d
teamup plugin run teamup.session-manager
teamup service operations teamup.session-manager
```

`with-project` gives the service one start attempt at the beginning of each
server lifetime. `plugin run` starts it explicitly when enablement happened
after the current server was already running, and is also the explicit restart
after an exit. There is no crash-loop supervisor or automatic restart.

Operations are discovered from the running service. For example, creating one
managed worker from the profile is explicit and destructive:

```sh
teamup service invoke teamup.session-manager worker.spawn \
  --input '{"profile_id":"default"}' \
  --idempotency-key first-managed-worker --yes
```

The manager supports inspection and controller acquire/release for Codex,
Claude, Copilot, and OpenCode. Existing-conversation enrollment supports
Codex, Copilot, and OpenCode; live model/effort configuration remains
Codex-only. Derive a public selector locally without putting the raw native ID
into command history:

```sh
teamup-session-manager reference copilot REPLACE_WITH_NATIVE_SESSION_UUID
teamup service invoke teamup.session-manager worker.enroll \
  --input '{"profile_id":"copilot","native_conversation_ref":"sha256:REPLACE"}' \
  --idempotency-key enroll-copilot-worker --yes
```

Use `reference codex` for a Codex thread or `reference opencode` for an OpenCode
root-session ID. A binding stays pinned to its native conversation; failure to
resume it is reported instead of silently creating a replacement.

## Discord bridge preview

The Discord bridge implementation and deterministic tests are complete, but it
is not a release-supported profile until the disposable live Discord gate
passes. Treat these instructions as a preview until that status changes.

Create a Discord application/bot, install it into one guild with the
`applications.commands` scope, and restrict its configured text channel to
`View Channel` and `Send Messages`. The profile requests Gateway intents `0`
and does not ingest ordinary Discord messages.

Store the bot token in a canonical absolute, non-symlink regular file owned by
the current user with mode `0600`. Create a canonical absolute, non-symlink
state directory owned by the current user with mode `0700`. The configuration
file itself must also be owner-owned mode `0600`:

```json
{
  "format_version": 1,
  "discord_guild_id": "123456789012345678",
  "discord_channel_id": "123456789012345678",
  "discord_owner_user_id": "123456789012345678",
  "bot_token_path": "/absolute/private/path/discord-token",
  "state_directory": "/absolute/private/path/discord-state"
}
```

Install the bundle, then from the Teamup project run:

```sh
teamup server up -d
teamup enable teamup.discord-bridge \
  --startup with-project --config /absolute/private/path/discord-bridge.json
teamup plugin run teamup.discord-bridge
teamup plugin status teamup.discord-bridge
```

The manual server hold keeps this project reachable only for the lifetime of
that server process. Teamup does not provide machine-reboot or crash recovery;
use an external supervisor around foreground `teamup server up` and the normal
selected `plugin run` path if that is required. Never put the bot token in an
argument, environment variable, manifest, or repository file.

## Disable or remove

Disable a service, then remove its selection from this project:

```sh
teamup disable teamup.session-manager
teamup plugin remove teamup.session-manager
```

For the Web UI, close it and run `teamup plugin remove teamup.webui`; it has no
project enablement. Removing a selection does not delete an external manifest
directory, plugin configuration, provider credentials, or Discord resources.
`teamup destroy --dry-run` previews complete project cleanup; `teamup destroy`
requires confirmation and preserves native harness conversations. Plugin-owned
configuration, credentials, or state deliberately placed outside `.teamup`
are outside its deletion boundary; remove those separately if no longer needed.

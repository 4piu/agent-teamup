# Optional plugins

The user-level `teamup` manager dispatches project commands to that project's
`.teamup/bin/teamup-core`. Optional components are separate bundles selected
per project. Installing a bundle does not enable it or grant it access to the
room. No user-level plugin registry is used.

No release bundles are published yet because the repository's root license has
not been selected. For now, build a development plugin and either select its
local manifest or install a staged local bundle, as shown in the
[README](../README.md#build-optional-plugins-for-local-development). The
manager also accepts complete archives and explicit HTTPS archive URLs.
First-party release selectors will work when releases exist.

## Install and configure a bundle

A bundle contains `manifest.json`, its declared executable, and
`THIRD_PARTY_NOTICES.txt`. `LICENSE` is optional for installation; first-party
release bundles include it. From an initialized project with a pinned core:

```sh
cd /absolute/path/to/project
teamup install /absolute/path/to/unpacked-bundle
teamup plugin list
```

The manager copies the bundle to an immutable digest-named location under
`.teamup/plugins` and records its exact selection in `.teamup/toolchain.json`.
The source directory can then be removed. For local development,
`teamup plugin select /absolute/path/to/manifest.json` selects an external
manifest without copying it; keep that source directory in place. An enabled
selection must be disabled before replacement. The public manifest and plugin
protocol are version 2; older bundles are rejected rather than migrated.

To replace an external development selection after disabling its service,
review the new manifest and run:

```sh
teamup plugin select /absolute/path/to/new/manifest.json --replace
```

Plugins may bundle non-secret `config-defaults/`. Teamup stores each exact
candidate beside the mutable project settings:

```text
.teamup/plugin-config/<plugin-id>/
  active/
  defaults/<version>-<bundle-sha256>/
```

Only the first install may initialize an absent `active/` from defaults.
Install, upgrade, downgrade, and enable never overwrite, merge, or migrate an
existing `active/`, even if it is empty. A plugin with incompatible settings
reports setup required. Third-party plugins own their private format; run
`teamup configure <plugin-id>` to see the conventional directory and follow
that plugin's setup instructions. Teamup does not offer a generic form editor.

`teamup enable <plugin-id>` displays the selected bundle's exact Teamup API
permissions and managed-adapter authority for approval. On a running server,
the grant takes effect immediately and Teamup attempts to start the service
once. If startup fails, the plugin remains enabled but unavailable, with the
failure shown by `teamup plugin status <plugin-id>`. Repeating `enable` may
retry a stopped service; it does not restart an unchanged running service.
`disable` revokes new access before stopping the owned process. Neither action
requires a chat-server restart. Changing active settings or the selected
artifact never silently restarts a service; disable and re-enable it
explicitly to apply such a change. Unexpected exits have no automatic restart.

For a first-party plugin that needs setup, `enable` guides missing settings in
a terminal before granting access. `teamup configure <plugin-id>` makes later
edits. A non-interactive call with missing setup fails with guidance; secrets
are not accepted as command-line values.

## Web UI

The Web UI is a foreground client, not an enabled service:

```sh
teamup install /absolute/path/to/webui-bundle
teamup webui
```

`teamup plugin run teamup.webui` is equivalent. Closing its last browser
session ends the launcher after a short grace period; `Ctrl-C` also stops it.
Its listener is an unguessable per-launch IPv4 loopback URL. Do not expose it
through a LAN bind or reverse proxy. Worker controls appear only when the
session-manager service is installed, enabled, and ready. The Web UI displays
observed harness/model choices and marks unavailable choices; operation-
specific limits not included in that catalog are still checked by the
manager. It does not edit arbitrary third-party plugin settings.

## Session manager

The [harness support matrix](harness-support.md) gives exact pinned versions
and feature boundaries. Install and authenticate the chosen harness through
its normal user-owned store first; Teamup does not bundle provider credentials.
Then install and enable the session-manager bundle:

```sh
teamup install /absolute/path/to/session-manager-bundle
teamup server up -d
teamup enable teamup.session-manager
teamup service operations teamup.session-manager
teamup worker options
teamup worker spawn
```

`worker spawn` presents numbered harness, model, and effort choices when run
in a terminal without `--harness`. `worker options` is read-only: its
availability is an observation, not a reservation. Codex and OpenCode can
expose native catalogs; an unknown default is not invented. Claude and
Copilot cannot enumerate a reliable pre-creation model/effort catalog in
this profile, so leaving those values out asks the harness to use its native
defaults. A named preset is optional. Explicit model/effort values for Claude
or Copilot require a matching preset that Teamup can validate before creating
a conversation.

For scripts, supply the selections and confirmation explicitly:

```sh
teamup worker spawn --harness codex --model REPLACE_WITH_ADVERTISED_ID --yes
teamup worker spawn --harness claude --yes
```

`worker.spawn` v2 and `worker.enroll` v2 require an explicit harness ID; they
never silently replace an unresumable pinned conversation. The same operations
remain available through `teamup service invoke` for advanced clients.
Existing-conversation enrollment uses an exact redacted native reference:

```sh
/absolute/path/to/teamup-session-manager reference copilot REPLACE_WITH_NATIVE_SESSION_UUID
teamup worker enroll --harness copilot --reference sha256:REPLACE --yes
```

Use `reference codex` for a Codex thread or `reference opencode` for an
OpenCode root-session ID. Claude exact enrollment is not implemented; the
manager rejects it before native effect. A native conversation remains owned
by its harness and survives Teamup process loss.

Managed spawn/enroll prepares Teamup-owned connector material automatically
before launch. Do **not** run `teamup connector <harness> install` for a
managed-only worker. That explicit command is for a user-started BYOC chat;
Teamup preserves unrelated harness MCP, hook, and extension configuration.
Native harness login or trust decisions remain yours. In particular, Codex
may require human approval of its project SessionStart hook on first use;
Teamup cannot silently grant that trust.

The session manager works without a plugin-wide settings file. It derives the
project workspace from its active directory and stores its state database
there. Advanced named presets may be placed in
`.teamup/plugin-config/teamup.session-manager/active/session-manager.json`;
they are optional and must belong to the same project. Its `state_path`, if
provided, must also remain inside that active directory. Updating this file
does not silently restart the service. The exact Codex native TUI attach
profile remains experimental; see the manager's `codex attach` command help
before relying on it.

Disabling session manager stops Teamup-owned controllers and preserves native
conversations and room history. The active controller count may be unknown
or change before shutdown, so the CLI asks for confirmation; scripts must
pass `teamup disable teamup.session-manager --yes`.

The new automatic managed-setup path has deterministic tests, but its exact-
version native end-to-end gate is still pending for each advertised harness.
Locally installed Codex, Claude, and OpenCode versions currently differ from
the pinned versions, and the exact Copilot gate has not yet run. Do not treat
that gap as evidence of compatibility with an untested newer harness.

## Discord bridge preview

The Discord bridge has deterministic tests but is not release-supported until
its disposable live Discord gate passes. It connects one bot to one guild,
one text channel, and one owner account; it uses application commands and
does not ingest ordinary Discord messages. Restrict that channel's Discord
ACLs to the intended users.

First create the bot in Discord and store its token in an existing canonical,
non-symlink regular file owned by your OS user with mode `0600`. Then:

```sh
teamup install /absolute/path/to/discord-bridge-bundle
teamup configure teamup.discord-bridge
teamup server up -d
teamup enable teamup.discord-bridge
teamup plugin status teamup.discord-bridge
```

The guided `configure` command asks for the guild, channel, and owner IDs and
the path to that private token file. It copies the token into
`.teamup/plugin-config/teamup.discord-bridge/active/bot-token`, writes a
private `config.json`, and creates a private state directory under `active/`.
The source token file is left untouched. Nothing prints the token or passes it
in an argument. If setup is missing, interactive `enable` offers the same
guide before it commits enablement. Later configuration changes require an
explicit disable/re-enable; Teamup does not silently restart the bridge.

The manual server hold keeps the bridge reachable when all room members are
offline. It lasts only for that server process; Teamup does not provide
machine-reboot supervision. Never put the bot token in a repository file,
manifest, argument, or environment variable.

## Disable or remove

```sh
teamup disable teamup.session-manager  # confirms worker-controller shutdown
teamup plugin remove teamup.session-manager
```

For the Web UI, close it and run `teamup plugin remove teamup.webui`; it has
no project enablement. Removing a selection does not delete active plugin
configuration. `teamup destroy --dry-run` previews recognized project-owned
plugin configuration trees, including private files without printing their
contents. `teamup destroy` requires confirmation and removes those trees with
the project, while preserving provider-native conversations. Files deliberately
kept outside `.teamup`, such as the Discord source token file, remain yours to
remove separately.

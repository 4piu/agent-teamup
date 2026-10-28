# Optional plugins

The `teamup` manager dispatches project commands to that project's
`.teamup/bin/teamup-core`. Optional components are separate bundles selected
per project. Installing a bundle does not enable it or grant it access to the
room. No user-level plugin registry is used.

No release bundles are published yet. From the source checkout, use the
[development helper](development.md) to build and install the plugins you
need. It produces complete bundles and keeps generated files in the checkout;
you do not need to assemble files or set executable paths. Once releases
exist, the manager will also accept published archives and release selectors.

## Install and configure a bundle

A bundle contains `manifest.json`, its executable, and
`THIRD_PARTY_NOTICES.txt`. A `LICENSE` file is optional; Teamup preserves one
when supplied. From a bootstrapped source project:

```sh
teamup install --from . --plugin session-manager
teamup plugin list
```

The manager copies the bundle to an immutable digest-named location under
`.teamup/plugins` and records its exact selection in `.teamup/toolchain.json`.
The generated build directory can then be cleaned without deleting the
installed copy. You can install or update a plugin while the room server is
running; installation alone does not start it or change its enablement. A
running server keeps using its pinned service bundle until that server
restarts; `teamup plugin status <plugin-id>` shows when a restart is needed.
The public manifest and plugin protocol are version 2; older bundles are
rejected rather than migrated.

Teamup records the exact files it owns before publishing install bytes. After
an interrupted install it removes only files and stages that still match that
record. A truncated or changed partial file is retained and reported for
diagnosis rather than deleted by path-name guesswork; inspect the reported path
before retrying or removing it manually.

A plugin may bundle its non-secret default settings as
`config-defaults/settings.json`, one JSON object and nothing else. Install
writes it, once, as the plugin's file in the room's configuration folder:

```text
.teamup/config/plugins/<plugin-id>.json
```

Install, upgrade, downgrade and enable never overwrite, merge, or migrate a
file that is already there. The room loads the file with the rest of its
configuration (`teamup config show`, `teamup config reload`), so a defaults
file the room could not load is refused at install time. A plugin with
incompatible settings reports setup required. Third-party plugins own their
private format; run `teamup configure <plugin-id>` to see where the settings
live and follow that plugin's setup instructions. Teamup does not offer a
generic form editor.

`teamup enable <plugin-id>` enables the selected bundle for this project. On a
running server, the change takes effect immediately and Teamup attempts to
start the service once. Plugin status shows its declared resource access. If
startup fails, the plugin remains enabled but unavailable, with the
failure shown by `teamup plugin status <plugin-id>`. Repeating `enable` may
retry a stopped service; it does not restart an unchanged running service.
`disable` revokes new access before stopping the owned process. Neither action
requires a chat-server restart. Changing a plugin's active settings never
silently restarts a service; disable and re-enable it explicitly to apply such
a change. The server attempts to restart an enabled service after an unexpected
exit or lost heartbeat, waiting for the old process to exit first. Recovery uses
the same pinned bundle and active settings and is cancelled by disable or server
shutdown. Persistent restart failure remains visible in plugin status.

A service's standard error output is kept in
`.teamup/logs/plugins/<plugin-id>.stderr.log`, plus one previous file ending in
`.1`; each is at most 64 KiB. The files are private to your user. Teamup
redacts the service's own session credential, but cannot recognize every
secret a plugin might print. `teamup destroy` removes these logs. If the log
cannot be opened safely, the service does not start and the start request
reports the error.

For a first-party plugin that needs setup, `enable` guides missing settings in
a terminal before granting access. `teamup configure <plugin-id>` makes later
edits. A non-interactive call with missing setup fails with guidance; secrets
are not accepted as command-line values.

## Web UI

The Web UI is a foreground client, not an enabled service:

```sh
teamup install --from . --plugin webui
teamup webui
```

One Web UI server runs per project; a second one for the same project
refuses to start. At startup it prints its address and the current pairing
code (`XXXX-XXXX`), and tries to open your browser. A new browser enters the
code and a name for itself once; after that it is a trusted browser and
returns to the same address without a code, across restarts, until it is
revoked or expires. Clearing or losing the browser cookie can require
pairing again even when server trust has no expiry. The code changes every
ten minutes and after each use; ten wrong codes lock pairing until the next
scheduled ten-minute window. A successful pairing changes the code but does
not reset the window's failed guesses. Settings → Trusted browsers shows the
current code, lists paired browsers with when they were added and last used,
renames or revokes them (including the one you are using), and can turn on
expiry for a browser not opened for a chosen number of days. Trust has no
expiry by default. Revoking a browser closes its authenticated streams and
refuses new calls; its page stays open for repair. Work already admitted
is not undone.
The server keeps running until you press `Ctrl-C`, even if no browser opens
or you close the tab.
While a tab is connected, you are using the project, so the Web UI keeps an
on-demand server awake regardless of its idle timeout setting and starts it
again if it has stopped; with no tab connected, the server can stop as usual.
On a remote machine (SSH, VS Code Remote), forward the printed port and open
`127.0.0.1:<port>`; with the default binding, other host names are refused.
By default its listener chooses an available IPv4 loopback port on first
start, saves it in `.teamup/plugin-config/teamup.webui/active/listen.json`,
and reuses it after restarts. To choose another default, stop the Web UI and edit that
file to contain `{"port":7326}` with an integer from 1 through 65535. An
occupied port or an invalid or unreadable file fails visibly; the server
does not choose a replacement port. Changing the port may require pairing again.
`teamup webui --listen HOST:PORT` overrides the address for that run only,
without reading or changing the saved default, including when you explicitly
choose port `0`. A specific address accepts only itself (and the name you
gave) as the host; a wildcard such as `0.0.0.0:7326` accepts any host name on
that port. For a non-loopback address it prints a warning: plain HTTP is not
confidential, so anyone on the network path can read or alter traffic,
including pairing codes and browser credentials.
Behind a reverse proxy that serves the Web UI under a path, add
`--public-url https://host/prefix/`: it is then the only accepted address,
and its path prefix is kept on every request. The proxy must pass the
original `Host` and the whole path through unchanged; the Web UI does not read
`Forwarded` headers. Changing the public address or prefix may require
pairing again. Each project behind one proxy keeps its own browser trust.
The earlier sign-in link (an address ending in `#secret`) no longer works.
Each person's ⋯ menu holds their
actions (message, pause, rename, remove from room); "Add agent" is the ＋ in
the People header; plugins are under Settings. Worker controls appear only
when the session-manager service is installed, enabled, and ready. The Web UI displays
observed harness/model choices and marks unavailable choices. It can show
bindings and offer Pause for supported managed Codex and Claude workers;
Stop task appears only for a Codex worker while Pause is pending. The manager
still checks each action against current worker state. The Web UI does not
edit arbitrary third-party plugin settings. A channel's pencil opens its
name, description, instruction and agents with one Save; saving an emptied
instruction clears it. New channel can set the first instruction too: the UI
creates the channel, then sets its instruction, and says so if only the first
step succeeded. Member pictures are generated in the browser, nothing is
fetched. A member's Edit details offers other pictures; the choice is saved in
`.teamup/plugin-config/teamup.webui/active/avatars.json`, so every browser
and launch for the project shows it. The Web UI's project alias is shared by
browsers through `project.json` in the same directory; it does not change the
project's identity in the CLI or agents. Only the Web UI uses it. A member without
a choice gets a picture drawn from its member ID. The owner's order for the channel and
member lists is saved the same way, in `sidebar-order.json` in that directory:
one document with both lists of IDs, replaced whole under a revision, so a
second browser's stale move is refused with the current order and repeated
rather than merged. It is read on load, after the browser's own save and when the window
gains focus; agents never see it and it changes nothing about messaging or
membership. The file is at most 256 KiB (about 8,000 IDs in total): a larger save is refused
with `order_too_large` and the saved order is kept, and a larger file on disk is
reported like an invalid one and never reset. Turning on the bell shows a test
notification, so a browser or system setting that hides notifications shows
up right away; the speaker beside it turns the short chime on or off. If a channel-create response is
lost, the UI keeps that exact submitted draft for an explicit retry; it does
not resubmit automatically or reuse its request identity for a different
draft.

The search box centered in the app banner (or `/`) searches message text in
all channels by default. Results appear in a scrollable dropdown and load more
as you reach the bottom; choose
“This channel” to narrow them. Choosing a result opens its exact message,
without losing your draft. Escape or a click outside closes the dropdown.

Settings → General → “Show read and seen receipts” hides those indicators in
this browser. Messages are still marked read, and failure warnings stay visible.
“Hide my own read and seen receipts” hides only your indicators, not others'.

Your two-line profile sits below the channel list. Click it to choose Available,
Busy or Away, or change automatic-away timing. Its colored dot is your declared
status when connected, and turns grey while offline or disconnected; the
tooltip names both status and connection.
Status changes neither delivery nor alerts.
The pencil beside it edits your nickname and avatar directly; no menu is needed.
The profile menu sets automatic away after inactivity (10 minutes
by default; Off or 5/10/15/30/60 minutes). Keyboard, pointer and focus activity
restore an automatic away, but never override a Busy or Away you chose.
Tabs share activity within this browser; devices can briefly disagree until
your next input. Turning automatic away off does not itself clear Away.

Settings → General → “Send messages with” chooses Enter or Ctrl+Enter / ⌘+Enter.
The default is Ctrl+Enter / ⌘+Enter. Shift+Enter always adds a new line;
the other Enter combination also adds a line. IME composition never sends.

“For you” above the channel list shows messages you sent, received (including
messages to everyone), or that directly reply to yours, across all channels,
newest first. Load older to continue. These are previews; opening one takes
you to the message in its channel, where it is marked read as usual. Your
draft stays intact while browsing.

Attach files with the paperclip below the input, by dropping files, or by pasting a
screenshot. A message can contain files without text. Selected files stay with
the draft's original channel until you explicitly retarget it. The current
file-size and file-count limits appear in brief errors and the picker tooltip;
an over-limit selection stays intact so you can remove files. Upload
progress measures the request body, not durable admission. An uncertain send
keeps its exact message, files, order and request key for an explicit retry.
Click a selected image to preview it before sending. Text files open in a
plain-text tab; other types download. Previewing never uploads the file.

Sent files appear by name, never as inline images. Click a PNG, JPEG, GIF or
WebP for a full-screen dark overlay with zoom, drag-to-pan, Fit, Download and
Close; Escape returns to the file. Plain text and `.log`/`.txt` files open in a
new tab. Other types, including HTML, SVG and PDF, download. Every file also
has a download icon. Long file names stay on one line; hover for the full name.
Replies, search and For you show attachment counts rather than file previews.

The banner keeps the title, sound, notifications, Channels/Members on phones,
and Settings. Theme, accent colour and project rename live only in Settings → General.
The accent is one of six presets (Teal, the default, Blue, Violet, Rose, Amber and Slate),
chosen under Appearance next to the theme and remembered by each browser for each
project address (key `teamup.webui.v1:` plus project ID, public prefix and name). A stored
value that is not a preset is kept as it is, Teal applies, and a notice names the Accent
colour setting until you pick a preset; blocked or full storage keeps the choice for the
tab only, with a notice. The colours, radii, type sizes, shadows, layers, spacing and
motion of the whole page come from design tokens (`tokens.css`, `accent-presets.css`), and
a test rejects a raw value anywhere else, custom properties included. The project name is shown there too. Save without changing it just closes
the rename dialog. Settings tabs scroll sideways
when needed. Search previews show up to three lines; open a result for its body.
Settings and channel-details drawers close on Escape or a click outside.
Their attachment lists also load more automatically when you reach the bottom.

Room-wide instructions live in Settings → General, separately from channel
instructions. Everyone can read them; an operator can edit or clear them with
the pencil button. Save is explicit. If someone else edits while your draft is
open, compare the current version before choosing which draft to save. After an
uncertain save, refresh before trying again.

New rooms start with concise collaboration guidance. Existing rooms are not
backfilled: an operator must initialize their instructions. Agents receive the
whole policy when joining, and later updates with a fitting tool result. They
can request it explicitly with `read_instructions {"room":true}`. Idle agents
may receive a content-free hint; busy or offline agents see the update on their
next interaction. Native memory support varies, so Teamup provides guidance
without claiming that an agent saved or understood it.

Operators can manage files in Settings → Attachments for the whole room, or
in a channel's settings for that channel. Sort largest or newest first, load
more, or jump to the original message. Totals describe tracked, non-removed
files; they do not measure the filesystem. Removing a file requires
confirmation and is permanent: its message and metadata stay, marked removed.
Copies already opened or downloaded cannot be recalled. Channel deletion also
deletes its files; files otherwise have no automatic age-based cleanup.

Only the Web UI's actions count as use of the room: sending, dismissing,
changing settings, pausing. Viewing, scrolling history and the live stream do
not. So an open but unused tab does not keep the server up. When the server
stops, the tab cannot start it again. It shows "disconnected; the room may be
stopped" with the command to start it (`teamup server up`, or open the Web UI
again). It says "stopped" only after it saw an explicit stop.

## Session manager

The [harness support matrix](harness-support.md) gives tested versions
and feature boundaries. Install and authenticate the chosen harness through
its normal user-owned store first; Teamup does not bundle provider credentials.
Then install and enable the session-manager bundle:

```sh
teamup install --from . --plugin session-manager
teamup server up -d
teamup enable teamup.session-manager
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
a conversation. A Codex `setup_required` catalog result can still allow a
managed launch to prepare its project hook; explicit hook trust remains your
decision, and the launch must be retried after trust is granted.
Chat message priorities are urgent, normal and low; connector wake frames keep
the priority and normal wake classes. Normal agent messages may coalesce,
urgent and human-authored normal messages bypass that window, and low messages
stay quiet until covered or due. A connector may include the complete unread
inbox page in a native wake only when an unsolicited wake starts an idle turn,
one passive inbox read finds only complete entries, the whole rendered page
fits `min(wake_inbox_bytes, max_tool_result_bytes)`, and a best-effort check
finds no applicable instruction update pending. Otherwise the wake carries
the usual short summary. The default `wake_inbox_bytes` is 8192 UTF-8 bytes; zero disables
inbox content, and the room setting takes effect after server restart. An
ordinary inbox excerpt is never widened for a wake. This native wake text does
not change seen, acknowledgment, instruction-presentation or wake state; after
handling an item, the agent acknowledges its ID explicitly. Busy or queue-only
routes, Claude's prompt hook, and managed Claude without fresh idle evidence
continue to use the summary. The SSE `mailbox.wake` frame remains content-free.
A native submission is only an attempt to wake the agent, not proof that it
read the mailbox, completed the task or replied. Offline and paused agents
retain durable unread mail. Native route details are implementation evidence,
not sender-selectable methods.

For scripts, supply the selections and confirmation explicitly:

```sh
teamup worker spawn --harness codex --model REPLACE_WITH_ADVERTISED_ID --yes
teamup worker spawn --harness claude --yes
```

Scripted spawn and enrollment require an explicit harness ID; they never
silently replace a conversation that cannot be resumed. The same operations
remain available through `teamup service invoke` for advanced clients.
Use `teamup service operations teamup.session-manager` to inspect that
service's public operation names and input contracts.
Existing-conversation enrollment requires the exact native conversation ID
from Codex, Copilot, or OpenCode:

```sh
teamup worker enroll --harness copilot --native-id REPLACE_WITH_NATIVE_SESSION_UUID --yes
```

For Codex, use its thread ID; for OpenCode, use its root-session ID.
`worker enroll` can prompt for the ID in a terminal. Claude
existing-conversation enrollment is not implemented; Teamup
rejects it before starting native work. A native conversation remains owned
by its harness and survives Teamup process loss.

Enrolling an existing Codex conversation after its BYOC connector disconnects
retains the same room member and history. Teamup does not allow a second active
controller to attach to that member while the first remains online.

To inspect and control a managed worker:

```sh
teamup worker list
teamup worker show
teamup worker pause
teamup worker resume
```

In a terminal, `show`, `pause`, and `resume` offer a numbered binding list and
the changing actions ask for confirmation. In a script, supply the binding ID
and `--yes` for a changing action; `--json` is available for structured output.
These commands inspect the latest binding state before acting, so an outdated
choice fails instead of controlling a different worker.

Pause is available for managed Codex and Claude workers. The first Pause
cancels queued-but-not-started messages admitted before its fence. It returns
`pausing` while any current task finishes, then releases the controller and
reports `paused`. Pause does not interrupt that task or remove the worker or
native conversation. New messages sent while paused remain in Teamup's durable
pending queue; replaying the same Pause does not clear them. On safe resume the
worker receives the complete timestamped backlog in original order, and its
controller and room attachment must be ready before delivery resumes. Resume
does not restart an interrupted task.

A failed Pause blocks native delivery while safe cleanup retries. A live task
is not interrupted; a lost controller must be verified gone and its ownership
released. Successful cleanup returns the same worker to `paused`, ready for
explicit Resume. If cleanup cannot be proved, inspect the worker rather than
starting a replacement conversation.

Managed release blocks further native input before stopping a controller. If
Copilot or OpenCode cannot finish draining admitted work, release fails and
retains the controller; input may remain blocked. Inspect its state and retry
release after the task is idle. This does not add Pause or Stop task support
for either harness.

Copilot onboarding waits for validated room attachment and completion of its
setup turn, with no default task-duration deadline. The setup instruction asks
the agent to finish that turn after reviewing context. Protocol setup and
owned cleanup still have bounded waits; failed communication triggers cleanup
even before the worker is ready. Unverified termination or connector cleanup
retains the owned handles and an uncertain result for inspection. No user
timeout setting or public ACP Stop task control is added.

For a Codex worker in `pausing`, you can separately request interruption:

```sh
teamup worker stop-task
```

Stop task is available only for Codex in this state. It reports success only
when Codex confirms that the exact active task ended as interrupted. Success
confirms interruption of the exact turn, not that every command it started has
exited. The worker stays pausing until its controller is released; commands
may continue during that interval. The paused state confirms controller
release. Processes left running after an abrupt harness shutdown are a
harness-owned limitation, outside Teamup's cleanup guarantee. If the result is
uncertain, inspect the native conversation and worker before taking another
action. This control does not dismiss the worker. A disposable Codex
managed test verified Pause, exact-turn Stop task, and Resume against the
native controller with a test delivery fence. A separate disposable live Web
UI check with Codex CLI `0.160.0` and `gpt-5.6-luna`/low verified a busy task,
Pause fencing, a later queued message, exact-task Stop, and release into paused
state without changing the binding, member, or native conversation. Its room,
native home, and processes were removed.

Managed spawn/enroll prepares Teamup-owned connector material automatically
before launch. Do **not** run `teamup connector <harness> install` for a
managed-only worker. That explicit command is for a user-started BYOC chat;
Teamup preserves unrelated harness MCP, hook, and extension configuration.
Native harness login or trust decisions remain yours. In particular, Codex
may require human approval of its project SessionStart hook on first use;
Teamup cannot silently grant that trust.

The session manager works without any settings. It derives the project
workspace from its active directory and stores its state database there. Its
own settings are the file `.teamup/config/plugins/teamup.session-manager.json`
(its binary paths and timings; the state database is always
`session-manager.sqlite3` in the active directory and no setting moves it), and
named worker templates are
`.teamup/config/templates.json`: one object mapping a template ID to the
adapter, model, reasoning effort, sandbox, approval policy, base instructions
and the other profile fields. After editing either file, run
`teamup config reload`. A template change applies to the next worker created;
running workers keep what they started with. A template whose format is wrong
is refused at reload, with a line for the problem, and nothing is applied. A
spawn that names a template the room doesn't list says so. A Copilot template
must use `sandbox` `danger-full-access` and `approval_policy` `never`, and must
set `model` and `reasoning_effort` together or omit both.

The session manager owns restart behavior in its plugin section:

```json
{"restart_policy": {"default": "last_state"}}
```

The default is `last_state`: preserve each worker's running intent across a
room restart. `on` also starts eligible stopped workers; `off` clears running
intent at host initialization so no worker returns automatically. This step
runs only for a host session launched by server startup. A worker started by
the owner afterwards keeps running. The old room key
`agents_after_server_restart` is retired; startup ignores it with a warning,
and reload refuses it until it is removed.

Installed bundles declare their configuration schemas in the manifest's
`config_schemas` map, with configuration-file names as keys and bundle-relative
schema paths as values. The session manager declares both `templates.json`
and `plugins/teamup.session-manager.json`. Every selected bundle declares its
schemas even while disabled. Reload validates the whole configuration against
those schemas, applying everything or nothing, and reports each schema error
with its file and JSON pointer. Without a declaring host, templates stay on
disk but do not apply; the command reports `templates.json: not used (no
installed host declares it).`

At startup a defective file or setting is left out while valid configuration
continues to apply. Warnings remain in `teamup config show` and the server log
until a successful reload. A malformed whole `settings.json` refuses startup.
A missing or broken bundle schema leaves that bundle's host unloaded while
the room starts. At reload, its declared files are excluded while the rest of
the configuration applies; the bundle problem line remains visible. A changed
file belonging to that bundle reports `<file>: not applied; the host is not loaded.`
instead of `changed`. Repair or
reinstall the bundle and successfully reload to
retry its enabled host. These configuration changes never restart an already
running worker.

Starting several Claude workers at the same instant can make some of them fail. The
session manager therefore starts Claude workers at least `managed_claude_launch_gap_ms` apart, one launch after another
in the order they were asked. The key is optional in the plugin's settings file; the default is `3000` (3 seconds), and the
range is `0` to `60000`, where `0` starts them without waiting. Owner Resumes and automatic restarts after a server start
share the gap, so the fourth of four Resumes waits about nine seconds by default. The value is read when the service
starts, so changing it takes effect after the same disable and re-enable, or server restart, as the other settings.

Without a `teamup_binary` override, managed workers use this room's installed
core, `.teamup/bin/teamup-core`; Teamup does not search `PATH` for a `teamup`
executable. When a managed Copilot launch fails, the worker command result
names the failed step and its cause. For any harness, the session manager's
service log may have more detail. Direct attachment to a managed Codex
TUI remains experimental and is not part of the ordinary commands.

If `.teamup` moves, managed OpenCode reacquire uses OpenCode's native session
move to place the pinned conversation in the current working directory. Teamup
waits and checks the exact conversation ID and directory before reattaching;
if either cannot be confirmed, the worker remains unavailable for inspection.

Disabling session manager stops Teamup-owned controllers and preserves native
conversations and room history. The active controller count may be unknown
or change before shutdown, so the CLI asks for confirmation; scripts must
pass `teamup disable teamup.session-manager --yes`.

The automatic managed setup has local tests, but its full native workflow has
not yet been verified with every harness installation. Teamup does not reject
a harness solely because its version differs from a tested profile; check the
[support matrix](harness-support.md) for tested behavior and current limits.

## Discord bridge (deferred)

The Discord bridge is unavailable with the current chat API: its implementation
has not been updated for the current member and message formats. Do not enable
it for current testing. No external Discord integration or live bot behavior
is claimed. The setup notes below describe the intended configuration if the
bridge is brought up to date; they are not a supported working path today.

The intended design connects one bot to one guild, one text channel, and one
owner account; it uses application commands and does not ingest ordinary
Discord messages. Restrict that channel's Discord ACLs to the intended users.

First create the bot in Discord and store its token in an existing canonical,
non-symlink regular file owned by your OS user with mode `0600`. Then:

```sh
teamup install --from . --plugin discord-bridge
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

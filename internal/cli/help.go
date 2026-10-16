package cli

import (
	"fmt"
	"io"
	"strings"
)

type helpCommand struct {
	usage       string
	description string
}

var chatHelp = map[string]helpCommand{
	"members":        {"teamup chat members [--json]", "List members in a table with names, kind, membership/Pause, presence, last observed activity and runtime. Use --json for full IDs, observation times, sources and reasons."},
	"channels":       {"teamup chat channels [--json]", "List channels in a table with names, state and global status. Use --json for full IDs and channel documents."},
	"delete-channel": {"teamup chat delete-channel CHANNEL [--yes] [--json]", "Permanently remove a non-global channel and its Teamup-local history. Without --yes, confirm by typing yes. Already delivered external messages cannot be recalled."},
	"snapshot":       {"teamup chat snapshot [--json]", "Read a consistent room snapshot."},
	"history":        {"teamup chat history [filters] [--json]", "Search durable room messages. Filters include --after, --at-or-before, --limit, --channel, --sender, --recipient, --reply-to, --priority urgent|normal|low, --created-at-or-after, and --created-before."},
	"inbox":          {"teamup chat inbox [--after N] [--channel ID] [--limit N] [--json] | teamup chat inbox --summary [--json]", "Read the current human member's unread messages and private notices, oldest first. Reading never acknowledges. When more remain, continue with the printed --after value. --summary shows only the unread counts and senders."},
	"show":           {"teamup chat show msg_ID|ntc_ID [--json]", "Show one message with each recipient's read state (unread, acknowledged or closed), or one of the current human member's private notices."},
	"acknowledge":    {"teamup chat acknowledge ID [ID...] [--json]", "Mark the current human member's unread messages or notices (1 to 100 msg_ or ntc_ IDs) as read, and print each item's outcome: acknowledged, closed or not found. A repeat keeps the first acknowledgment time."},
	"send": {"teamup chat send [--channel ID] [--to ID ...] [--text TEXT | --text-file PATH] [message options] [--json]", `Create one message with explicit recipients. In a terminal, missing channel, recipients, priority and text are guided with selectable choices. Otherwise provide channel, recipients and text explicitly. Use --text-file - to read text from stdin.

Message options:
  --format text/markdown|text/plain   (default text/markdown)
  --priority urgent|normal|low
  --reply-to MESSAGE
  --idempotency-key KEY

Send returns once the message is stored: it lands unread in each recipient's mailbox. Urgent and human-authored normal messages request an immediate wake; low messages stay quiet until covered or due. It never waits for reading, task completion or a reply. If the response is lost, retry the identical command with the printed --idempotency-key.`},
	"dismiss":           {"teamup chat dismiss MEMBER --yes [--expected-revision N] [--idempotency-key KEY] [--json]", "Finally dismiss an agent member: its sessions end, its unread mail is closed, and its managed worker is queued for cleanup. The native conversation is retained. A dismissed member never returns; a rejoin, when the room allows it, is a new member. The full command to retry is printed before the request is sent."},
	"status":            {"teamup chat status [available|busy|away] [--json]", "Show your status, or set it. Agents see it beside your name; it only informs and is separate from being online."},
	"attachments":       {"teamup chat attachments [--order size|newest] [--channel CHANNEL] [--limit N] [--cursor CURSOR] [--json]", "List the files attached to messages, largest first (or newest first), with their total size; --channel lists one channel's. One page per call; the output ends with the --cursor for the next. Operator only."},
	"remove-attachment": {"teamup chat remove-attachment ATTACHMENT [ATTACHMENT...] --yes [--json]", "Delete attached files for good. Each message keeps a note that its file was removed. Copies already opened or downloaded are not recalled. Operator only."},
	"mentions-backfill": {"teamup chat mentions-backfill --mapping FILE (--dry-run [--through-sequence N] | --apply --through-sequence N --digest D [--idempotency-key K]) [--json]", "Link old plain @Name text to members, by a JSON file of rules. --dry-run lists every candidate, every @Name no rule matched and every ambiguous one, then the totals, the through sequence and the digest to quote for approval; it changes nothing. --apply writes exactly the approved candidates, refusing if the digest no longer matches. The full command to retry is printed before an apply is sent. Operator only."},
	"settings":          {"teamup chat settings [--allow-dismissed-rejoin on|off] [--json]", "Show the room settings, or change whether a dismissed conversation may join again. A rejoin always creates a new member that inherits nothing; turning it off never affects members already admitted. Operator only."},
	"watch":             {"teamup chat watch [--after N] [--json]", "Follow the room's resumable live event stream until interrupted."},
}

var serverHelp = map[string]helpCommand{
	"status":               {"teamup server status [--json]", "Inspect project server state without starting it."},
	"ensure":               {"teamup server ensure [--json]", "Reuse or demand-start the project server according to its on-demand setting, and record one use."},
	"up":                   {"teamup server up [-d]", "Start the server with a runtime-only manual hold. Use -d to detach."},
	"down":                 {"teamup server down [--force]", "Stop the current server without changing its persisted on-demand setting."},
	"on-demand":            {"teamup server on-demand on|off", "Change whether trusted local clients may start a stopped project server."},
	"idle-timeout":         {"teamup server idle-timeout [<duration>]", "Show or set how long an unused server stays up. Applies when the server next starts."},
	"probe-interval":       {"teamup server probe-interval [<duration>]", "Show or set how often a dormant connector looks for the server."},
	"agents-after-restart": {"teamup server agents-after-restart [off|last_state|on]", "Show or set whether managed agents come back after the server stops and starts: off (none), last_state (those that were running at the stop; the default) or on (all, including ones you stopped). Paused and handed-back agents never come back by this setting. Takes effect at the next server stop."},
}

var pluginHelp = map[string]helpCommand{
	"remove":    {"teamup plugin remove <plugin-id> [--json]", "Remove an installed plugin from this project without deleting its bundle files."},
	"list":      {"teamup plugin list [--json]", "List this project's installed plugins."},
	"enable":    {"teamup plugin enable <plugin-id> [--json]", "Approve an installed plugin and start its service immediately on the running server. First-party missing setup is guided in a terminal."},
	"configure": {"teamup configure <plugin-id> [--json]", "Edit guided first-party settings or show a third-party plugin's project-local settings directory."},
	"disable":   {"teamup plugin disable <plugin-id> [--yes] [--json]", "Revoke a plugin immediately and stop its owned service. Session-manager disable requires confirmation."},
	"status":    {"teamup plugin status [plugin-id] [--json]", "Inspect project plugin state."},
	"stop":      {"teamup plugin stop <plugin-id> [--json]", "Stop a running project service."},
	"restart":   {"teamup plugin restart <plugin-id> [--json]", "Restart a running project service."},
}

var serviceHelp = map[string]helpCommand{
	"operations": {"teamup service operations <service> [--json]", "List one enabled service's public operations and input contracts."},
	"invoke":     {"teamup service invoke <service> <operation-id> [--input JSON] [--idempotency-key KEY] [--correlation-id ID] [--yes] [--json]", "Invoke one public service operation. --input must be one bounded JSON object."},
}

var workerHelp = map[string]helpCommand{
	"list":      {"teamup worker list [--json]", "List current managed worker bindings and their state."},
	"show":      {"teamup worker show [BINDING] [--json]", "Inspect one current binding. A terminal can select from a numbered list."},
	"pause":     {"teamup worker pause [BINDING] [--yes] [--json]", "Pause one existing binding using its current manager revision. A terminal can select a binding."},
	"resume":    {"teamup worker resume [BINDING] [--yes] [--json]", "Reacquire the pinned native conversation of a paused or released binding. This does not replay its interrupted turn."},
	"stop-task": {"teamup worker stop-task [BINDING] [--yes] [--json]", "Stop the current task of a Codex worker while Pause is pausing. This is a separate action and does not dismiss the worker."},
	"options":   {"teamup worker options [--harness ID] [--json]", "Ask the active session manager for observed harness, model, and effort choices without creating a conversation."},
	"spawn":     {"teamup worker spawn [--harness ID] [--model ID] [--effort ID] [--profile ID] [--yes] [--json]", "Create a pinned managed worker. Without --harness, a terminal presents selectable known choices."},
	"enroll":    {"teamup worker enroll [--harness ID] [--native-id ID] [--model ID] [--effort ID] [--profile ID] [--yes] [--json]", "Adopt one exact existing native conversation. Missing choices are prompted in a terminal."},
}

func runHelp(args []string, stdout, stderr io.Writer) int {
	page, ok := resolveHelp(args)
	if !ok {
		return usageError(stderr, "unknown help topic %q; run 'teamup help' for available commands", strings.Join(args, " "))
	}
	_, _ = io.WriteString(stdout, page)
	if !strings.HasSuffix(page, "\n") {
		_, _ = io.WriteString(stdout, "\n")
	}
	return ExitOK
}

func writeUsage(writer io.Writer) {
	page, _ := resolveHelp(nil)
	_, _ = io.WriteString(writer, page)
}

func resolveHelp(args []string) (string, bool) {
	if len(args) == 0 {
		return `Teamup coordinates local coding-agent conversations through one project room.

Usage:
  teamup <command> [arguments]
  teamup help [command [subcommand]]

Commands:
  init         Initialize the current Teamup project.
  destroy      Preview and remove this project's Teamup-owned state.
  server       Inspect and control the project chat server.
  chat         Read the room and communicate with members.
  connector    Install or remove coding-harness integrations.
  plugin       Inspect and control optional components.
  configure    Edit first-party plugin settings or show third-party setup guidance.
  webui        Start the selected Web UI client.
  service      Inspect or invoke plugin service operations.
  worker       List, inspect, and control managed workers.
  diagnostics  Inspect local build, project, and connector state.
  version      Print version information.
  licenses     Print bundled third-party notices.
  help         Show this index or detailed command help.

Run 'teamup help <command>' for commands, options, and behavior.
Use the standalone teamup manager to run 'teamup init' and then
'teamup install SOURCE' before server, chat, connector, plugin, Web UI, or
service commands. It dispatches these commands to the selected project core.
`, true
	}

	switch args[0] {
	case "help":
		if len(args) != 1 {
			return "", false
		}
		return "Usage:\n  teamup help [command [subcommand]]\n\nShow the command index or contextual help without changing project state.\n", true
	case "init":
		if len(args) != 1 {
			return "", false
		}
		return `Usage:
  teamup init [path]

Create or reuse the project binding under path/.teamup. This does not install
the executable or start the room server. Use the standalone manager's
'teamup install SOURCE' before server, chat, connector, plugin, Web UI, or
service commands. Git worktrees use their own worktree root.
`, true
	case "destroy":
		return simpleHelp(args, "teamup destroy [--dry-run|--yes]", `Preview owned targets, then stop the project server and remove connector
stubs and .teamup. Any room history is deleted; native harness conversations
are preserved. Files and directories under .teamup with names Teamup does
not use are kept, with a warning, together with .teamup itself; unknown
entries inside installed plugin bundles or configuration still stop destroy. Without --yes, type yes to confirm. A dry run
changes nothing. An init-only project can be destroyed before executable
installation.`)
	case "server":
		return resolveCommandGroupHelp("server", "Control the current project's server lifecycle. 'up' and 'down' never change the persisted on-demand preference.", serverHelp, args[1:])
	case "chat":
		return resolveCommandGroupHelp("chat", "Read and write the durable project room. Channels organize messages; recipients determine whose mailbox receives each message.", chatHelp, args[1:])
	case "connector":
		return resolveConnectorHelp(args[1:])
	case "plugin":
		return resolveCommandGroupHelp("plugin", "Inspect and operate plugins for this project. Use 'teamup install SOURCE' to install a bundle.", pluginHelp, args[1:])
	case "configure":
		return simpleHelp(args, "teamup configure <plugin-id> [--json]", "Run guided setup for a supported first-party plugin. Settings are project-local; an active service is not restarted automatically.")
	case "service":
		if len(args) == 1 {
			return `Usage:
  teamup service operations <service> [--json]
  teamup service invoke <service> <operation-id> [--input JSON] [--idempotency-key KEY] [--correlation-id ID] [--yes] [--json]

List the public operations of an enabled service or invoke one. Potentially
effectful operations require confirmation unless --yes is supplied.
`, true
		}
		return resolveCommandGroupHelp("service", "Inspect or invoke public plugin service operations.", serviceHelp, args[1:])
	case "worker":
		return resolveCommandGroupHelp("worker", "The session manager owns managed worker bindings and native conversation identity. Pause, resume, and stop-task use a fresh binding revision and require confirmation.", workerHelp, args[1:])
	case "webui":
		return simpleHelp(args, "teamup webui [--listen HOST:PORT] [--public-url URL]", "Start the project's Teamup Web UI server in the foreground. The first default run chooses an available IPv4 loopback port and saves it; subsequent default runs reuse it. --listen overrides the address for this run only; --public-url names the HTTPS or HTTP address and path prefix a reverse proxy serves it at. A new browser pairs with the code the server prints; paired browsers return without one.")
	case "diagnostics":
		return simpleHelp(args, "teamup diagnostics [--json]", "Report bounded, redacted, read-only build, project, connector, and plugin diagnostics.")
	case "version":
		return simpleHelp(args, "teamup version [--json]", "Print Teamup build version information.")
	case "licenses":
		return simpleHelp(args, "teamup licenses", "Print the complete third-party notices embedded in this executable.")
	default:
		return "", false
	}
}

func simpleHelp(args []string, usage, description string) (string, bool) {
	if len(args) != 1 {
		return "", false
	}
	return fmt.Sprintf("Usage:\n  %s\n\n%s\n", usage, description), true
}

func resolveCommandGroupHelp(name, description string, commands map[string]helpCommand, args []string) (string, bool) {
	if len(args) == 0 {
		var builder strings.Builder
		fmt.Fprintf(&builder, "Usage:\n  teamup %s <command> [options]\n\n%s\n\nCommands:\n", name, description)
		order := commandOrder(name)
		for _, command := range order {
			entry := commands[command]
			fmt.Fprintf(&builder, "  %-13s %s\n", command, firstSentence(entry.description))
		}
		fmt.Fprintf(&builder, "\nRun 'teamup help %s <command>' for detailed usage.\n", name)
		return builder.String(), true
	}
	if len(args) != 1 {
		return "", false
	}
	entry, ok := commands[args[0]]
	if !ok {
		return "", false
	}
	return fmt.Sprintf("Usage:\n  %s\n\n%s\n", entry.usage, entry.description), true
}

func commandOrder(group string) []string {
	switch group {
	case "server":
		return []string{"status", "ensure", "up", "down", "on-demand", "idle-timeout", "probe-interval", "agents-after-restart"}
	case "chat":
		return []string{"members", "channels", "delete-channel", "snapshot", "history", "inbox", "show", "acknowledge", "send", "dismiss", "settings", "status", "attachments", "remove-attachment", "mentions-backfill", "watch"}
	case "plugin":
		return []string{"remove", "list", "enable", "configure", "disable", "status", "stop", "restart"}
	case "service":
		return []string{"operations", "invoke"}
	case "worker":
		return []string{"list", "show", "options", "spawn", "enroll", "pause", "resume", "stop-task"}
	default:
		return nil
	}
}

func firstSentence(value string) string {
	if index := strings.IndexByte(value, '\n'); index >= 0 {
		return value[:index]
	}
	return value
}

func resolveConnectorHelp(args []string) (string, bool) {
	if len(args) == 0 {
		return `Usage:
  teamup connector <harness> install [--dry-run]
  teamup connector <harness> uninstall [--dry-run]

Install or remove a project-level coding-harness integration. Installation may
ask harness-specific questions when stdin is an interactive terminal. A
non-interactive install preserves existing choices and uses safe defaults for a
new installation.

Harnesses:
  amp       Amp root-thread integration
  claude    Claude Code conversation integration
  codex     Codex root-thread integration
  copilot   GitHub Copilot CLI foreground-session integration
  opencode  OpenCode root-session integration

Run 'teamup help connector <harness>' for behavior and support boundaries.
`, true
	}
	if len(args) > 2 || len(args) == 2 && args[1] != "install" && args[1] != "uninstall" {
		return "", false
	}
	name := args[0]
	description := map[string]string{
		"amp":      "Installs Amp's project plugin for its stable root-thread connector.",
		"claude":   "Installs Claude's project MCP entry and identity-check hooks. During interactive installation, Teamup asks whether to keep, enable, or disable the optional idle-only tmux compatibility delivery method.",
		"codex":    "Installs Codex project MCP and SessionStart-hook configuration for stable root-thread attachment.",
		"copilot":  "Installs the Teamup project extension for GitHub Copilot CLI foreground sessions.",
		"opencode": "Installs OpenCode's dependency-free project plugin for persistent root-session attachment.",
	}[name]
	if description == "" {
		return "", false
	}
	installUsage := fmt.Sprintf("teamup connector %s install [--dry-run]", name)
	additionalOptions := ""
	if name == "claude" {
		installUsage += " [--compatibility-submit on|off]"
		additionalOptions = "\n\n--compatibility-submit on|off sets the idle-only tmux method explicitly,\nincluding in non-interactive installs. It is not valid for uninstall.\n"
	}
	return fmt.Sprintf(`Usage:
  %s
  teamup connector %s uninstall [--dry-run]

%s

--dry-run previews project-file changes without writing them. Connector
runtime entrypoints are installed plumbing and are not
ordinary user commands.%s
`, installUsage, name, description, additionalOptions), true
}

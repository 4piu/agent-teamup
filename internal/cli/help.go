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
	"members":        {"teamup chat members [--json]", "List room members, current presence, and agent availability."},
	"channels":       {"teamup chat channels [--json]", "List channels and their current instructions."},
	"delete-channel": {"teamup chat delete-channel CHANNEL [--yes] [--json]", "Permanently remove a non-global channel and its Teamup-local history. Without --yes, confirm by typing yes. Already delivered external messages cannot be recalled."},
	"snapshot":       {"teamup chat snapshot [--json]", "Read a consistent room snapshot."},
	"history":        {"teamup chat history [filters] [--json]", "Search durable room messages. Filters include --after, --at-or-before, --limit, --channel, --sender, --recipient, --reply-to, --priority normal|priority, --created-at-or-after, and --created-before."},
	"inbox":          {"teamup chat inbox [--after N] [--at-or-before N] [--limit N] [--json]", "Read messages addressed to the current human member."},
	"show":           {"teamup chat show MESSAGE [--json]", "Show one message and its durable metadata."},
	"acknowledge":    {"teamup chat acknowledge MESSAGE [--json]", "Advance the current human member's acknowledgement through a message."},
	"send": {"teamup chat send [--channel ID] [--to ID ...] [--text TEXT | --text-file PATH] [message options] [--json]", `Create one message with explicit recipients. In a terminal, missing channel, recipients, priority and text are guided with selectable choices. Otherwise provide channel, recipients and text explicitly. Use --text-file - to read text from stdin.

Message options:
  --format text/plain|text/markdown
  --priority normal|priority
  --reply-to MESSAGE
  --idempotency-key KEY

Normal queues; priority tries steering first and otherwise best-effort interruption or queueing. Offline and paused recipients retain queued messages. Send waits for bounded delivery results, not task completion or a reply.`},
	"deliveries":  {"teamup chat deliveries [--message ID] [--recipient ID] [--state STATE] [--after-creation N] [--limit N] [--json]", "List native-delivery records, optionally filtered by message, recipient, or state."},
	"delivery":    {"teamup chat delivery DELIVERY [--json]", "Show one native-delivery record."},
	"redeliver":   {"teamup chat redeliver MESSAGE --recipient ID --predecessor DELIVERY [--priority normal|priority] [--idempotency-key KEY] [--json]", "Create the single allowed successor to a definitely failed delivery. Content and recipient remain unchanged. Native routing is automatic."},
	"dismiss":     {"teamup chat dismiss MEMBER --yes [--delete-native-session] [--expected-revision N] [--idempotency-key KEY] [--json]", "Finally dismiss an agent member: its sessions end, its deliveries are resolved, and its managed worker is queued for cleanup. A dismissed member never returns; a rejoin, when the room allows it, is a new member. The full command to retry is printed before the request is sent."},
	"settings":    {"teamup chat settings [--allow-dismissed-rejoin on|off] [--json]", "Show the room settings, or change whether a dismissed conversation may join again. A rejoin always creates a new member that inherits nothing; turning it off never affects members already admitted. Operator only."},
	"clear-queue": {"teamup chat clear-queue [--recipient ID] [--yes] [--idempotency-key KEY] [--json]", "Discard Teamup-held pending input for one agent, preserving history. Executing and native-accepted input are excluded. In a terminal choose a missing recipient and confirm; non-interactive use requires --recipient and --yes."},
	"watch":       {"teamup chat watch [--after N] [--json]", "Follow the room's resumable live event stream until interrupted."},
}

var serverHelp = map[string]helpCommand{
	"status":         {"teamup server status [--json]", "Inspect project server state without starting it."},
	"ensure":         {"teamup server ensure [--json]", "Reuse or demand-start the project server according to its on-demand setting, and record one use."},
	"up":             {"teamup server up [-d]", "Start the server with a runtime-only manual hold. Use -d to detach."},
	"down":           {"teamup server down [--force]", "Stop the current server without changing its persisted on-demand setting."},
	"on-demand":      {"teamup server on-demand on|off", "Change whether trusted local clients may start a stopped project server."},
	"idle-timeout":   {"teamup server idle-timeout [<duration>]", "Show or set how long an unused server stays up. Applies when the server next starts."},
	"probe-interval": {"teamup server probe-interval [<duration>]", "Show or set how often a dormant connector looks for the server."},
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
are preserved. Without --yes, type yes to confirm. A dry run
changes nothing. An init-only project can be destroyed before executable
installation.`)
	case "server":
		return resolveCommandGroupHelp("server", "Control the current project's server lifecycle. 'up' and 'down' never change the persisted on-demand preference.", serverHelp, args[1:])
	case "chat":
		return resolveCommandGroupHelp("chat", "Read and write the durable project room. Channels organize messages; recipients determine intended delivery.", chatHelp, args[1:])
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
		return simpleHelp(args, "teamup webui", "Start the selected Teamup Web UI as a foreground client.")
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
		return []string{"status", "ensure", "up", "down", "on-demand", "idle-timeout", "probe-interval"}
	case "chat":
		return []string{"members", "channels", "delete-channel", "snapshot", "history", "inbox", "show", "acknowledge", "send", "deliveries", "delivery", "redeliver", "clear-queue", "dismiss", "settings", "watch"}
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

package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/4piu/agent-teamup/internal/cli/commandset"
	"github.com/4piu/agent-teamup/internal/projectbackup"
)

type helpCommand struct {
	usage       string
	description string
}

var chatHelp = map[string]helpCommand{
	"members":        {"teamup members [--json]", "List members in a table with names, kind, membership/Pause, presence, last observed activity and runtime. Use --json for full IDs, observation times, sources and reasons."},
	"channels":       {"teamup channels [--json]", "List channels in a table with names, state and global status. Use --json for full IDs and channel documents."},
	"delete-channel": {"teamup delete-channel CHANNEL [--yes] [--json]", "Permanently remove a non-global channel and its Teamup-local history. Without --yes, confirm by typing yes. Already delivered external messages cannot be recalled."},
	"snapshot":       {"teamup snapshot [--json]", "Read a consistent room snapshot."},
	"history":        {"teamup history [filters] [--json]", "Search durable room messages. Filters include --after, --at-or-before, --limit, --channel, --sender, --recipient, --reply-to, --priority urgent|normal|low, --created-at-or-after, and --created-before."},
	"inbox":          {"teamup inbox [--after N] [--channel ID] [--limit N] [--json]", "Read the current human member's unseen messages, oldest first. Reading never marks them seen. When more remain, continue with the printed --after value."},
	"show":           {"teamup show msg_ID [--json]", "Show one message with each recipient's read state."},
	"seen":           {"teamup seen ID [ID...] [--json]", "Mark the current human member's messages (1 to 100 msg_ IDs) as seen, and print each one's outcome: seen or not found. A repeat keeps the first time."},
	"send": {"teamup send [--channel ID] [--to ID ...] [--text TEXT | --text-file PATH] [message options] [--json]", `Create one message with explicit recipients. In a terminal, missing channel, recipients, priority and text are guided with selectable choices. Otherwise provide channel, recipients and text explicitly. Use --text-file - to read text from stdin.

Message options:
  --format text/markdown|text/plain   (default text/markdown)
  --priority urgent|normal|low
  --reply-to MESSAGE
  --idempotency-key KEY

Send returns once the message is stored: it arrives unread for each recipient. Messages arrive with the recipient's next batch. It never waits for reading, task completion or a reply. If the response is lost, retry the identical command with the printed --idempotency-key.`},
	"dismiss":           {"teamup dismiss MEMBER --yes [--expected-revision N] [--idempotency-key KEY] [--json]", "Finally dismiss an agent member: its sessions end, its unread messages are closed, and its managed agent is removed while the native conversation is retained. A dismissed member never returns; a rejoin, when the room allows it, is a new member. The full command to retry is printed before the request is sent."},
	"presence":          {"teamup presence [available|busy|away] [--json]", "Show your status, or set it. Agents see it beside your name; it only informs and is separate from being online."},
	"attachments":       {"teamup attachments [--order size|newest] [--channel CHANNEL] [--limit N] [--cursor CURSOR] [--json]", "List the files attached to messages, largest first (or newest first), with their total size; --channel lists one channel's. One page per call; the output ends with the --cursor for the next. Operator only."},
	"remove-attachment": {"teamup remove-attachment ATTACHMENT [ATTACHMENT...] --yes [--json]", "Delete attached files for good. Each message keeps a note that its file was removed. Copies already opened or downloaded are not recalled. Operator only."},
	"watch":             {"teamup watch [--after N] [--json]", "Follow the room's resumable live event stream until interrupted."},
}

var serverHelp = map[string]helpCommand{
	"status": {"teamup status [--json]", "Inspect project server state without starting it."},
	"ensure": {"teamup server ensure [--json]", "Reuse or demand-start the project server according to its on-demand setting, and record one use."},
	"start":  {"teamup start [--foreground]", "Start the room in the background with a runtime-only manual hold. Use --foreground to keep it in this terminal."},
	"stop":   {"teamup stop [--force]", "Stop the current server without changing its on-demand setting."},
}

var configHelp = map[string]helpCommand{
	"show":   {"teamup config show [--json]", "Show saved, running and default settings."},
	"set":    {"teamup config set <key> <value>", "Save a room setting and apply it if the room is running and the key supports live changes."},
	"reload": {"teamup config reload", "Apply valid changes from the configuration folder."},
	"path":   {"teamup config path", "Show the path to the configuration folder."},
}

var pluginHelp = map[string]helpCommand{
	"remove":    {"teamup plugin remove <plugin-id> [--json]", "Remove an installed plugin from this project without deleting its bundle files."},
	"list":      {"teamup plugin list [--json]", "List this project's installed plugins."},
	"enable":    {"teamup plugin enable <plugin-id> [--json]", "Approve an installed plugin and start its service immediately on the running server. First-party missing setup is guided in a terminal."},
	"configure": {"teamup plugin configure <plugin-id> [--json]", "Edit guided first-party settings or show a third-party plugin's project-local settings directory."},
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
	"list":      {"teamup agent list [--json]", "List agents with their badge, agent manager and model."},
	"hosts":     {"teamup agent hosts [--json]", "List connected agent managers and the apps and models they offer."},
	"create":    {"teamup agent create [--host ID] --template ID --folder PATH --model MODEL [--effort LEVEL] [--autocompact auto|TOKENS] --name NAME [--description TEXT] [--json]", "Create a managed agent. Returns the admitted command without waiting for the agent manager."},
	"add":       {"teamup agent add [--host ID] --template ID --adapter ID --conversation ID [--autocompact auto|TOKENS] --name NAME [--description TEXT] [--json]", "Add an existing conversation as a managed agent."},
	"start":     {"teamup agent start MEMBER [--json]", "Start an agent."},
	"stop":      {"teamup agent stop MEMBER [--json]", "Stop an agent."},
	"pause":     {"teamup agent pause MEMBER [--json]", "Pause room delivery."},
	"resume":    {"teamup agent resume MEMBER [--json]", "Resume room delivery."},
	"clear":     {"teamup agent clear MEMBER [--json]", "Clear an agent's conversation."},
	"compact":   {"teamup agent compact MEMBER [--json]", "Compact an agent's conversation."},
	"stop-task": {"teamup agent stop-task MEMBER [--json]", "Stop the agent's current task."},
	"model":     {"teamup agent model MEMBER --model MODEL [--effort LEVEL] [--json]", "Change an agent's model and effort."},
	"remove":    {"teamup agent remove MEMBER [--conversation keep|archive|delete] --yes [--json]", "Remove an agent. Defaults to keeping its conversation."},
	"history":   {"teamup agent history MEMBER [--limit 1-100] [--before COMMAND] [--json]", "Read an agent's commands, newest first."},
}

func runHelp(args []string, stdout, stderr io.Writer) int {
	all := len(args) == 1 && args[0] == "--all"
	if len(args) == 0 || all {
		_, _ = io.WriteString(stdout, commandset.Index(all, commandset.Color(stdout)))
		return ExitOK
	}
	if !WriteCommandHelp(stdout, args) {
		return usageError(stderr, "unknown help topic %q; run 'teamup help' for available commands", strings.Join(args, " "))
	}
	return ExitOK
}

// WriteCommandHelp renders a contextual help topic without opening a project.
func WriteCommandHelp(stdout io.Writer, args []string) bool {
	page, ok := resolveHelp(args)
	if !ok {
		return false
	}
	_, _ = io.WriteString(stdout, commandset.WrapHelp(page))
	if !strings.HasSuffix(page, "\n") {
		_, _ = io.WriteString(stdout, "\n")
	}
	return true
}

func writeUsage(writer io.Writer) {
	_, _ = io.WriteString(writer, commandset.Index(false, commandset.Color(writer)))
}

func resolveHelp(args []string) (string, bool) {
	if len(args) == 0 {
		return commandset.Index(false, false), true
	}
	if entry, ok := chatHelp[args[0]]; ok {
		return simpleHelp(args, entry.usage, entry.description)
	}

	switch args[0] {
	case "help":
		if len(args) != 1 {
			return "", false
		}
		return "Usage:\n  teamup help [--all | command [subcommand]]\n\nShow the command index or contextual help without changing project state.\n", true
	case "init":
		if len(args) != 1 {
			return "", false
		}
		return `Usage:
  teamup init [path]

Create or reuse the project setup under path/.teamup. This does not install
the executable or start the room server. Use the standalone manager's
'teamup install SOURCE' before the other commands. Git worktrees use their own
worktree root.
`, true
	case "backup":
		return simpleHelp(args, "teamup backup [--to <dir>]", "Create a manifested online snapshot. The default private folder is under ~/"+projectbackup.DefaultFolder()+"/<project-id>/.")
	case "delete":
		return simpleHelp(args, "teamup delete [--dry-run|--yes]", `Preview owned targets, then stop the project server and remove app
connections and .teamup. Any room history is deleted; native harness conversations
are preserved. Files and directories under .teamup with names Teamup does
not use are kept, with a warning, together with .teamup itself; unknown
entries inside installed plugin bundles or configuration still stop deletion. Without --yes, type yes to confirm. A dry run
changes nothing. An init-only project can be destroyed before executable
installation.`)
	case "start", "stop", "status":
		entry := serverHelp[args[0]]
		return simpleHelp(args, entry.usage, entry.description)
	case "server":
		if len(args) != 2 || args[1] != "ensure" {
			return "", false
		}
		entry := serverHelp[args[1]]
		return simpleHelp(args[1:], entry.usage, entry.description)
	case "connector":
		return resolveConnectorHelp(args[1:])
	case "plugin":
		return resolveCommandGroupHelp("plugin", "Inspect and operate plugins for this project. Use 'teamup install SOURCE' to install a bundle.", pluginHelp, args[1:])
	case "config":
		if len(args) > 1 {
			entry, ok := configHelp[args[1]]
			if !ok {
				return "", false
			}
			return simpleHelp(args[1:], entry.usage, entry.description)
		}
		return simpleHelp(args, "teamup config show [--json] | set <key> <value> | reload | path", "Show every setting with its saved, running and default value; set a key; re-read the configuration folder after a hand edit; or print the folder's path. The folder is .teamup/config/. A reload applies every valid change at once or nothing. Start-only keys show '(applies at next start)'. With the room stopped, 'set' writes the file and 'reload' only says the room isn't running.")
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
	case "agent":
		return resolveCommandGroupHelp("agent", "Managed agents use the room routes. Commands return at admission; history shows later outcomes.", workerHelp, args[1:])
	case "open":
		return simpleHelp(args, "teamup open [--listen HOST:PORT] [--public-url URL]", "Start the project's Teamup Web UI server in the foreground. The first default run chooses an available IPv4 loopback port and saves it; subsequent default runs reuse it. --listen overrides the address for this run only; --public-url names the HTTPS or HTTP address and path prefix a reverse proxy serves it at. A new browser pairs with the code the server prints; paired browsers return without one.")
	case "check":
		if len(args) == 2 && args[1] == "profile" {
			return simpleHelp(args[1:], profileUsage, "Save a runtime profile from the running local room server. Kinds: cpu, heap, allocs, goroutine, mutex, block.")
		}
		return simpleHelp(args, "teamup check [--json]", "Report bounded, redacted, read-only build, project, app connection and plugin diagnostics.")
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
	case "plugin":
		return []string{"remove", "list", "enable", "configure", "disable", "status", "stop", "restart"}
	case "service":
		return []string{"operations", "invoke"}
	case "agent":
		return []string{"list", "hosts", "create", "add", "start", "stop", "pause", "resume", "clear", "compact", "stop-task", "model", "remove", "history"}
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
  claude    Claude Code conversation integration
  codex     Codex root-thread integration
  copilot   GitHub Copilot CLI foreground-session integration
  opencode  OpenCode root-session integration
  antigravity  Antigravity CLI conversation integration

Run 'teamup help connector <harness>' for behavior and support boundaries.
`, true
	}
	if len(args) > 2 || len(args) == 2 && args[1] != "install" && args[1] != "uninstall" {
		return "", false
	}
	name := args[0]
	description := map[string]string{
		"claude":      "Installs Claude's project Teamup tools entry and identity-check hooks.",
		"codex":       "Installs Codex project Teamup tools entry and SessionStart-hook configuration for stable root-thread attachment.",
		"copilot":     "Installs the Teamup project extension for GitHub Copilot CLI foreground sessions.",
		"opencode":    "Installs OpenCode's dependency-free project plugin for persistent root-session attachment.",
		"antigravity": "Installs Antigravity's project Teamup tools entry and hooks, and the user's permission rule for Teamup's tools.",
	}[name]
	if description == "" {
		return "", false
	}
	installUsage := fmt.Sprintf("teamup connector %s install [--dry-run]", name)
	return fmt.Sprintf(`Usage:
  %s
  teamup connector %s uninstall [--dry-run]

%s

--dry-run previews project-file changes without writing them. App connection
entrypoints are installed plumbing and are not ordinary user commands.
`, installUsage, name, description), true
}

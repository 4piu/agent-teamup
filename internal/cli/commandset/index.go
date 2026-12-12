// Package commandset holds the public command index shared by both executables.
package commandset

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mattn/go-isatty"
)

type entry struct {
	name        string
	description string
	allOnly     bool
}

var groups = []struct {
	title   string
	entries []entry
}{
	{"Start and stop", []entry{
		{"setup", "Set up Teamup in this folder and start the room", false},
		{"start", "Start the room", false},
		{"stop", "Stop the room", false},
		{"status", "Is the room running, and where to open it", false},
		{"open", "Open the room in your browser", false},
		{"web start", "Run the web page server in the background", false},
		{"web stop", "Stop the web page server", false},
		{"web status", "The web page server's address and pairing code", false},
	}},
	{"Agents", []entry{
		{"agent", "Work with agents in the room", true},
		{"agent list", "The agents and what each is doing now", false},
		{"agent create", "Create a new agent", false},
		{"agent add", "Add an existing conversation as an agent", false},
		{"agent model", "Change an agent's model", false},
		{"agent remove", "Remove an agent", false},
		{"agent hosts", "Show connected agent managers and their apps", true},
		{"agent start", "Start an agent", true},
		{"agent stop", "Stop an agent", true},
		{"agent pause", "Pause delivery to an agent", true},
		{"agent resume", "Resume delivery to an agent", true},
		{"agent clear", "Clear an agent's conversation", true},
		{"agent compact", "Compact an agent's conversation", true},
		{"agent stop-task", "Stop an agent's current task", true},
		{"agent history", "Read an agent's past commands", true},
	}},
	{"Messages", []entry{
		{"inbox", "Read your new messages", false},
		{"send", "Send a message", false},
		{"history", "Search past messages", false},
		{"channels", "List the channels", false},
	}},
	{"Maintenance", []entry{
		{"channel", "Show or set this computer’s release channel", false},
		{"update", "Update Teamup on this computer", false},
		{"plugin", "Enable or disable plugins, and change their settings", false},
		{"plugin list", "Show installed plugins", true},
		{"plugin enable", "Enable a plugin", true},
		{"plugin disable", "Disable a plugin", true},
		{"plugin configure", "Change plugin settings", true},
		{"plugin remove", "Remove a plugin from this project", true},
		{"plugin status", "Show a plugin's state", true},
		{"plugin stop", "Stop a plugin service", true},
		{"plugin restart", "Restart a plugin service", true},
		{"check", "Find problems and collect a report", false},
		{"delete", "Remove Teamup from this project", false},
	}},
	{"More messages", []entry{
		{"show", "Show a message and who has read it", true},
		{"seen", "Mark messages as read", true},
		{"members", "List the people and agents in the room", true},
		{"presence", "Show or set your status", true},
		{"watch", "Follow live events in the room", true},
		{"snapshot", "Read a snapshot of the room", true},
		{"attachments", "List files attached to messages", true},
		{"remove-attachment", "Remove an attached file", true},
		{"delete-channel", "Remove a channel", true},
		{"dismiss", "Dismiss a member from the room", true},
	}},
	{"Settings and data", []entry{
		{"config", "Show or change room settings", true},
		{"config show", "Show saved and running settings", true},
		{"config set", "Change a room setting", true},
		{"config reload", "Apply changes from the settings folder", true},
		{"config path", "Show the path to the settings folder", true},
		{"backup", "Save a backup of the room", true},
	}},
	{"Expert", []entry{
		{"check profile", "Save a runtime profile of the running room", true},
		{"init", "Set up the current folder", true},
		{"install", "Install a core or plugin into the project", true},
		{"self-update", "Replace the Teamup command from a checkout", true},
		{"connector", "Install or remove a coding tool's integration", true},
		{"service", "Inspect or invoke plugin operations", true},
		{"service operations", "List the operations of a service", true},
		{"service invoke", "Invoke a service operation", true},
		{"server ensure", "Reuse or start the room on demand", true},
		{"version", "Show Teamup's version", true},
		{"licenses", "Show third-party notices", true},
		{"help", "Show command help", true},
	}},
}

// Has reports whether a word or a compound name occurs in the command index.
func Has(name string) bool {
	for _, group := range groups {
		for _, command := range group.entries {
			if command.name == name {
				return true
			}
		}
	}
	return false
}

func Unknown(name string) string {
	return fmt.Sprintf("Unknown command %q. See %q.", name, "teamup help")
}

func Color(writer io.Writer) bool {
	file, ok := writer.(*os.File)
	_, noColor := os.LookupEnv("NO_COLOR")
	return ok && !noColor && isatty.IsTerminal(file.Fd())
}

func Index(all, color bool) string {
	var out strings.Builder
	style := func(text, code string) string {
		if color {
			return "\033[" + code + "m" + text + "\033[0m"
		}
		return text
	}
	width := 14
	if all {
		for _, group := range groups {
			for _, command := range group.entries {
				width = max(width, len(command.name)+1)
			}
		}
	}
	out.WriteString("Usage: teamup <command> [options]\n")
	for index, group := range groups {
		if !all && index >= 4 {
			break
		}
		fmt.Fprintln(&out, "\n"+style(group.title, "1"))
		for _, command := range group.entries {
			if all || !command.allOnly {
				padded := fmt.Sprintf("%-*s", width, command.name)
				fmt.Fprintln(&out, "  "+style(command.name, "36")+padded[len(command.name):]+" "+command.description)
			}
		}
		if !all && group.title == "Agents" {
			out.WriteString("                 more: teamup help agent\n")
		}
	}
	if !all {
		fmt.Fprintln(&out, "\n"+style("Every command, including expert ones: teamup help --all", "2"))
	}
	return out.String()
}

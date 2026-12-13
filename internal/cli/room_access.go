package cli

import (
	"io"
	"os"
	"slices"

	"github.com/4piu/agent-teamup/internal/plugins"
)

// RoomAccess describes how a command reaches the room before the launcher
// dispatches it to the selected core.
type RoomAccess int

const (
	NoRoomAccess RoomAccess = iota
	ReadRoom
	UseRoom
	ConfirmRoomUse
	StartRoom
	WaitForRoom
)

func OperatorRoomAccess(args []string, stdin io.Reader) RoomAccess {
	if len(args) == 0 {
		return NoRoomAccess
	}
	switch args[0] {
	case "start":
		if len(args) == 1 || len(args) == 2 && args[1] == "--foreground" {
			return StartRoom
		}
	case "server":
		if len(args) == 2 && args[1] == "ensure" || len(args) == 3 && args[1] == "ensure" && args[2] == "--json" {
			return StartRoom
		}
	case "open":
		if _, err := webuiArguments(args[1:]); err == nil {
			return UseRoom
		}
	case "backup":
		return ReadRoom
	case "config":
		if len(args) > 1 && args[1] != "path" {
			return ReadRoom
		}
	case "agent":
		command, err := parseWorkerCommand(args[1:])
		if err == nil {
			if command.json && os.Getenv(AgentMenuPassiveRead) == "1" {
				switch command.verb {
				case "list", "hosts", "history":
					return ReadRoom
				}
			}
			return UseRoom
		}
	case "service":
		options, err := parseService(args[1:])
		if err == nil {
			if options.command == "operations" {
				return ReadRoom
			}
			return UseRoom
		}
	case "plugin":
		return pluginRoomAccess(args[1:], stdin)
	case "inbox", "send", "history", "channels", "show", "seen", "members", "presence",
		"watch", "snapshot", "attachments", "remove-attachment", "delete-channel", "dismiss":
		options, err := parseChat(args)
		if err != nil || (!interactiveInput(stdin) || options.json) && requireChatInputs(options) != nil {
			return NoRoomAccess
		}
		if options.command == "watch" {
			return WaitForRoom
		}
		if readOnlyChat(options) {
			return ReadRoom
		}
		return UseRoom
	}
	return NoRoomAccess
}

func pluginRoomAccess(args []string, stdin io.Reader) RoomAccess {
	if len(args) == 0 {
		return NoRoomAccess
	}
	switch args[0] {
	case "status":
		if _, _, err := parsePluginOptional(args[1:], ""); err == nil {
			return ReadRoom
		}
	case "enable", "stop", "restart":
		id, _, err := parsePluginSingle(args[1:], "")
		if err == nil {
			if args[0] != "enable" {
				kind, _, err := registeredComponent(id)
				if err != nil || kind == plugins.ComponentClient {
					return NoRoomAccess
				}
			}
			return UseRoom
		}
	case "disable":
		id, _, err := parsePluginDisable(args[1:])
		if err != nil {
			return NoRoomAccess
		}
		if id != "teamup.session-manager" || slices.Contains(args[2:], "--yes") {
			return UseRoom
		}
		if interactiveInput(stdin) {
			return ConfirmRoomUse
		}
	}
	return NoRoomAccess
}

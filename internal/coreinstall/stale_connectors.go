package coreinstall

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
)

// staleConnector is a running external connector that started before the
// core was upgraded, so it still runs the old build in memory.
type staleConnector struct {
	PID     int
	Started time.Time
	Command string
}

func externalConnectorCommand(args []string, core string) bool {
	if len(args) < 3 || filepath.Clean(args[0]) != filepath.Clean(core) || args[1] != "connector" {
		return false
	}
	if len(args) >= 5 && args[3] == "hold" && (args[4] == "--session-id" || strings.HasPrefix(args[4], "--session-id=")) {
		return false
	}
	for _, arg := range args[2:] {
		if arg == "--managed" {
			return false
		}
	}
	return true
}

// reportStaleConnectors prints what the upgrade left running with the old
// build. Failing to look is reported, never fatal: the upgrade has happened.
func reportStaleConnectors(out io.Writer, procRoot, core string, upgraded time.Time) {
	stale, err := staleExternalConnectors(procRoot, core, upgraded)
	if err != nil {
		fmt.Fprintf(out, "could not list external connectors started before this upgrade: %v\n", err)
		return
	}
	if len(stale) == 0 {
		return
	}
	fmt.Fprintf(out, "%d external connector process(es) started before this upgrade still run the old build and need a reconnect:\n", len(stale))
	for _, connector := range stale {
		fmt.Fprintf(out, "  pid %d, started %s: %s\n", connector.PID, connector.Started.Format(time.RFC3339), connector.Command)
	}
	fmt.Fprintln(out, "Reconnect each harness session's Teamup MCP server (Claude Code: /mcp, then reconnect teamup; Codex: restart the session).")
}

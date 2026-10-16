package coreinstall

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// userHZ is the unit of /proc/<pid>/stat start times. It is 100 on every
// Linux platform the local installer supports.
const userHZ = 100

// staleConnector is a running external connector that started before the
// core was upgraded, so it still runs the old build in memory.
type staleConnector struct {
	PID     int
	Started time.Time
	Command string
}

// staleExternalConnectors lists processes of the project's core executable
// that run `connector ... ` as an external (BYOC) route and started before
// the upgrade. An external connector keeps running across an upgrade with
// its old code, and an old one cannot report its build, so process start
// time is the only evidence that reaches it.
//
// A managed route is skipped: it carries --binding-id or --driver-socket, or
// is `hold --session-id` (a managed hold child; BYOC Amp and Pi use
// `hold --thread-id`). The session manager restarts managed routes with the
// new build.
func staleExternalConnectors(procRoot, core string, upgraded time.Time) ([]staleConnector, error) {
	boot, err := bootTime(procRoot)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	var stale []staleConnector
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid < 1 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(procRoot, entry.Name(), "cmdline"))
		if err != nil {
			continue // exited, or not ours to read
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if !externalConnectorCommand(args, core) {
			continue
		}
		started, err := processStart(procRoot, pid, boot)
		if err != nil || !started.Before(upgraded) {
			continue
		}
		stale = append(stale, staleConnector{PID: pid, Started: started.UTC(), Command: strings.Join(args, " ")})
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].PID < stale[j].PID })
	return stale, nil
}

func externalConnectorCommand(args []string, core string) bool {
	if len(args) < 3 || filepath.Clean(args[0]) != filepath.Clean(core) || args[1] != "connector" {
		return false
	}
	if len(args) >= 5 && args[3] == "hold" && (args[4] == "--session-id" || strings.HasPrefix(args[4], "--session-id=")) {
		return false
	}
	for _, arg := range args[2:] {
		if arg == "--binding-id" || arg == "--driver-socket" || strings.HasPrefix(arg, "--binding-id=") || strings.HasPrefix(arg, "--driver-socket=") {
			return false
		}
	}
	return true
}

func bootTime(procRoot string) (time.Time, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return time.Time{}, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if value, found := strings.CutPrefix(line, "btime "); found {
			seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("boot time: %w", err)
			}
			return time.Unix(seconds, 0), nil
		}
	}
	return time.Time{}, fmt.Errorf("%s/stat has no boot time", procRoot)
}

// processStart is field 22 of /proc/<pid>/stat, counted after the command
// name, which may itself contain spaces and parentheses.
func processStart(procRoot string, pid int, boot time.Time) (time.Time, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return time.Time{}, err
	}
	end := bytes.LastIndexByte(raw, ')')
	if end < 0 {
		return time.Time{}, fmt.Errorf("malformed stat for process %d", pid)
	}
	fields := strings.Fields(string(raw[end+1:]))
	// fields[0] is state (field 3), so start time (field 22) is fields[19].
	if len(fields) < 20 {
		return time.Time{}, fmt.Errorf("short stat for process %d", pid)
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return boot.Add(time.Duration(ticks) * time.Second / userHZ), nil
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

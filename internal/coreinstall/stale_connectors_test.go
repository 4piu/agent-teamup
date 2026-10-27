package coreinstall

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fakeBoot = 1_000_000

// fakeProc writes one process the way /proc shows it: a NUL-separated
// cmdline and a stat line whose command name contains spaces and a paren.
func fakeProc(t *testing.T, root string, pid int, startedAfterBoot time.Duration, args ...string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	ticks := int64(startedAfterBoot / time.Second * userHZ)
	// pid (comm) state ppid ... ; start time is field 22.
	stat := fmt.Sprintf("%d (teamup (core) x) S 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0 0\n", pid, ticks)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStaleExternalConnectorsListsOnlyOldExternalConnectors(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte(fmt.Sprintf("cpu 1 2 3\nbtime %d\nprocesses 5\n", fakeBoot)), 0o644); err != nil {
		t.Fatal(err)
	}
	core := "/work/.teamup/programs/core/teamup-core"
	upgrade := time.Unix(fakeBoot, 0).Add(1000 * time.Second)
	fakeProc(t, root, 101, 100*time.Second, core, "connector", "claude", "mcp")                                                         // old external
	fakeProc(t, root, 102, 999*time.Second, core, "connector", "codex", "mcp", "--session-id", "x")                                     // old external, later
	fakeProc(t, root, 103, 1001*time.Second, core, "connector", "claude", "mcp")                                                        // started after the upgrade
	fakeProc(t, root, 104, 100*time.Second, core, "connector", "claude", "mcp", "--binding-id", "bnd_x")                                // managed route
	fakeProc(t, root, 105, 100*time.Second, core, "connector", "claude", "mcp", "--driver-socket=/s")                                   // managed route
	fakeProc(t, root, 109, 100*time.Second, core, "connector", "codex", "hold", "--session-id", "123e4567-e89b-12d3-a456-426614174000") // managed hold child
	fakeProc(t, root, 110, 100*time.Second, core, "connector", "amp", "hold", "--thread-id", "T-123", "--expected-room-id", "prj_x")    // BYOC Amp
	fakeProc(t, root, 106, 100*time.Second, core, "server", "run")                                                                      // not a connector
	fakeProc(t, root, 107, 100*time.Second, "/other/teamup-core", "connector", "claude", "mcp")                                         // another project's core
	fakeProc(t, root, 108, 100*time.Second, "/usr/bin/claude", "--print")                                                               // not Teamup at all
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	stale, err := staleExternalConnectors(root, core, upgrade)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, connector := range stale {
		pids = append(pids, connector.PID)
	}
	if fmt.Sprint(pids) != "[101 102 110]" {
		t.Fatalf("listed %v, want only the pre-upgrade external connectors [101 102 110]", pids)
	}
	if want := time.Unix(fakeBoot, 0).Add(100 * time.Second).UTC(); !stale[0].Started.Equal(want) {
		t.Fatalf("start time = %v, want %v", stale[0].Started, want)
	}
	var out bytes.Buffer
	reportStaleConnectors(&out, root, core, upgrade)
	for _, want := range []string{"3 external connector process(es)", "pid 101", "pid 102", "pid 110", "old build", "reconnect", "Teamup MCP server"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
	for _, unwanted := range []string{"pid 103", "pid 104", "pid 105", "pid 106", "pid 107", "pid 109"} {
		if strings.Contains(out.String(), unwanted) {
			t.Errorf("report lists %q:\n%s", unwanted, out.String())
		}
	}
}

func TestReportStaleConnectorsIsQuietWithNothingToReconnectAndHonestOnFailure(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte(fmt.Sprintf("btime %d\n", fakeBoot)), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	reportStaleConnectors(&out, root, "/work/.teamup/programs/core/teamup-core", time.Now())
	if out.Len() != 0 {
		t.Fatalf("an upgrade with nothing to reconnect printed %q", out.String())
	}
	reportStaleConnectors(&out, filepath.Join(root, "missing"), "/work/.teamup/programs/core/teamup-core", time.Now())
	if !strings.Contains(out.String(), "could not list external connectors") {
		t.Fatalf("a failed listing was silent: %q", out.String())
	}
}

func TestRefreshOpenCodePluginRunsTheInstalledCoreAndReportsFailureWithoutFailing(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "core")
	if err := os.WriteFile(core, []byte("#!/bin/sh\necho \"args: $*\"\npwd\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	refreshOpenCodePlugin(&out, dir, core)
	if !strings.Contains(out.String(), "args: connector opencode refresh") || !strings.Contains(out.String(), dir) {
		t.Fatalf("the installed core was not asked to refresh in the project: %q", out.String())
	}
	out.Reset()
	refreshOpenCodePlugin(&out, dir, filepath.Join(dir, "missing"))
	if !strings.Contains(out.String(), "could not refresh the OpenCode plugin") || !strings.Contains(out.String(), "teamup connector opencode install") {
		t.Fatalf("a failure was not reported: %q", out.String())
	}
}

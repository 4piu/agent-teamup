package coreinstall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestWindowsStaleConnectorUsesRunCopyAndStartTime(t *testing.T) {
	const readyEnv = "TEAMUP_TEST_STALE_CONNECTOR_READY"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	projectFixture, err := project.Init(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	core := filepath.Join(projectFixture.Root, ".teamup", "programs", "core", "teamup-core.exe")
	run := filepath.Join(os.Getenv("LOCALAPPDATA"), "Teamup", "run", projectFixture.Binding.ProjectID)
	if err := os.MkdirAll(run, 0700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	older, newer := "teamup-core-1122334455667788.exe", "teamup-core-8877665544332211.exe"
	start := func(dir, name string, managed bool) int {
		t.Helper()
		executable := filepath.Join(dir, name)
		if err := os.WriteFile(executable, payload, 0700); err != nil {
			t.Fatal(err)
		}
		args := []string{"connector", "claude", "mcp"}
		if managed {
			args = append(args, "--managed")
		}
		cmd := exec.CommandContext(t.Context(), executable, args...)
		ready := filepath.Join(dir, name+".ready")
		cmd.Env = append(os.Environ(), readyEnv+"="+ready)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(ready); err == nil {
				return cmd.Process.Pid
			}
			if time.Now().After(deadline) {
				t.Fatalf("process %s did not start", executable)
			}
		}
	}
	pid := start(run, older, false)
	unreadable := uint32(start(other, older, false))
	_ = start(run, "teamup-core-1111111111111111.exe", true)
	upgraded := time.Now().UTC()
	_ = start(run, newer, false)
	got, err := staleExternalConnectors("", core, upgraded)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PID != pid || !got[0].Started.Before(upgraded) {
		t.Fatalf("stale connectors = %+v, want only PID %d and its start time", got, pid)
	}
	var report strings.Builder
	reportStaleConnectors(&report, "", core, upgraded)
	if !strings.Contains(report.String(), "1 external connector process(es) started before this upgrade") ||
		!strings.Contains(report.String(), fmt.Sprintf("  pid %d, started ", pid)) {
		t.Fatalf("report = %s", report.String())
	}
	denied := false
	got, err = staleWindowsRunConnectors(run, upgraded, func(access uint32, inherit bool, pid uint32) (windows.Handle, error) {
		if pid == unreadable {
			denied = true
			return 0, windows.ERROR_ACCESS_DENIED
		}
		return windows.OpenProcess(access, inherit, pid)
	})
	if err != nil || !denied || len(got) != 1 || got[0].PID != pid {
		t.Fatalf("stale connectors with inaccessible candidate = %+v, err = %v, denied = %t; want only PID %d", got, err, denied, pid)
	}
}

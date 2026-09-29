//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestAmpBootstrapAndPresenceBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Amp connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "amp-connector")
	harness.deferDown(t, projectPath)
	pluginPath := filepath.Join(projectPath, ".amp", "plugins", "teamup.ts")
	sibling := filepath.Join(projectPath, ".amp", "plugins", "keep.ts")
	if err := os.MkdirAll(filepath.Dir(sibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dryRun := harness.mustRun(t, projectPath, "connector", "amp", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only") {
		t.Fatalf("dry run=%q", dryRun)
	}
	if _, err := os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Fatalf("dry run created plugin: %v", err)
	}
	installed := harness.mustRun(t, projectPath, "connector", "amp", "install")
	if !strings.Contains(installed, "Amp connector installed") || !strings.Contains(installed, "auto-discovers") {
		t.Fatalf("install=%q", installed)
	}
	plugin, err := os.ReadFile(pluginPath)
	if err != nil || !bytes.Contains(plugin, []byte(`const teamupExecutable = "teamup"`)) || !bytes.Contains(plugin, []byte(`const expectedTeamupRoomID = "prj_`)) || !bytes.Contains(plugin, []byte("appendUserMessage")) {
		t.Fatalf("plugin=%s err=%v", plugin, err)
	}
	if repeated := harness.mustRun(t, projectPath, "connector", "amp", "install"); !strings.Contains(repeated, "0 project file changes") {
		t.Fatalf("repeat install=%q", repeated)
	}

	harness.mustRun(t, projectPath, "server", "up", "-d")
	const threadID = "T-f9941a55-3765-421e-972f-05dc1138c3a3"
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	command := harness.command(projectPath, nil, "connector", "amp", "hold", "--thread-id", threadID, "--expected-room-id", selected.Binding.ProjectID)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan map[string]any, 1)
	go func() {
		var frame map[string]any
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		_ = json.Unmarshal([]byte(line), &frame)
		ready <- frame
	}()
	select {
	case frame := <-ready:
		if frame["kind"] != "ready" || frame["native_subject"] != threadID || frame["member_id"] == "" {
			t.Fatalf("ready=%+v", frame)
		}
	case <-time.After(5 * time.Second):
		_ = command.Process.Kill()
		t.Fatal("Amp connector did not become ready")
	}
	_ = stdin.Close()
	_ = command.Process.Signal(os.Interrupt)
	_ = command.Wait()

	harness.mustRun(t, projectPath, "server", "down", "--force")
	uninstalled := harness.mustRun(t, projectPath, "connector", "amp", "uninstall")
	if !strings.Contains(uninstalled, "Amp connector uninstalled") {
		t.Fatalf("uninstall=%q", uninstalled)
	}
	if _, err = os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Fatalf("plugin remains: %v", err)
	}
	if kept, readErr := os.ReadFile(sibling); readErr != nil || string(kept) != "// keep\n" {
		t.Fatalf("sibling=%q err=%v", kept, readErr)
	}
}

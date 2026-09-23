//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestManagedACPAuthorizationAndPresenceBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed ACP connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	for _, candidate := range []struct {
		name      string
		display   string
		adapter   string
		namespace string
	}{
		{"cursor", "Cursor", "teamup.cursor", "cursor/acp-session-v1"},
		{"grok", "Grok Build", "teamup.grok-build", "grok-build/session-v1"},
		{"kimi", "Kimi Code", "teamup.kimi-code", "kimi-code/session-v1"},
		{"qwen", "Qwen Code", "teamup.qwen-code", "qwen-code/session-v1"},
		{"pi", "Pi", "teamup.pi", "pi/session-v1"},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			projectPath := harness.newProject(t, "managed-acp-"+candidate.name)
			harness.deferDown(t, projectPath)
			dryRun := harness.mustRun(t, projectPath, "connector", candidate.name, "install", "--dry-run")
			if !strings.Contains(dryRun, "Dry run only") || !strings.Contains(dryRun, candidate.adapter+"/1") || !strings.Contains(dryRun, candidate.namespace) {
				t.Fatalf("dry-run output=%q", dryRun)
			}
			installed := harness.mustRun(t, projectPath, "connector", candidate.name, "install")
			if !strings.Contains(installed, candidate.display+" managed connector installed") || !strings.Contains(installed, "0 harness project file changes") {
				t.Fatalf("install output=%q", installed)
			}
			second := harness.mustRun(t, projectPath, "connector", candidate.name, "install")
			if !strings.Contains(second, candidate.display+" managed connector installed") {
				t.Fatalf("idempotent install output=%q", second)
			}
			harness.mustRun(t, projectPath, "server", "up", "-d")
			command := harness.command(projectPath, nil, "connector", candidate.name, "hold", "--session-id", "11111111-1111-4111-8111-111111111111")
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
				_ = json.Unmarshal([]byte(readManagedACPLine(bufio.NewReader(stdout))), &frame)
				ready <- frame
			}()
			select {
			case frame := <-ready:
				if frame["kind"] != "ready" || frame["native_subject"] != "11111111-1111-4111-8111-111111111111" || frame["member_id"] == "" {
					t.Fatalf("ready frame=%+v", frame)
				}
			case <-time.After(5 * time.Second):
				_ = command.Process.Kill()
				t.Fatal("managed ACP connector did not become ready")
			}
			_ = stdin.Close()
			_ = command.Process.Signal(os.Interrupt)
			_ = command.Wait()
			harness.mustRun(t, projectPath, "server", "down", "--force")
			uninstalled := harness.mustRun(t, projectPath, "connector", candidate.name, "uninstall")
			if !strings.Contains(uninstalled, candidate.display+" managed connector uninstalled") {
				t.Fatalf("uninstall output=%q", uninstalled)
			}
			harness.mustRun(t, projectPath, "server", "up", "-d")
			output, runErr := harness.run(projectPath, nil, "connector", candidate.name, "hold", "--session-id", "11111111-1111-4111-8111-111111111111")
			if runErr == nil || !strings.Contains(output, "forbidden") {
				t.Fatalf("unauthorized hold err=%v output=%q", runErr, output)
			}
		})
	}
}

func readManagedACPLine(reader *bufio.Reader) string {
	line, _ := reader.ReadString('\n')
	return line
}

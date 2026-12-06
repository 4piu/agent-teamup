package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestWindowsConnectorManagerExecutable(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	manager := filepath.Join(root, "teamup.exe")
	if err := os.WriteFile(manager, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", manager)
	if got, err := connectorManagerExecutable(root); err != nil || got != manager {
		t.Fatalf("manager = %q, %v", got, err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", filepath.Join(root, "TEAMUP-CORE.EXE"))
	if _, err := connectorManagerExecutable(root); err == nil || !strings.Contains(err.Error(), "project-local teamup-core") {
		t.Fatalf("selected core: %v", err)
	}
}

func TestWindowsCodexConnectorRefusesScripts(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	manager := filepath.Join(root, "teamup.exe")
	if err := os.WriteFile(manager, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", manager)
	bin := t.TempDir()
	codex := filepath.Join(bin, "codex.cmd")
	if err := os.WriteFile(codex, []byte("@exit /b 99\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("PATHEXT", ".COM;.EXE;.BAT;.CMD")
	t.Chdir(root)
	for _, action := range []string{"install", "mcp"} {
		var stdout, stderr strings.Builder
		args := []string{action}
		if action == "mcp" {
			args = append(args, "--codex-bin", codex, "--expected-room-id", "prj_00000000000000000000000000")
		}
		code := runCodexConnector(args, root, strings.NewReader(""), &stdout, &stderr)
		want := "connector codex " + action + ": Codex's program must be an .exe; " + codex + " is a script. Install Codex's Windows program.\n"
		if code != ExitUsage || stderr.String() != want || stdout.Len() != 0 {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", action, code, stdout.String(), stderr.String())
		}
	}
}

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestConnectorManagerExecutableSelectsExternalDevManagerOrPATH(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", "")
	t.Setenv("PATH", t.TempDir())
	if got, err := connectorManagerExecutable(root); err != nil || got != "teamup" {
		t.Fatalf("PATH fallback = %q, %v", got, err)
	}
	manager := filepath.Join(t.TempDir(), toolchain.ProgramName("teamup-dev"))
	if err := os.WriteFile(manager, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", manager)
	if got, err := connectorManagerExecutable(root); err != nil || got != manager {
		t.Fatalf("development manager = %q, %v", got, err)
	}
	core := filepath.Join(root, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
	if err := os.MkdirAll(filepath.Dir(core), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", core)
	if _, err := connectorManagerExecutable(root); err == nil {
		t.Fatal("project-local core accepted as manager")
	}
	alias := filepath.Join(t.TempDir(), toolchain.ProgramName("teamup"))
	if err := os.Symlink(core, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", alias)
	if _, err := connectorManagerExecutable(root); err == nil {
		t.Fatal("symlink to project-local core accepted as manager")
	}
}

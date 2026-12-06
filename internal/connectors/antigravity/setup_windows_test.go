package antigravity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsHookSetupQuotesAndOwnsTheNativeCommand(t *testing.T) {
	root, home := setupDirs(t)
	launcher := filepath.Join(root, "Launcher Folder", "teamup.exe")
	plan := installSetup(t, root, home, launcher)
	hooks := readText(t, workspaceHooksPath(root))
	command := "\"" + launcher + "\" connector antigravity hook"
	if !strings.Contains(hooks, strings.ReplaceAll(strings.ReplaceAll(command, "\\", "\\\\"), "\"", "\\\"")) ||
		!ownedHookCommand(command) || !ownedHookCommand("teamup connector antigravity hook") ||
		ownedHookCommand("'"+launcher+"' connector antigravity hook") {
		t.Fatalf("unexpected hook commands: %s", hooks)
	}
	if len(plan.Changes) != 3 {
		t.Fatalf("install changes = %d", len(plan.Changes))
	}
	uninstall, err := PlanProjectUninstall(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = ApplySetup(uninstall); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "%temp%", "teamup.exe")
	_, err = PlanInstall(root, home, path, testRoom)
	var invalid *InvalidHookProgramError
	if !errors.As(err, &invalid) || err.Error() != "Teamup's program path can't contain %: "+path {
		t.Fatalf("literal percent path: %v", err)
	}
	core := filepath.Join(root, "teamup-core.exe")
	if _, err := PlanInstall(root, home, core, testRoom); err == nil || !strings.Contains(err.Error(), "project-local teamup-core") {
		t.Fatalf("selected core: %v", err)
	}
	if _, err := os.Stat(workspaceHooksPath(root)); !errors.Is(err, os.ErrNotExist) {
		if err != nil || strings.Contains(readText(t, workspaceHooksPath(root)), "connector antigravity hook") {
			t.Fatalf("owned hooks remain: %v", err)
		}
	}
}

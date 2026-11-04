package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestManagedPinRequiresAbsoluteProjectBeforeCWDDiscovery(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, app := range []string{"claude", "codex", "opencode", "copilot"} {
		for _, tail := range [][]string{nil, {"--project", "relative"}} {
			args := append([]string{"connector", app, "mcp", "--managed"}, tail...)
			err := verifySelectedInvocation(args)
			if err == nil || !strings.Contains(err.Error(), "Managed connectors need --project <absolute project root>.") {
				t.Fatalf("%v: got %v", args, err)
			}
		}
	}
}

func TestManagedPinUsesExplicitProjectAndRetainsExecutableCheck(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for _, app := range []string{"claude", "codex", "opencode", "copilot"} {
		err := verifySelectedInvocation([]string{"connector", app, "mcp", "--managed", "--project", root})
		pinned := filepath.Join(root, ".teamup", "programs", "core", "teamup-core")
		if err == nil || !strings.Contains(err.Error(), "selected executable is unavailable") || !strings.Contains(err.Error(), pinned) {
			t.Fatalf("%s: got %v; want executable check in %s", app, err, root)
		}
	}
}

package claude

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestClaudeRoomIntentSurvivesMoveAndRejectsInheritedOrStaleConfig(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	original := filepath.Join(base, "original")
	if err := os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	installed, err := project.Init(ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "moved")
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyClaudeRoomIntent(ctx, moved, installed.Binding.ProjectID); err != nil {
		t.Fatalf("whole-project move changed room intent: %v", err)
	}
	nested := filepath.Join(moved, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	other, err := project.Init(ctx, nested)
	if err != nil {
		t.Fatal(err)
	}
	if other.Binding.ProjectID == installed.Binding.ProjectID {
		t.Fatal("nested room reused parent ID")
	}
	if _, err := verifyClaudeRoomIntent(ctx, nested, installed.Binding.ProjectID); err == nil || !strings.Contains(err.Error(), "reinstall the connector") {
		t.Fatalf("inherited parent connector did not reject nested room: %v", err)
	}
	t.Chdir(nested)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "123e4567-e89b-12d3-a456-426614174000")
	// Harness working-directory metadata does not override installed room intent.
	t.Setenv("CLAUDE_PROJECT_DIR", "unrelated-relative-directory")
	t.Setenv(expectedRoomEnvironment, installed.Binding.ProjectID)
	if err := RunBYOCMCP(ctx, strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "reinstall the connector") {
		t.Fatalf("Claude MCP did not reject nested room before attachment: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(moved, ".teamup")); err != nil {
		t.Fatal(err)
	}
	reinitialized, err := project.Init(ctx, moved)
	if err != nil {
		t.Fatal(err)
	}
	if reinitialized.Binding.ProjectID == installed.Binding.ProjectID {
		t.Fatal("reinitialized room reused old ID")
	}
	if _, err := verifyClaudeRoomIntent(ctx, moved, installed.Binding.ProjectID); err == nil {
		t.Fatal("stale Claude connector joined reinitialized room")
	}
}

func TestClaudeRoomIntentReinstallsAfterTeamupOnlyMove(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	oldRoot, newRoot := filepath.Join(base, "old"), filepath.Join(base, "new")
	for _, root := range []string{oldRoot, newRoot} {
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	installed, err := project.Init(ctx, oldRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(oldRoot, ".teamup"), filepath.Join(newRoot, ".teamup")); err != nil {
		t.Fatal(err)
	}
	selected, err := project.Discover(ctx, newRoot)
	if err != nil || selected.Binding.ProjectID != installed.Binding.ProjectID {
		t.Fatalf("moved room identity = %+v, %v", selected, err)
	}
	plan, err := PlanBootstrap(newRoot, "teamup", selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(newRoot); state != InstallInstalled {
		t.Fatalf("reinstalled connector state = %s", state)
	}
}

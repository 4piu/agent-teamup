package opencode

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/opencodebootstrap"
)

func TestOpenCodeRoomIntentSurvivesMovesAndRejectsWrongRoom(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	root := filepath.Join(parent, "original")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	selected, err := project.Init(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := opencodebootstrap.PlanBootstrap(root, "teamup", selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plan.Changes[0].After), `const expectedTeamupRoomID = "`+selected.Binding.ProjectID+`";`) {
		t.Fatal("generated OpenCode plugin lacks its intended room ID")
	}
	if err := verifyOpenCodeRoomIntent(ctx, root, selected.Binding.ProjectID); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := verifyOpenCodeRoomIntent(ctx, moved, selected.Binding.ProjectID); err != nil {
		t.Fatalf("whole-project move: %v", err)
	}
	nested := filepath.Join(moved, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := project.Init(ctx, nested); err != nil {
		t.Fatal(err)
	}
	if err := verifyOpenCodeRoomIntent(ctx, nested, selected.Binding.ProjectID); err == nil || !strings.Contains(err.Error(), "connector belongs to Teamup room") {
		t.Fatalf("inherited connector joined nested room: %v", err)
	}
	newParent := filepath.Join(parent, "new-parent")
	if err := os.Mkdir(newParent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(moved, ".teamup"), filepath.Join(newParent, ".teamup")); err != nil {
		t.Fatal(err)
	}
	if err := verifyOpenCodeRoomIntent(ctx, newParent, selected.Binding.ProjectID); err != nil {
		t.Fatalf(".teamup-only move: %v", err)
	}
	if _, err := project.Init(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if err := verifyOpenCodeRoomIntent(ctx, moved, selected.Binding.ProjectID); err == nil || !strings.Contains(err.Error(), "connector belongs to Teamup room") {
		t.Fatalf("stale connector joined reinitialized room: %v", err)
	}
}

package claude

import (
	"context"
	"github.com/4piu/agent-teamup/internal/project"
	"testing"
)

func statusLineProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	// No host status line leaks into a test.
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	return root
}

package manager

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestCursorArgumentsRequireExactFullAccessProfile(t *testing.T) {
	profile := config.Profile{
		Adapter: config.CursorAdapterID, SupportedVersion: config.CursorPinnedVersion,
		Workspace: filepath.Clean(t.TempDir()), Model: "cursor-small", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	arguments, err := cursorArguments(profile)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--force", "--sandbox", "disabled", "--approve-mcps"}
	if !reflect.DeepEqual(arguments, want) {
		t.Fatalf("arguments = %#v", arguments)
	}
	profile.Sandbox = "workspace-write"
	if _, err = cursorArguments(profile); err == nil {
		t.Fatal("Cursor runtime accepted a non-full-access profile")
	}
}

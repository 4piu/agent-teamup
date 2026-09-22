package opencode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run explicitly with TEAMUP_OPENCODE_LIVE=1. This gate uses isolated
// OpenCode data/config/cache roots and never invokes a model.
func TestLiveOwnedServiceLifecycleAndExactSession(t *testing.T) {
	if os.Getenv("TEAMUP_OPENCODE_LIVE") != "1" {
		t.Skip("set TEAMUP_OPENCODE_LIVE=1 to run the pinned real-harness gate")
	}
	executable, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode is unavailable")
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		t.Fatal(err)
	}
	version, err := exec.Command(executable, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(version), PinnedVersion) {
		t.Fatalf("pinned OpenCode %s is required: %v %q", PinnedVersion, err, version)
	}
	root := t.TempDir()
	workspace := filepath.Join(root, "work")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_CACHE_HOME="+filepath.Join(root, "cache"),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{Executable: executable, Directory: workspace, Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		if err := controller.Close(closeCtx); err != nil {
			t.Errorf("close owned service: %v", err)
		}
	}()
	session, err := controller.CreateSession(ctx, CreateOptions{
		Title: "Teamup live lifecycle gate",
		Model: &ModelRef{ProviderID: "opencode", ID: "ling-3.0-flash-fin-free", Variant: "low"},
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := controller.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID != session.ID || loaded.Location.Directory != workspace {
		t.Fatalf("loaded session = %#v", loaded)
	}
	if _, err := controller.ListModels(ctx); err != nil {
		t.Fatalf("list models: %v", err)
	}
	active, err := controller.SessionActive(ctx, session.ID)
	if err != nil || active {
		t.Fatalf("session active=%v err=%v", active, err)
	}
	target := ModelRef{ProviderID: "teamup-fixture", ID: "nested/model", Variant: "deep"}
	switched, err := controller.SwitchModel(ctx, session.ID, target)
	if err != nil || switched.ID != session.ID || switched.Model == nil || *switched.Model != target {
		t.Fatalf("switched session=%#v err=%v", switched, err)
	}
	reference, err := NativeConversationReference(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := controller.ResolveSessionReference(ctx, reference)
	if err != nil || resolved.ID != session.ID {
		t.Fatalf("resolved session=%#v err=%v", resolved, err)
	}
	if err := controller.WaitIdle(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if err := controller.DeleteSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
}

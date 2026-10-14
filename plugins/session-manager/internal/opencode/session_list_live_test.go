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

// Run explicitly with TEAMUP_OPENCODE_LIVE=1. Like the lifecycle gate it uses
// isolated OpenCode data/config/cache roots, creates two sessions there and
// never invokes a model; it checks that the real list shape decodes and pages.
func TestLiveOpenCodeSessionListShape(t *testing.T) {
	if os.Getenv("TEAMUP_OPENCODE_LIVE") != "1" {
		t.Skip("set TEAMUP_OPENCODE_LIVE=1 to run the model-free real-harness gate")
	}
	executable, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode is unavailable")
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
	version, _ := exec.Command(executable, "--version").Output()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
	created := make(map[string]bool)
	for _, title := range []string{"Teamup list probe one", "Teamup list probe two"} {
		session, err := controller.CreateSession(ctx, CreateOptions{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		created[session.ID] = true
	}
	page, err := controller.ListSessions(ctx, nil)
	if err != nil {
		t.Fatalf("%s: %v", version, err)
	}
	found := 0
	for _, session := range page.Sessions {
		if created[session.ID] {
			found++
			if !session.AdoptableRoot(workspace) || session.Title == "" || session.UpdatedAt.Before(time.Now().Add(-time.Hour)) {
				t.Fatalf("listed session=%+v", session)
			}
		}
	}
	t.Logf("%s: page 1 has %d rows, next cursor %v", strings.TrimSpace(string(version)), len(page.Sessions), page.NextCursor != nil)
	if found != len(created) {
		t.Fatalf("listed %d of %d created sessions: %+v", found, len(created), page)
	}
	// OpenCode may offer a cursor after a short page; following it must
	// advance and end, never repeat.
	for number := 2; page.NextCursor != nil && number <= 5; number++ {
		previous := *page.NextCursor
		if page, err = controller.ListSessions(ctx, &previous); err != nil {
			t.Fatalf("page %d: %v", number, err)
		}
		t.Logf("page %d has %d rows, next cursor %v", number, len(page.Sessions), page.NextCursor != nil)
		if page.NextCursor != nil && *page.NextCursor == previous {
			t.Fatalf("page %d repeated its cursor", number)
		}
	}
	if page.NextCursor != nil {
		t.Fatal("the session list did not end")
	}
}

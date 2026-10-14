package codex

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Run explicitly with TEAMUP_CODEX_THREAD_LIST_LIVE=1, optionally with
// TEAMUP_CODEX_THREAD_LIST_CWD set to a project folder. It reads at most
// three thread/list pages from the user's own Codex home: no thread is
// started, resumed or archived, and no model is called. It logs counts only.
func TestLiveCodexThreadListPages(t *testing.T) {
	if os.Getenv("TEAMUP_CODEX_THREAD_LIST_LIVE") != "1" {
		t.Skip("set TEAMUP_CODEX_THREAD_LIST_LIVE=1 to run the read-only Codex thread/list probe")
	}
	cwd := os.Getenv("TEAMUP_CODEX_THREAD_LIST_CWD")
	if cwd == "" {
		// Without a project folder the probe still proves that Codex accepts
		// the parameters and that an (empty) page decodes.
		cwd = t.TempDir()
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is unavailable")
	}
	version, _ := exec.Command(binary, "--version").Output()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{Executable: binary, Args: []string{"app-server"}, Directory: t.TempDir(), Environment: os.Environ(), CloseGrace: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	var cursor *string
	for page := 1; page <= 3; page++ {
		listed, err := controller.ListThreads(ctx, cwd, cursor)
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		adoptable := 0
		for _, thread := range listed.Threads {
			if thread.AdoptableRoot(cwd) {
				adoptable++
			}
		}
		t.Logf("%s page %d: %d rows, %d adoptable, next cursor %v", strings.TrimSpace(string(version)), page, len(listed.Threads), adoptable, listed.NextCursor != nil)
		if listed.NextCursor == nil {
			return
		}
		if cursor != nil && *listed.NextCursor == *cursor {
			t.Fatal("thread/list returned the same cursor again")
		}
		cursor = listed.NextCursor
	}
}

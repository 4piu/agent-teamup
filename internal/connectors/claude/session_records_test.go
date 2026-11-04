package claude

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sessionIDNumber(n int) string { return fmt.Sprintf("123e4567-e89b-12d3-a456-%012d", n) }

func writeSessionRecords(t *testing.T, root, session string) {
	t.Helper()
	directory := eventRecordDirectory(root)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".json", ".runtime.json", ".s3.json", ".lock"} {
		if err := os.WriteFile(filepath.Join(directory, session+suffix), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func sessionsWithRecords(t *testing.T, root string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(eventRecordDirectory(root))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, entry := range entries {
		if match := sessionRecordName.FindStringSubmatch(entry.Name()); match != nil {
			found[match[1]] = true
		}
	}
	return found
}

// A connector start removes the records of sessions no running Claude Code
// holds; live ones and its own are kept, and an unreadable registry removes
// nothing.
func TestSweepRemovesRecordsOfSessionsThatAreNotLive(t *testing.T) {
	root := statusLineProject(t)
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	process := exec.Command("sleep", "60")
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
	if err := os.MkdirAll(filepath.Join(config, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	register := func(file string, pid int, session string) {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q}`, pid, session)
		if err := os.WriteFile(filepath.Join(config, "sessions", file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const dead = 2147483000 // no such process
	register("live.json", process.Process.Pid, sessionIDNumber(1))
	register("gone.json", dead, sessionIDNumber(2))
	for n := 1; n <= 60; n++ {
		writeSessionRecords(t, root, sessionIDNumber(n))
	}
	own := sessionIDNumber(3)
	var diagnostics strings.Builder
	sweepSessionRecords(root, own, &diagnostics)
	found := sessionsWithRecords(t, root)
	if len(found) != 2 || !found[sessionIDNumber(1)] || !found[own] || diagnostics.Len() != 0 {
		t.Fatalf("after the sweep: %v %q", found, diagnostics.String())
	}
	// An unreadable registry entry: nothing is removed.
	writeSessionRecords(t, root, sessionIDNumber(9))
	if err := os.WriteFile(filepath.Join(config, "sessions", "bad.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	sweepSessionRecords(root, own, &diagnostics)
	if !sessionsWithRecords(t, root)[sessionIDNumber(9)] || !strings.Contains(diagnostics.String(), "Couldn't read Claude Code's session list: ") {
		t.Fatalf("records removed or no diagnostic while the registry was unreadable: %q", diagnostics.String())
	}
	// A missing folder is unknown too, never "everything is dead".
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	sweepSessionRecords(root, own, io.Discard)
	if !sessionsWithRecords(t, root)[sessionIDNumber(9)] {
		t.Fatal("records removed while the sessions folder was missing")
	}
}

func TestRemoveSessionRecordsLeavesOtherSessions(t *testing.T) {
	root := statusLineProject(t)
	writeSessionRecords(t, root, sessionIDNumber(1))
	writeSessionRecords(t, root, sessionIDNumber(2))
	if err := removeSessionRecords(root, sessionIDNumber(1)); err != nil {
		t.Fatal(err)
	}
	found := sessionsWithRecords(t, root)
	if len(found) != 1 || !found[sessionIDNumber(2)] {
		t.Fatalf("records = %v", found)
	}
}

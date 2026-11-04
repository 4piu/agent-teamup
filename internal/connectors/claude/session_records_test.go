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

func writeTemporaryRecords(t *testing.T, root, session string) []string {
	t.Helper()
	directory := eventRecordDirectory(root)
	var names []string
	for _, name := range []string{session + ".4821.tmp", session + ".runtime.json.7734.tmp", session + ".s3.json.2290.tmp"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	return names
}

func recordFilesOf(t *testing.T, root, session string) []string {
	t.Helper()
	entries, err := os.ReadDir(eventRecordDirectory(root))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), session) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// The leftovers of an interrupted write go with their session's records, at
// member removal and in the start-up sweep; a live session's are kept (R-10).
func TestSessionRecordRemovalIncludesLeftoverTemporaryFiles(t *testing.T) {
	root := statusLineProject(t)
	for _, n := range []int{1, 2, 3} {
		writeSessionRecords(t, root, sessionIDNumber(n))
		writeTemporaryRecords(t, root, sessionIDNumber(n))
	}
	if err := removeSessionRecords(root, sessionIDNumber(1)); err != nil {
		t.Fatal(err)
	}
	if left := recordFilesOf(t, root, sessionIDNumber(1)); len(left) != 0 {
		t.Fatalf("member removal left %v", left)
	}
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
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q}`, process.Process.Pid, sessionIDNumber(2))
	if err := os.WriteFile(filepath.Join(config, "sessions", "live.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(eventRecordDirectory(root), "notes.txt")
	if err := os.WriteFile(stray, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	sweepSessionRecords(root, sessionIDNumber(9), io.Discard)
	if left := recordFilesOf(t, root, sessionIDNumber(3)); len(left) != 0 {
		t.Fatalf("the sweep left %v of a session that is not live", left)
	}
	if left := recordFilesOf(t, root, sessionIDNumber(2)); len(left) != 7 {
		t.Fatalf("a live session's files = %v, want its 4 records and 3 temporaries", left)
	}
	if _, err := os.Stat(stray); err != nil {
		t.Fatalf("an unrelated file was removed: %v", err)
	}
}

// One registry entry that can't be read means the list is unknown: nothing is
// removed, even though the other entries read fine (R-10).
func TestSweepRemovesNothingWhenOneRegistryEntryIsUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not stop root")
	}
	root := statusLineProject(t)
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.MkdirAll(filepath.Join(config, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	good := fmt.Sprintf(`{"pid":%d,"sessionId":%q}`, os.Getpid(), sessionIDNumber(1))
	if err := os.WriteFile(filepath.Join(config, "sessions", "a.json"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(config, "sessions", "b.json")
	if err := os.WriteFile(unreadable, []byte(good), 0o000); err != nil {
		t.Fatal(err)
	}
	writeSessionRecords(t, root, sessionIDNumber(2))
	var diagnostics strings.Builder
	sweepSessionRecords(root, sessionIDNumber(9), &diagnostics)
	if !sessionsWithRecords(t, root)[sessionIDNumber(2)] || !strings.Contains(diagnostics.String(), "Couldn't read Claude Code's session list: ") {
		t.Fatalf("records removed or no diagnostic: %q", diagnostics.String())
	}
}

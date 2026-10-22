package waketrace

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAlwaysOnLogRotatesWithinTwoMiBAndContainsNoFreeFormData(t *testing.T) {
	t.Chdir(t.TempDir())
	record := Record{Component: "claude", Stage: "received", MemberID: "mem_00000000000000000000000000", SessionID: "ses_not_a_handle", NativeThread: "SECRET_BODY", Kind: "normal", Reason: "admission", Outcome: "SECRET_TOKEN"}
	var wait sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for i := 0; i < 2500; i++ {
				if err := appendFile(record); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wait.Wait()
	base := filepath.Join(".teamup", "logs", "connectors", record.MemberID+".wake.jsonl")
	var total int64
	for _, path := range []string{base + ".1", base} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode=%o", path, info.Mode().Perm())
		}
		total += info.Size()
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			line := scanner.Bytes()
			if bytes.Contains(line, []byte("SECRET")) || bytes.Contains(line, []byte("ses_")) {
				t.Fatalf("secret in %s", line)
			}
			var value map[string]any
			if json.Unmarshal(line, &value) != nil {
				t.Fatalf("invalid JSONL: %q", line)
			}
		}
		file.Close()
		if err = scanner.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if total > 2*maximumLogBytes {
		t.Fatalf("logs total=%d", total)
	}
	if info, err := os.Stat(filepath.Dir(base)); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode=%v err=%v", info.Mode().Perm(), err)
	}
}

func TestWriterRefusesSymlinkAndBoundsClassifications(t *testing.T) {
	root := t.TempDir()
	member := "mem_00000000000000000000000000"
	directory := filepath.Join(root, ".teamup", "logs", "connectors")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside")
	if err := os.WriteFile(target, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, member+".wake.jsonl")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	writer, err := NewWriter(root, member)
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Append(Record{Component: "SECRET", Stage: "SECRET", SessionID: "ses_SECRET", Reason: "SECRET", Outcome: "SECRET"}); err == nil {
		t.Fatal("symlinked wake log accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "safe" {
		t.Fatalf("symlink target=%q err=%v", data, err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = writer.Append(Record{Component: "SECRET", Stage: "SECRET", SessionID: "ses_SECRET", Reason: "SECRET", Outcome: "SECRET"}); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("SECRET")) || bytes.Contains(data, []byte("ses_")) {
		t.Fatalf("unbounded field reached log: %s", data)
	}
}

func TestWriterKeepsLogicalSessionIDButRejectsBearerHandle(t *testing.T) {
	root := t.TempDir()
	member := "mem_00000000000000000000000000"
	writer, err := NewWriter(root, member)
	if err != nil {
		t.Fatal(err)
	}
	logical := "ses_00000000000000000000000000"
	if err = writer.Append(Record{Component: "claude", Stage: "received", SessionID: logical}); err != nil {
		t.Fatal(err)
	}
	if err = writer.Append(Record{Component: "claude", Stage: "received", SessionID: "long-base64url-bearer-handle-secret"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "connectors", member+".wake.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(data, []byte(logical)) != 1 || bytes.Contains(data, []byte("bearer-handle-secret")) {
		t.Fatalf("session identity/handle boundary violated: %s", data)
	}
}

func TestWriterRefusesSymlinkedLogDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, ".teamup")); err != nil {
		t.Fatal(err)
	}
	writer, err := NewWriter(root, "mem_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Append(Record{Component: "codex", Stage: "received"}); err == nil {
		t.Fatal("symlinked log directory accepted")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("outside entries=%v err=%v", entries, err)
	}
}

func TestWriterAllowsSymlinkedProjectRoot(t *testing.T) {
	realRoot := t.TempDir()
	link := filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(realRoot, link); err != nil {
		t.Fatal(err)
	}
	writer, err := NewWriter(link, "mem_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Append(Record{Component: "claude", Stage: "received"}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(realRoot, ".teamup", "logs", "connectors", "mem_00000000000000000000000000.wake.jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestTraceIsOneFixedShapeObservation(t *testing.T) {
	var output bytes.Buffer
	write(&output, Record{Component: "codex", Stage: "dropped_empty", MemberID: "mem_a", SessionID: "ses_a", NativeThread: "thread", Generation: 3, Kind: "normal", Reason: "admission"})
	if bytes.Count(output.Bytes(), []byte{'\n'}) != 1 {
		t.Fatalf("not one line: %q", output.String())
	}
	var document map[string]any
	if err := json.Unmarshal(output.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, document["time"].(string)); err != nil {
		t.Fatal(err)
	}
	if document["stage"] != "dropped_empty" || document["generation"] != float64(3) || len(document) != 9 {
		t.Fatalf("unexpected trace fields: %v", document)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("unavailable") }

func TestTraceFailureDoesNotAffectTheDecision(t *testing.T) {
	write(failingWriter{}, Record{Component: "server", Stage: "emitted"})
}

func TestEmitRequiresExplicitOptIn(t *testing.T) {
	if os.Getenv("TEAMUP_WAKE_TRACE_TEST_CHILD") == "1" {
		Emit(Record{Component: "codex", Stage: "received"})
		return
	}
	for _, enabled := range []string{"", "0", "true", "1"} {
		t.Run(enabled, func(t *testing.T) {
			t.Setenv("TEAMUP_WAKE_TRACE", enabled)
			command := exec.Command(os.Args[0], "-test.run=^TestEmitRequiresExplicitOptIn$")
			command.Env = append(os.Environ(), "TEAMUP_WAKE_TRACE_TEST_CHILD=1")
			var output bytes.Buffer
			command.Stderr = &output
			if err := command.Run(); err != nil {
				t.Fatal(err)
			}
			if (output.Len() != 0) != (enabled == "1") {
				t.Fatalf("enabled=%q stderr=%q", enabled, output.String())
			}
		})
	}
}

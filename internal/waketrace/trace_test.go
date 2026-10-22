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
			if bytes.Contains(line, []byte("SECRET")) {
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

package waketrace

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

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

package hostservice

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLimitedTurnTracePreservesFrameAndIdentifiesRequest(t *testing.T) {
	root := traceTestWorkspace(t)
	tr := newDeliveryTrace(root)
	frame := json.RawMessage(`{ "type": "result", "result": "line\nline" }`)
	tr.limited("member", "request", []json.RawMessage{frame})
	tr.close()
	raw, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(raw))
	a := strings.Index(text, "limited_turn ")
	if a < 0 || !strings.Contains(text, " member ") {
		t.Fatal(text)
	}
	var got struct {
		Request string `json:"request_id"`
		Frame   string `json:"frame"`
	}
	if err := json.Unmarshal([]byte(text[a+len("limited_turn "):]), &got); err != nil {
		t.Fatal(err)
	}
	if got.Request != "request" || got.Frame != string(frame) {
		t.Fatalf("%+v", got)
	}
	if strings.Count(string(raw), "\n") != 1 {
		t.Fatal("native frame forged trace lines")
	}
}

func TestTurnNoteTracePreservesDiagnosticAndIdentity(t *testing.T) {
	for _, request := range []string{"request", ""} {
		t.Run("request="+request, func(t *testing.T) {
			root := traceTestWorkspace(t)
			tr := newDeliveryTrace(root)
			note := "conversation file: permission denied\nforged line"
			tr.turnNote("member", request, "")
			tr.turnNote("member", request, note)
			tr.close()
			raw, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
			if err != nil {
				t.Fatal(err)
			}
			text := strings.TrimSpace(string(raw))
			i := strings.Index(text, "turn_note ")
			if i < 0 || !strings.Contains(text, " member ") {
				t.Fatal(text)
			}
			var got struct {
				Request string `json:"request_id"`
				Note    string `json:"note"`
			}
			if err := json.Unmarshal([]byte(text[i+len("turn_note "):]), &got); err != nil {
				t.Fatal(err)
			}
			if got.Request != request || got.Note != note {
				t.Fatalf("%+v", got)
			}
			if strings.Count(string(raw), "\n") != 1 {
				t.Fatal("diagnostic forged trace lines or empty note traced")
			}
		})
	}
}

func TestUsageFailureTraceThrottlesPerWorkerAndError(t *testing.T) {
	now := time.Date(2026, 11, 29, 14, 38, 0, 0, time.UTC)
	old := clock
	clock = func() time.Time { return now }
	t.Cleanup(func() { clock = old })
	root := traceTestWorkspace(t)
	tr := newDeliveryTrace(root)
	failure := errors.New("HTTP 503")
	tr.usageFailure("worker-a", "OpenCode", failure)
	now = now.Add(59 * time.Minute)
	tr.usageFailure("worker-a", "OpenCode", failure)
	tr.usageFailure("worker-a", "OpenCode", context.DeadlineExceeded)
	tr.usageFailure("worker-b", "Copilot", failure)
	now = now.Add(time.Minute)
	tr.usageFailure("worker-a", "OpenCode", failure)
	tr.close()
	raw, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Count(got, " worker-a usage_read_failed OpenCode: \"HTTP 503\"") != 2 ||
		strings.Count(got, " worker-a usage_read_failed OpenCode: \"context deadline exceeded\"") != 1 ||
		strings.Count(got, " worker-b usage_read_failed Copilot: \"HTTP 503\"") != 1 ||
		strings.Count(got, "\n") != 4 {
		t.Fatal(got)
	}
}

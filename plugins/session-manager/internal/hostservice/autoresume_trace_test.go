package hostservice

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLimitedTurnTracePreservesFrameAndIdentifiesRequest(t *testing.T) {
	root := t.TempDir()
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
			root := t.TempDir()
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

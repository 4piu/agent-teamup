package claude

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestContextuseLiveFramesReachObserver(t *testing.T) {
	c := runtimeController()
	var got []string
	c.frame = func(raw json.RawMessage) {
		var frame struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		got = append(got, frame.Type)
		_ = c.Runtime()
	}
	frames := recording(t, "runtime-turns.jsonl")
	c.readLoop(strings.NewReader(strings.Join(frames, "\n") + "\n"))
	if len(got) != len(frames) {
		t.Fatalf("observer saw %d/%d accepted frames", len(got), len(frames))
	}
}

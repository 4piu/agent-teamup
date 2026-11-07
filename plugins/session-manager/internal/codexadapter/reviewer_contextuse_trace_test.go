package codexadapter

import (
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"testing"
)

func TestReviewerContextuseRetainsUsageInLimitedTrace(t *testing.T) {
	h := startHarness(t, codex.RateLimitsRead{}, nil)
	h.send("turn/started", startedParams())
	if got := h.next(); got.Kind != adapter.Busy {
		t.Fatal(got)
	}
	h.send("thread/tokenUsage/updated", fmt.Sprintf(`{"threadId":%q,"turnId":%q,"tokenUsage":{"last":{"inputTokens":10,"totalTokens":12},"modelContextWindow":1000}}`, threadID, turnID))
	if got := h.next(); got.Kind != adapter.Context || got.Context == nil || got.Context.UsedTokens != 12 {
		t.Fatal(got)
	}
	h.send("error", refusalErrorParams())
	h.send("turn/completed", completedParams("failed", refusedError()))
	got := h.next()
	if got.Kind != adapter.Limited {
		t.Fatal(got)
	}
	want := []string{"turn/started", "thread/tokenUsage/updated", "error", "turn/completed"}
	if len(got.RawFrames) != len(want) {
		t.Fatalf("Limited lost native notifications: got %d frames, want %d: %s", len(got.RawFrames), len(want), got.RawFrames)
	}
	for i, raw := range got.RawFrames {
		var frame struct {
			Method string `json:"method"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Method != want[i] {
			t.Errorf("frame %d: got %s want %s", i, frame.Method, want[i])
		}
	}
}

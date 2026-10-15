package chat

import (
	"testing"
	"time"
)

// The managed sources (claude.stream, opencode.session) follow the existing
// historical rules like any other: an item is historical once its member is
// offline (loss, or a Pause that ends the native session) and stays
// historical after Resume until the new session publishes it again.
func TestManagedRuntimeSourcesFollowTheHistoricalRules(t *testing.T) {
	hub := newRuntimeHub(t)
	at := testEpoch.Add(-time.Minute)
	id := "managed"
	hub.replaceMember(id, true, "s1", true, Member{ID: id, Kind: MemberAgent, Membership: MemberActive})
	request := validAgentStatus(at)
	request.Runtime = runtimeJSON(t, map[string]any{
		"model":        map[string]any{"id": "claude-haiku-4-5-20251001", "effort": nil, "observed_at": at, "source": "claude.stream"},
		"context":      map[string]any{"used_tokens": 44406, "window_tokens": 200000, "observed_at": at, "source": "claude.stream"},
		"session_cost": map[string]any{"usd": 0.0144714, "observed_at": at, "source": "opencode.session"},
	})
	runtime := decodeRuntime(t, publishItems(t, hub, id, "s1", request).Runtime)
	for _, item := range []string{"model", "context", "session_cost"} {
		if runtime[item].(map[string]any)["historical"] != false {
			t.Fatalf("%s is historical while current: %v", item, runtime[item])
		}
	}
	hub.replaceMember(id, false, "", true)
	runtime = decodeRuntime(t, hub.memberProjectionLocked(id).Member.Runtime)
	for _, item := range []string{"model", "context", "session_cost"} {
		if runtime[item].(map[string]any)["historical"] != true || runtime[item].(map[string]any)["source"] == nil {
			t.Fatalf("%s after loss = %v", item, runtime[item])
		}
	}
	hub.replaceMember(id, true, "s2", true)
	resumed := validAgentStatus(testEpoch)
	resumed.Runtime = runtimeJSON(t, map[string]any{"model": map[string]any{"id": "claude-haiku-4-5-20251001", "effort": nil, "observed_at": testEpoch, "source": "claude.stream"}})
	runtime = decodeRuntime(t, publishItems(t, hub, id, "s2", resumed).Runtime)
	if runtime["model"].(map[string]any)["historical"] != false || runtime["context"].(map[string]any)["historical"] != true ||
		runtime["session_cost"].(map[string]any)["historical"] != true {
		t.Fatalf("after resume = %v", runtime)
	}
}

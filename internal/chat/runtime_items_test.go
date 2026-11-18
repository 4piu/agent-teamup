package chat

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func runtimeJSON(t *testing.T, groups map[string]any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(groups)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func modelItem(id string, at time.Time) map[string]any {
	return map[string]any{"id": id, "effort": nil, "observed_at": at, "source": "codex.rollout.turn_context"}
}
func limitItem(id, slot string, at time.Time) map[string]any {
	return map[string]any{"bucket_id": id, "bucket_label": nil, "slot": slot, "kind": "weekly", "window_minutes": 10080, "used_percent": 87, "resets_at": nil, "observed_at": at, "source": "codex.rollout.token_count"}
}
func decodeRuntime(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	return document
}
func publishItems(t *testing.T, hub *liveHub, id, session string, request AgentStatusRequest) CurrentAgentStatus {
	t.Helper()
	prepared, err := prepareAgentStatus(id, request, testEpoch, hub.config)
	if err != nil {
		t.Fatal(err)
	}
	result, err := hub.publishStatus(id, session, prepared)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRuntimeItemsOrderIndependentlyAndKeepSessionBindings(t *testing.T) {
	hub := newRuntimeHub(t)
	at := testEpoch.Add(-time.Hour)
	id := "agent"
	hub.replaceMember(id, true, "s1", true, Member{ID: id, Kind: MemberAgent, Membership: MemberActive})
	request := validAgentStatus(at)
	request.Runtime = runtimeJSON(t, map[string]any{"model": modelItem("first", at), "limits": []any{limitItem("a", "primary", at), limitItem("b", "primary", at)}})
	publishItems(t, hub, id, "s1", request)
	stream, err := hub.register("observer", -1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.unregister(stream)
	// An older activity does not suppress a newer model or a sparse window.
	older := at.Add(-time.Minute)
	request = validAgentStatus(older)
	request.Runtime = runtimeJSON(t, map[string]any{"model": modelItem("second", at.Add(time.Minute)), "limits": []any{limitItem("a", "secondary", at)}})
	status := publishItems(t, hub, id, "s1", request)
	runtime := decodeRuntime(t, status.Runtime)
	if !status.ObservedAt.Equal(at) || runtime["model"].(map[string]any)["id"] != "second" || len(runtime["limits"].([]any)) != 3 {
		t.Fatalf("independent merge: %#v %s", status, status.Runtime)
	}
	_, _ = hub.drain(stream)
	// Identical/older items and null activity make no accepted change or event.
	request.Status = "unknown"
	request.ObservedAt = nil
	publishItems(t, hub, id, "s1", request)
	if events, _ := hub.drain(stream); len(events) != 0 {
		t.Fatalf("unchanged publication emitted %d events", len(events))
	}
	hub.replaceMember(id, true, "s2", true)
	// First item of a new session replaces its history, even with an older time.
	request.Runtime = runtimeJSON(t, map[string]any{"model": modelItem("new-session", older)})
	status = publishItems(t, hub, id, "s2", request)
	runtime = decodeRuntime(t, status.Runtime)
	if model := runtime["model"].(map[string]any); model["id"] != "new-session" || model["historical"] != false {
		t.Fatalf("new model = %v", model)
	}
	for _, raw := range runtime["limits"].([]any) {
		if raw.(map[string]any)["historical"] != true {
			t.Fatal("omitted window rebound to new session")
		}
	}
	if hub.statuses[id].sessionID != "s1" {
		t.Fatal("runtime rebound historical activity")
	}
	// A newer activity alone must not rebind any window either.
	publishItems(t, hub, id, "s2", validAgentStatus(testEpoch))
	projection := hub.memberProjectionLocked(id)
	if projection.Member.Activity.Historical {
		t.Fatal("new activity remained historical")
	}
	for _, raw := range decodeRuntime(t, projection.Member.Runtime)["limits"].([]any) {
		if raw.(map[string]any)["historical"] != true {
			t.Fatal("activity refreshed quota evidence")
		}
	}
	hub.replaceMember(id, false, "", true)
	projection = hub.memberProjectionLocked(id)
	if decodeRuntime(t, projection.Member.Runtime)["model"].(map[string]any)["historical"] != true {
		t.Fatal("offline model is not historical")
	}
	hub.replaceMember(id, false, "", false)
	if hub.statuses[id] != nil || hub.memberProjectionLocked(id).Member.Runtime != nil {
		t.Fatal("dismissed runtime retained")
	}
}

func TestRuntimeMergedBudgetRefusalIsAtomic(t *testing.T) {
	hub := newRuntimeHub(t)
	at := testEpoch
	publishRuntimeHub(t, hub, "history", &at)
	hub.replaceMember("history", false, "", true)
	request := validAgentStatus(at)
	request.Runtime = runtimeJSON(t, map[string]any{"model": modelItem(strings.Repeat("x", 128), at)})
	hub.replaceMember("target", true, "s", true, Member{ID: "target", Kind: MemberAgent, Membership: MemberActive})
	publishItems(t, hub, "target", "s", request)
	before := append([]byte(nil), hub.statuses["target"].canonical...)
	beforeBytes := hub.statusBytes
	stream, _ := hub.register("observer", -1, false)
	defer hub.unregister(stream)
	request = validAgentStatus(at.Add(time.Second))
	request.Status = "busy"
	request.Runtime = runtimeJSON(t, map[string]any{"cwd": map[string]any{"path": strings.Repeat("y", 500), "observed_at": at, "source": "s"}})
	prepared, err := prepareAgentStatus("target", request, testEpoch, hub.config)
	if err != nil {
		t.Fatal(err)
	}
	// The patch fits alone; its merge does not, even after evicting all history.
	hub.config.MaxStatusBytes = len(prepared.canonical)
	if _, err := hub.publishStatus("target", "s", prepared); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("merged overflow = %v", err)
	}
	if hub.statusBytes != beforeBytes || string(hub.statuses["target"].canonical) != string(before) || hub.statuses["history"] == nil {
		t.Fatal("refusal changed activity, runtime, history or accounting")
	}
	if events, _ := hub.drain(stream); len(events) != 0 {
		t.Fatal("refusal emitted events")
	}
}

func TestRuntimeValidationMatchesObservationSchema(t *testing.T) {
	valid := map[string]any{"harness": map[string]any{"id": "codex", "version": nil, "observed_at": testEpoch, "source": "s"}, "model": modelItem(strings.Repeat("界", 128), testEpoch), "context": map[string]any{"used_tokens": 0, "window_tokens": nil, "observed_at": testEpoch, "source": "s"}, "limits": []any{limitItem("bucket", "primary", testEpoch)}, "plan": map[string]any{"name": "pro", "observed_at": testEpoch, "source": "s"}, "credits": map[string]any{"balance": nil, "has_credits": false, "unlimited": nil, "observed_at": testEpoch, "source": "s"}, "session_cost": map[string]any{"usd": 0, "observed_at": testEpoch, "source": "s"}, "cwd": map[string]any{"path": "/work", "observed_at": testEpoch, "source": "s"}, "branch": map[string]any{"name": "main", "observed_at": testEpoch, "source": "s"}}
	data := runtimeJSON(t, valid)
	if _, err := prepareRuntime(data, testEpoch, DefaultAgentEvidenceSkew); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"future":              func(v map[string]any) { v["model"].(map[string]any)["observed_at"] = testEpoch.Add(time.Hour) },
		"zero":                func(v map[string]any) { v["branch"].(map[string]any)["observed_at"] = time.Time{} },
		"long characters":     func(v map[string]any) { v["model"].(map[string]any)["id"] = strings.Repeat("界", 129) },
		"missing nullable":    func(v map[string]any) { delete(v["model"].(map[string]any), "effort") },
		"producer historical": func(v map[string]any) { v["model"].(map[string]any)["historical"] = true },
		"wrong number":        func(v map[string]any) { v["context"].(map[string]any)["used_tokens"] = -1 },
		"wrong source":        func(v map[string]any) { v["plan"].(map[string]any)["source"] = "Native X" },
		"wrong kind":          func(v map[string]any) { v["limits"].([]any)[0].(map[string]any)["kind"] = "five_hour" },
		"too much percent":    func(v map[string]any) { v["limits"].([]any)[0].(map[string]any)["used_percent"] = 101 },
		"duplicate window": func(v map[string]any) {
			v["limits"] = []any{limitItem("b", "p", testEpoch), limitItem("b", "p", testEpoch)}
		},
		"null group":    func(v map[string]any) { v["model"] = nil },
		"unknown group": func(v map[string]any) { v["other"] = map[string]any{} },
	} {
		t.Run(name, func(t *testing.T) {
			copy := decodeRuntime(t, data)
			change(copy)
			if _, err := prepareRuntime(runtimeJSON(t, copy), testEpoch, DefaultAgentEvidenceSkew); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("invalid accepted: %v", err)
			}
		})
	}
}

func TestRuntimeReturnedDocumentsNeverAliasRetainedItems(t *testing.T) {
	hub := newRuntimeHub(t)
	hub.replaceMember("a", true, "s", true, Member{ID: "a", Kind: MemberAgent, Membership: MemberActive})
	request := AgentStatusRequest{Status: "unknown", Runtime: runtimeJSON(t, map[string]any{"model": modelItem("first", testEpoch)})}
	status := publishItems(t, hub, "a", "s", request)
	want := append([]byte(nil), status.Runtime...)
	for i := range status.Runtime {
		status.Runtime[i] = 'x'
	}
	for i := range request.Runtime {
		request.Runtime[i] = 'x'
	}
	if string(hub.statusProjectionLocked("a").Runtime) != string(want) {
		t.Fatal("caller changed retained runtime")
	}
}

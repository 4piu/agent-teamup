package chat

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func s3Item(at time.Time, fields map[string]any) map[string]any {
	fields["observed_at"], fields["source"] = at, "native.hook"
	return fields
}

func TestRuntimeReportDetailsValidation(t *testing.T) {
	valid := runtimeJSON(t, map[string]any{
		"subagents":  s3Item(testEpoch, map[string]any{"running": 0}),
		"compaction": s3Item(testEpoch, map[string]any{"in_progress": nil, "last_finished_at": testEpoch.Add(-time.Hour)}),
		"title":      s3Item(testEpoch, map[string]any{"text": strings.Repeat("界", 256), "kind": nil}),
	})
	if _, err := prepareRuntime(valid, testEpoch, DefaultAgentEvidenceSkew); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"negative count":          func(v map[string]any) { v["subagents"].(map[string]any)["running"] = -1 },
		"fraction count":          func(v map[string]any) { v["subagents"].(map[string]any)["running"] = 1.5 },
		"null count":              func(v map[string]any) { v["subagents"].(map[string]any)["running"] = nil },
		"wrong progress":          func(v map[string]any) { v["compaction"].(map[string]any)["in_progress"] = "false" },
		"wrong finish":            func(v map[string]any) { v["compaction"].(map[string]any)["last_finished_at"] = "yesterday" },
		"missing nullable finish": func(v map[string]any) { delete(v["compaction"].(map[string]any), "last_finished_at") },
		"empty title":             func(v map[string]any) { v["title"].(map[string]any)["text"] = "" },
		"overlong title":          func(v map[string]any) { v["title"].(map[string]any)["text"] = strings.Repeat("界", 257) },
		"unknown origin":          func(v map[string]any) { v["title"].(map[string]any)["kind"] = "goal" },
		"missing origin":          func(v map[string]any) { delete(v["title"].(map[string]any), "kind") },
		"projection field":        func(v map[string]any) { v["title"].(map[string]any)["historical"] = true },
		"future":                  func(v map[string]any) { v["title"].(map[string]any)["observed_at"] = testEpoch.Add(time.Hour) },
		"zero time":               func(v map[string]any) { v["subagents"].(map[string]any)["observed_at"] = time.Time{} },
		"invalid source":          func(v map[string]any) { v["compaction"].(map[string]any)["source"] = "Native Hook" },
		"null item":               func(v map[string]any) { v["title"] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			v := decodeRuntime(t, valid)
			change(v)
			if _, err := prepareRuntime(runtimeJSON(t, v), testEpoch, DefaultAgentEvidenceSkew); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("invalid accepted: %v", err)
			}
		})
	}
	for _, progress := range []any{true, false, nil} {
		v := map[string]any{"compaction": s3Item(testEpoch, map[string]any{"in_progress": progress, "last_finished_at": nil}), "title": s3Item(testEpoch, map[string]any{"text": nil, "kind": nil})}
		if _, err := prepareRuntime(runtimeJSON(t, v), testEpoch, DefaultAgentEvidenceSkew); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuntimeReportDetailsIndependentOrderingHistoryAndRemoval(t *testing.T) {
	hub := newRuntimeHub(t)
	hub.replaceMember("a", true, "s1", true, Member{ID: "a", Kind: MemberAgent, Membership: MemberActive})
	at := testEpoch.Add(-time.Hour)
	request := validAgentStatus(at)
	request.Runtime = runtimeJSON(t, map[string]any{
		"subagents":  s3Item(at, map[string]any{"running": 2}),
		"compaction": s3Item(at, map[string]any{"in_progress": true, "last_finished_at": nil}),
		"title":      s3Item(at, map[string]any{"text": "Original", "kind": "custom"}),
	})
	publishItems(t, hub, "a", "s1", request)
	request = validAgentStatus(at.Add(-time.Minute))
	request.Runtime = runtimeJSON(t, map[string]any{
		"subagents":  s3Item(at.Add(-time.Second), map[string]any{"running": 100}),
		"compaction": s3Item(at, map[string]any{"in_progress": false, "last_finished_at": at}),
		"title":      s3Item(at.Add(time.Second), map[string]any{"text": nil, "kind": nil}),
	})
	result := publishItems(t, hub, "a", "s1", request)
	doc := decodeRuntime(t, result.Runtime)
	if doc["subagents"].(map[string]any)["running"] != float64(2) || doc["compaction"].(map[string]any)["in_progress"] != true || doc["title"].(map[string]any)["text"] != nil || !result.ObservedAt.Equal(at) {
		t.Fatalf("independent merge: %s", result.Runtime)
	}
	stream, _ := hub.register("observer", -1, false)
	defer hub.unregister(stream)
	publishItems(t, hub, "a", "s1", request)
	if events, _ := hub.drain(stream); len(events) != 0 {
		t.Fatal("equal/old items emitted an event")
	}
	hub.replaceMember("a", true, "s2", true)
	request.Runtime = runtimeJSON(t, map[string]any{"subagents": s3Item(at.Add(-time.Minute), map[string]any{"running": 0})})
	result = publishItems(t, hub, "a", "s2", request)
	doc = decodeRuntime(t, result.Runtime)
	if count := doc["subagents"].(map[string]any); count["running"] != float64(0) || count["historical"] != false {
		t.Fatalf("new session count: %v", count)
	}
	for _, key := range []string{"title", "compaction"} {
		if doc[key].(map[string]any)["historical"] != true {
			t.Fatalf("new session rebound omitted %s", key)
		}
	}
	hub.replaceMember("a", false, "", true)
	doc = decodeRuntime(t, hub.memberProjectionLocked("a").Member.Runtime)
	for _, key := range []string{"title", "compaction", "subagents"} {
		if doc[key].(map[string]any)["historical"] != true {
			t.Fatalf("offline %s not historical", key)
		}
	}
}

func TestRuntimeReportDetailsProjectionIncludesNullsWithoutAliasing(t *testing.T) {
	items, err := prepareRuntime(runtimeJSON(t, map[string]any{"model": modelItem("m", testEpoch)}), testEpoch, DefaultAgentEvidenceSkew)
	if err != nil {
		t.Fatal(err)
	}
	doc := decodeRuntime(t, runtimeDocument(items, true, "s"))
	for _, key := range []string{"subagents", "compaction", "title"} {
		value, present := doc[key]
		if !present || value != nil {
			t.Fatalf("missing required null %s: %#v", key, doc)
		}
	}
	patch, err := prepareRuntime(runtimeJSON(t, map[string]any{"title": s3Item(testEpoch, map[string]any{"text": "title", "kind": "generated"})}), testEpoch, DefaultAgentEvidenceSkew)
	if err != nil {
		t.Fatal(err)
	}
	before := string(patch["title"].Data)
	raw := runtimeDocument(patch, false, "")
	for i := range raw {
		raw[i] = 'x'
	}
	if string(patch["title"].Data) != before || !json.Valid(runtimeDocument(patch, false, "")) {
		t.Fatal("projection aliases retained item")
	}
}

func TestRuntimeReportDetailsMergedBudgetRefusalIsAtomic(t *testing.T) {
	hub := newRuntimeHub(t)
	hub.replaceMember("a", true, "s", true, Member{ID: "a", Kind: MemberAgent, Membership: MemberActive})
	request := validAgentStatus(testEpoch)
	request.Runtime = runtimeJSON(t, map[string]any{"title": s3Item(testEpoch, map[string]any{"text": strings.Repeat("界", 256), "kind": "custom"})})
	publishItems(t, hub, "a", "s", request)
	before, beforeBytes := string(hub.statuses["a"].canonical), hub.statusBytes
	stream, _ := hub.register("observer", -1, false)
	defer hub.unregister(stream)
	request.Status = "busy"
	later := testEpoch.Add(time.Second)
	request.ObservedAt = &later
	request.Runtime = runtimeJSON(t, map[string]any{
		"subagents":  s3Item(testEpoch, map[string]any{"running": 0}),
		"compaction": s3Item(testEpoch, map[string]any{"in_progress": false, "last_finished_at": testEpoch}),
	})
	prepared, err := prepareAgentStatus("a", request, testEpoch, hub.config)
	if err != nil {
		t.Fatal(err)
	}
	hub.config.MaxStatusBytes = len(prepared.canonical)
	if _, err := hub.publishStatus("a", "s", prepared); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("overflow: %v", err)
	}
	if string(hub.statuses["a"].canonical) != before || hub.statusBytes != beforeBytes {
		t.Fatal("refusal mutated retained items or budget")
	}
	if events, _ := hub.drain(stream); len(events) != 0 {
		t.Fatal("refusal emitted an event")
	}
}

package codex

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestRolloutCompactionCompletionIsSparseAndNativeDated(t *testing.T) {
	fixture := newRolloutFixture(t)
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(context.Background(), patch) }
	modelAt := fixture.runtimeRecord("turn_context", `{"model":"gpt-x"}`)
	fixture.record("task_started", "root", "")
	activityAt := fixture.record("task_complete", "root", "")
	completedAt := fixture.runtimeRecord("compacted", `{"message":"private summary","replacement_history":[{"text":"private body"}]}`)
	expectActivity(t, fixture.poll(), "idle", &activityAt)
	cache := runtimeWireCache(t, wire)
	if cache.Compaction == nil || cache.Compaction.InProgress == nil || *cache.Compaction.InProgress || cache.Compaction.LastFinishedAt == nil || !cache.Compaction.LastFinishedAt.Equal(completedAt) || !cache.Compaction.ObservedAt.Equal(completedAt) || cache.Compaction.Source != "codex.rollout.compacted" {
		t.Fatalf("completion = %+v", cache.Compaction)
	}
	if cache.Model == nil || !cache.Model.ObservedAt.Equal(modelAt) || cache.Title != nil || cache.Subagents != nil {
		t.Fatalf("completion changed other items: %+v", cache)
	}
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" && (strings.Contains(request.Body, "private summary") || strings.Contains(request.Body, "private body") || strings.Contains(request.Body, "replacement_history")) {
			t.Fatal("compaction history escaped into status")
		}
	}
	// A later scan of older/equal completions cannot re-date the retained item.
	before := runtimeWirePublications(wire)
	for _, at := range []time.Time{completedAt, completedAt.Add(-time.Hour)} {
		fixture.append(fmt.Sprintf(`{"timestamp":%q,"type":"compacted","payload":{}}`+"\n", at.Format(time.RFC3339Nano)))
	}
	fixture.poll()
	if runtimeWirePublications(wire) != before || !runtimeWireCache(t, wire).Compaction.ObservedAt.Equal(completedAt) {
		t.Fatal("old completion refreshed evidence")
	}
	// Token/context observations, goals and communication records are not starts,
	// session titles or a complete running-child count.
	fixture.runtimeRecord("event_msg", `{"type":"token_count","info":{"last_token_usage":{"total_tokens":1}}}`)
	fixture.runtimeRecord("event_msg", `{"type":"thread_goal_updated","goal":{"objective":"not a title"}}`)
	fixture.runtimeRecord("inter_agent_communication_metadata", `{"trigger_turn":true}`)
	fixture.poll()
	cache = runtimeWireCache(t, wire)
	if cache.Compaction == nil || *cache.Compaction.InProgress || !cache.Compaction.ObservedAt.Equal(completedAt) || cache.Title != nil || cache.Subagents != nil {
		t.Fatal("inferred unsupported telemetry")
	}
	newerAt := fixture.runtimeRecord("compacted", `{}`)
	fixture.poll()
	if !runtimeWireCache(t, wire).Compaction.ObservedAt.Equal(newerAt) {
		t.Fatal("later completion not published")
	}
}

func TestRolloutCompactionPartialMalformedAndBoundedLoss(t *testing.T) {
	t.Run("partial then complete", func(t *testing.T) {
		fixture := newRolloutFixture(t)
		var cache connectorchat.RuntimePatch
		fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { cache, _ = cache.Merge(patch); return nil }
		fixture.record("task_started", "root", "")
		fixture.record("task_complete", "root", "")
		fixture.poll()
		line := `{"timestamp":"2026-10-05T00:00:01Z","type":"compacted","payload":{"replacement_history":[]}}`
		fixture.append(line[:len(line)-1])
		expectActivity(t, fixture.poll(), "idle", nil)
		if cache.Compaction != nil {
			t.Fatal("partial line published")
		}
		fixture.append(line[len(line)-1:] + "\n")
		expectActivity(t, fixture.poll(), "idle", nil)
		if cache.Compaction == nil {
			t.Fatal("completed line not published")
		}
	})
	t.Run("malformed", func(t *testing.T) {
		for _, line := range []string{
			`{"timestamp":"2026-10-05T00:00:01Z","type":"compacted","payload":`,
			`{"timestamp":"not-a-date","type":"compacted","payload":{}}`,
			`{"type":"compacted","payload":{}}`,
			`{"timestamp":"2026-10-05T00:00:01Z","type":"compacted","payload":null}`,
			`{"timestamp":"2026-10-05T00:00:01Z","type":"compacted","payload":[]}`,
		} {
			patch, err := parseRolloutRuntime([]byte(line))
			if err == nil || !patch.Empty() {
				t.Fatalf("malformed completion: %s / %+v / %v", line, patch, err)
			}
		}
		patch, err := parseRolloutRuntime([]byte(`{"type":"response_item","payload":{"type":"message","text":"compacted"}}`))
		if err != nil || !patch.Empty() {
			t.Fatal("message content treated as completion")
		}
		fixture := newRolloutFixture(t)
		var cache connectorchat.RuntimePatch
		warnings := 0
		fixture.observer.runtimeError = func(error) { warnings++ }
		fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { cache, _ = cache.Merge(patch); return nil }
		fixture.record("task_started", "root", "")
		fixture.record("task_complete", "root", "")
		fixture.poll()
		fixture.append(`{"timestamp":"bad","type":"compacted","payload":{}}` + "\n")
		expectActivity(t, fixture.poll(), "idle", nil)
		if cache.Compaction != nil || warnings != 1 {
			t.Fatal("malformed compaction changed runtime or lacked diagnostic")
		}
		fixture.record("task_started", "next", "")
		expectActivity(t, fixture.poll(), "busy", nil)
	})
	for _, oversized := range []bool{false, true} {
		t.Run(fmt.Sprintf("bounded-loss-%v", oversized), func(t *testing.T) {
			fixture := newRolloutFixture(t)
			var cache connectorchat.RuntimePatch
			fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { cache, _ = cache.Merge(patch); return nil }
			if oversized {
				fixture.runtimeRecord("compacted", `{"message":"`+strings.Repeat("x", 2*rolloutMaxLineBytes)+`"}`)
			} else {
				fixture.runtimeRecord("compacted", `{}`)
				fixture.append(strings.Repeat(`{"type":"response_item"}`+"\n", rolloutTailWindow/10))
			}
			fixture.record("task_started", "root", "")
			ended := fixture.record("task_complete", "root", "")
			expectActivity(t, fixture.poll(), "idle", &ended)
			if cache.Compaction != nil {
				t.Fatal("out-of-bound completion manufactured")
			}
			if fixture.observer.read > rolloutTailWindow || fixture.observer.headerRead > rolloutMaxLineBytes+1 {
				t.Fatal("compaction introduced an unbounded scan")
			}
			// A later complete in-window record still makes progress.
			fixture.runtimeRecord("compacted", `{}`)
			fixture.poll()
			if cache.Compaction == nil {
				t.Fatal("bounded loss prevented later completion")
			}
		})
	}
}

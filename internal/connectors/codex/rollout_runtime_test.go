package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func (fixture *rolloutFixture) runtimeRecord(kind, payload string) time.Time {
	fixture.ordinal++
	at := fixture.now.Add(time.Duration(fixture.ordinal) * time.Millisecond)
	fixture.append(fmt.Sprintf(`{"timestamp":%q,"type":%q,"payload":%s}`+"\n", at.Format(time.RFC3339Nano), kind, payload))
	return at
}

func runtimeWireCache(t *testing.T, wire *roomtest.Wire) connectorchat.RuntimePatch {
	t.Helper()
	var latest connectorchat.RuntimePatch
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" {
			var document struct {
				Runtime connectorchat.RuntimePatch `json:"runtime"`
			}
			if err := json.Unmarshal([]byte(request.Body), &document); err != nil {
				t.Fatal(err)
			}
			latest = document.Runtime
		}
	}
	return latest
}

func runtimeWirePublications(wire *roomtest.Wire) int {
	count := 0
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" {
			count++
		}
	}
	return count
}

func TestRolloutRuntimeCoalescesEachScanIntoOnePublication(t *testing.T) {
	fixture := newRolloutFixture(t)
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(context.Background(), patch) }
	metadataAt := fixture.runtimeRecord("session_meta", `{"cli_version":"0.162.1","git":{"branch":"main"}}`)
	var last time.Time
	for i := 1; i <= 300; i++ {
		last = fixture.runtimeRecord("event_msg", fmt.Sprintf(`{"type":"token_count","info":{"last_token_usage":{"total_tokens":%d},"model_context_window":1000},"rate_limits":{"limit_id":"codex","primary":{"used_percent":%d,"window_minutes":10080}}}`, i, i%100))
	}
	before := runtimeWirePublications(wire)
	fixture.poll()
	if got := runtimeWirePublications(wire) - before; got != 1 {
		t.Fatalf("startup scan published %d status requests, want one", got)
	}
	cache := runtimeWireCache(t, wire)
	if cache.Context == nil || cache.Context.UsedTokens != 300 || !cache.Context.ObservedAt.Equal(last) || len(cache.Limits) != 1 || cache.Limits[0].UsedPercent != 0 || !cache.Limits[0].ObservedAt.Equal(last) || cache.Harness == nil || !cache.Harness.ObservedAt.Equal(metadataAt) {
		t.Fatalf("coalesced observations = %+v", cache)
	}
	// A follow scan coalesces too, and an equal-time item keeps the first value.
	modelAt := fixture.runtimeRecord("turn_context", `{"model":"latest","effort":"high"}`)
	fixture.append(fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"model":"equal ignored"}}`+"\n", modelAt.Format(time.RFC3339Nano)))
	fixture.runtimeRecord("event_msg", `{"type":"token_count","info":{"last_token_usage":{"total_tokens":301}}}`)
	before = runtimeWirePublications(wire)
	fixture.poll()
	if got := runtimeWirePublications(wire) - before; got != 1 {
		t.Fatalf("follow scan published %d status requests, want one", got)
	}
	cache = runtimeWireCache(t, wire)
	if cache.Model == nil || cache.Model.ID != "latest" || cache.Context.UsedTokens != 301 || !cache.Limits[0].ObservedAt.Equal(last) {
		t.Fatalf("follow coalescing lost ordering or sparse items: %+v", cache)
	}
	fixture.poll()
	if got := runtimeWirePublications(wire) - before; got != 1 || !fixture.observer.runtimePending.Empty() || fixture.observer.runtimeOverflow {
		t.Fatal("empty poll republished or retained a producer batch")
	}
}

func TestRolloutRuntimeHeaderBeyondTailAndSparseFollow(t *testing.T) {
	fixture := newRolloutFixture(t)
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(context.Background(), patch) }
	metadataAt := fixture.runtimeRecord("session_meta", `{"cli_version":"0.162.1","cwd":"/initial","git":{"branch":"main"}}`)
	fixture.append(strings.Repeat(`{"type":"response_item","payload":{"text":"irrelevant content"}}`+"\n", rolloutTailWindow/40))
	modelAt := fixture.runtimeRecord("turn_context", `{"model":"gpt-x","effort":"high","cwd":"/turn"}`)
	tokenAt := fixture.runtimeRecord("event_msg", `{"type":"token_count","info":{"last_token_usage":{"total_tokens":40},"total_token_usage":{"total_tokens":999999},"model_context_window":100},"rate_limits":{"limit_id":"codex","limit_name":"Main","primary":{"used_percent":87,"window_minutes":10080,"resets_at":1792368000},"secondary":null,"plan_type":"pro","credits":{"balance":"0","has_credits":false,"unlimited":true}}}`)
	fixture.record("task_started", "root", "")
	ended := fixture.record("task_complete", "root", "")
	expectActivity(t, fixture.poll(), "idle", &ended)
	cache := runtimeWireCache(t, wire)
	if cache.Harness == nil || *cache.Harness.Version != "0.162.1" || !cache.Harness.ObservedAt.Equal(metadataAt) || cache.Branch == nil || cache.Branch.Name != "main" || !cache.Branch.ObservedAt.Equal(metadataAt) || cache.Cwd == nil || cache.Cwd.Path != "/turn" || !cache.Cwd.ObservedAt.Equal(modelAt) {
		t.Fatalf("header/turn runtime = %+v", cache)
	}
	if cache.Model == nil || cache.Model.ID != "gpt-x" || *cache.Model.Effort != "high" || cache.Context == nil || cache.Context.UsedTokens != 40 || *cache.Context.WindowTokens != 100 || !cache.Context.ObservedAt.Equal(tokenAt) {
		t.Fatalf("model/context = %+v", cache)
	}
	if len(cache.Limits) != 1 || cache.Limits[0].Kind != "weekly" || cache.Limits[0].Slot != "primary" || cache.Limits[0].ResetsAt.Unix() != 1792368000 || cache.Plan.Name != "pro" || *cache.Credits.Balance != "0" {
		t.Fatalf("headroom = %+v", cache)
	}
	if fixture.observer.headerRead > rolloutMaxLineBytes+1 || fixture.observer.read > rolloutTailWindow {
		t.Fatalf("unbounded header/tail read: %d/%d", fixture.observer.headerRead, fixture.observer.read)
	}
	beforeHeader := fixture.observer.headerRead
	// A null primary leaves it alone; secondary's duration—not its name—sets kind.
	secondaryAt := fixture.runtimeRecord("event_msg", `{"type":"token_count","rate_limits":{"limit_id":"codex","primary":null,"secondary":{"used_percent":5,"window_minutes":300,"resets_at":null}}}`)
	fixture.runtimeRecord("event_msg", `{"type":"token_count","rate_limits":{"limit_id":"other","primary":{"used_percent":9,"window_minutes":10080,"resets_at":null}}}`)
	cwdAt := fixture.runtimeRecord("turn_context", `{"cwd":"/cwd-only"}`)
	fixture.poll()
	cache = runtimeWireCache(t, wire)
	if len(cache.Limits) != 3 || cache.Limits[0].Kind != "weekly" || !cache.Limits[0].ObservedAt.Equal(tokenAt) || cache.Limits[1].Kind != "five_hour" || !cache.Limits[1].ObservedAt.Equal(secondaryAt) || cache.Cwd.Path != "/cwd-only" || !cache.Cwd.ObservedAt.Equal(cwdAt) || !cache.Branch.ObservedAt.Equal(metadataAt) || !cache.Model.ObservedAt.Equal(modelAt) {
		t.Fatalf("sparse follow redated another item: %+v", cache)
	}
	if fixture.observer.headerRead != beforeHeader {
		t.Fatal("follow reread the header")
	}
}

func TestRolloutRuntimePlanAndCreditsAreIndependentInEitherOrder(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			fixture := newRolloutFixture(t)
			wire := newCodexWire()
			room := testSharedCodexRoom(t, wire, nil)
			fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(context.Background(), patch) }
			payloads := []string{`{"type":"token_count","rate_limits":{"plan_type":"pro"}}`, `{"type":"token_count","rate_limits":{"credits":{"balance":"7","has_credits":true,"unlimited":null}}}`}
			if reverse {
				payloads[0], payloads[1] = payloads[1], payloads[0]
			}
			first := fixture.runtimeRecord("event_msg", payloads[0])
			fixture.poll()
			second := fixture.runtimeRecord("event_msg", payloads[1])
			fixture.poll()
			cache := runtimeWireCache(t, wire)
			planAt, creditsAt := first, second
			if reverse {
				planAt, creditsAt = second, first
			}
			if cache.Plan == nil || cache.Plan.Name != "pro" || !cache.Plan.ObservedAt.Equal(planAt) || cache.Credits == nil || *cache.Credits.Balance != "7" || !cache.Credits.ObservedAt.Equal(creditsAt) {
				t.Fatalf("independent account metadata = %+v", cache)
			}
			fixture.runtimeRecord("event_msg", `{"type":"token_count","rate_limits":{"plan_type":null,"credits":null,"primary":null,"secondary":null}}`)
			fixture.runtimeRecord("event_msg", `{"type":"token_count","rate_limits":{"credits":{}}}`)
			fixture.poll()
			cache = runtimeWireCache(t, wire)
			if !cache.Plan.ObservedAt.Equal(planAt) || !cache.Credits.ObservedAt.Equal(creditsAt) || *cache.Credits.Balance != "7" {
				t.Fatal("missing/null account metadata cleared or redated an item")
			}
		})
	}
}

func TestRolloutMalformedTelemetryNeverInvalidatesLifecycle(t *testing.T) {
	fixture := newRolloutFixture(t)
	warnings := 0
	fixture.observer.publishRuntime = func(connectorchat.RuntimePatch) error { return nil }
	fixture.observer.runtimeError = func(error) { warnings++ }
	fixture.record("task_started", "first", "")
	fixture.record("task_complete", "first", "")
	fixture.poll()
	for _, payload := range []string{
		`{"type":"token_count","info":{"last_token_usage":{"total_tokens":"not a number"}}}`,
		`{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":101,"window_minutes":10080}}}`,
		`{"model":12,"cwd":"/work"}`,
		`{"type":"token_count","turn_id":12,"info":{"last_token_usage":{"total_tokens":"task_started"}}}`,
	} {
		kind := "event_msg"
		if strings.Contains(payload, `"model"`) {
			kind = "turn_context"
		}
		fixture.runtimeRecord(kind, payload)
		expectActivity(t, fixture.poll(), "idle", nil)
	}
	if warnings != 4 {
		t.Fatalf("malformed telemetry was not reported: %d", warnings)
	}
	fixture.append(`{"type":"event_msg","payload":{"type":"token_count","bad":"task_started","info":` + "\n")
	expectActivity(t, fixture.poll(), "idle", nil)
	fixture.record("task_started", "next", "")
	expectActivity(t, fixture.poll(), "busy", nil)
	fixture.record("task_complete", "next", "")
	expectActivity(t, fixture.poll(), "idle", nil)
}

func TestRolloutRuntimeOversizedHeaderIsBoundedAndDoesNotBlockRouting(t *testing.T) {
	fixture := newRolloutFixture(t)
	count := 0
	fixture.observer.publishRuntime = func(connectorchat.RuntimePatch) error { count++; return nil }
	fixture.runtimeRecord("session_meta", `{"cli_version":"0.162.1","cwd":"`+strings.Repeat("x", 2*rolloutMaxLineBytes)+`"}`)
	fixture.record("task_started", "root", "")
	fixture.record("task_complete", "root", "")
	expectActivity(t, fixture.poll(), "idle", nil)
	if fixture.observer.headerRead > rolloutMaxLineBytes+1 || count != 0 {
		t.Fatalf("oversized header buffered or published: bytes=%d count=%d", fixture.observer.headerRead, count)
	}
}

func TestRolloutRuntimeHeaderRescansOnTruncationNotReaderStall(t *testing.T) {
	fixture := newRolloutFixture(t)
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(context.Background(), patch) }
	fixture.runtimeRecord("session_meta", `{"cli_version":"old","cwd":"/initial"}`)
	fixture.poll()
	before := fixture.observer.headerRead
	junk := strings.Repeat(`{"type":"response_item"}`+"\n", rolloutTailWindow/10)
	fixture.append(junk)
	fixture.poll()
	if fixture.observer.headerRead != before {
		t.Fatal("reader stall reread unchanged metadata")
	}
	// Same inode, still larger than the tail, but smaller than the old offset.
	header := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"cli_version":"new","cwd":"/replacement"}}`+"\n", fixture.now.Add(time.Second).Format(time.RFC3339Nano))
	if err := os.WriteFile(fixture.path, []byte(header+junk[:len(junk)/2]), 0600); err != nil {
		t.Fatal(err)
	}
	fixture.poll()
	cache := runtimeWireCache(t, wire)
	if fixture.observer.headerRead <= before || cache.Harness == nil || *cache.Harness.Version != "new" || cache.Cwd.Path != "/replacement" {
		t.Fatalf("truncated header not observed: %+v", cache)
	}
}

func TestRolloutRuntimeOldEqualAndUnknownContextWindow(t *testing.T) {
	fixture := newRolloutFixture(t)
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(context.Background(), patch) }
	at := fixture.runtimeRecord("turn_context", `{"model":"new","effort":null}`)
	fixture.poll()
	fixture.append(fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"model":"ignored","effort":"high"}}`+"\n", at.Format(time.RFC3339Nano)))
	fixture.runtimeRecord("event_msg", `{"type":"token_count","info":{"last_token_usage":{"total_tokens":13},"model_context_window":null}}`)
	fixture.poll()
	cache := runtimeWireCache(t, wire)
	if cache.Model.ID != "new" || !cache.Model.ObservedAt.Equal(at) || cache.Context.UsedTokens != 13 || cache.Context.WindowTokens != nil {
		t.Fatalf("old/equal/context = %+v", cache)
	}
}

func TestRolloutRuntimeBudgetRefusesWholePatchAndKeepsActivity(t *testing.T) {
	fixture := newRolloutFixture(t)
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	fixture.runtimeRecord("turn_context", `{"model":"retained"}`)
	fixture.observer.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(context.Background(), patch) }
	fixture.poll()
	before := runtimeWirePublications(wire)
	refused := 0
	fixture.observer.runtimeError = func(err error) {
		if errors.Is(err, localroom.ErrRuntimeBudget) {
			refused++
		} else {
			t.Error(err)
		}
	}
	for i := 0; i < 400; i++ {
		fixture.runtimeRecord("event_msg", fmt.Sprintf(`{"type":"token_count","rate_limits":{"limit_id":"bucket-%04d","primary":{"used_percent":1,"window_minutes":10080,"resets_at":null}}}`, i))
	}
	fixture.record("task_started", "root", "")
	fixture.record("task_complete", "root", "")
	expectActivity(t, fixture.poll(), "idle", nil)
	if refused != 1 || runtimeWirePublications(wire) != before {
		t.Fatalf("overflow must refuse one whole scan without a PUT: refused=%d requests=%d", refused, runtimeWirePublications(wire)-before)
	}
	cache := runtimeWireCache(t, wire)
	if len(cache.Limits) != 0 || cache.Model == nil || cache.Model.ID != "retained" || !fixture.observer.runtimePending.Empty() || fixture.observer.runtimeOverflow {
		t.Fatalf("overflow changed retained cache or leaked its batch: %+v", cache)
	}
	fixture.runtimeRecord("event_msg", `{"type":"token_count","info":{"last_token_usage":{"total_tokens":7}}}`)
	fixture.poll()
	cache = runtimeWireCache(t, wire)
	if cache.Context == nil || cache.Context.UsedTokens != 7 || cache.Model.ID != "retained" || runtimeWirePublications(wire) != before+1 {
		t.Fatal("overflow prevented the next poll from publishing")
	}
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" && len(request.Body) > 64<<10 {
			t.Fatal("status request exceeded public bound")
		}
	}
}

package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// statusRecorder answers status PUTs and keeps their bodies.
type statusRecorder struct {
	mu     sync.Mutex
	bodies []string
	fail   bool
}

func (recorder *statusRecorder) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(request.Body)
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
		recorder.bodies = append(recorder.bodies, string(body))
		if recorder.fail {
			return nil, errors.New("connection refused")
		}
		return responseWith(http.StatusOK, `{}`), nil
	})}
}

func (recorder *statusRecorder) last(t *testing.T) map[string]any {
	t.Helper()
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if len(recorder.bodies) == 0 {
		t.Fatal("nothing was published")
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(recorder.bodies[len(recorder.bodies)-1]), &document); err != nil {
		t.Fatal(err)
	}
	return document
}

var runtimeObserved = time.Date(2026, 10, 11, 23, 0, 0, 0, time.UTC)

func runtimeModel(id string, at time.Time) *connectorchat.RuntimeModel {
	return &connectorchat.RuntimeModel{ID: id, ObservedAt: at, Source: "codex.rollout.turn_context"}
}

// A runtime patch is cached and published with activity, at its original
// time; a producer's later mutation cannot change the cache.
func TestUpdateRuntimeCachesAndPublishes(t *testing.T) {
	recorder := &statusRecorder{}
	room := testRoom(recorder.client())
	patch := connectorchat.RuntimePatch{Model: runtimeModel("gpt-x", runtimeObserved)}
	if err := room.UpdateRuntime(context.Background(), patch); err != nil {
		t.Fatal(err)
	}
	patch.Model.ID = "mutated"
	document := recorder.last(t)
	runtime, _ := document["runtime"].(map[string]any)
	model, _ := runtime["model"].(map[string]any)
	if document["status"] != "unknown" || model["id"] != "gpt-x" || model["observed_at"] != "2026-10-11T23:00:00Z" || model["historical"] != nil {
		t.Fatalf("published = %v", document)
	}
	if body := string(room.statusBody()); !strings.Contains(body, `"gpt-x"`) || strings.Contains(body, "mutated") {
		t.Fatalf("cache changed after producer mutation: %s", body)
	}
	// An older or equal observation changes nothing and publishes nothing.
	count := len(recorder.bodies)
	if err := room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Model: runtimeModel("older", runtimeObserved)}); err != nil {
		t.Fatal(err)
	}
	if len(recorder.bodies) != count {
		t.Fatal("an unchanged cache was republished")
	}
}

// A patch whose merged cache would not fit beside the largest legal activity
// is refused whole, and a maximal activity still fits beside a full cache.
func TestUpdateRuntimeBudget(t *testing.T) {
	recorder := &statusRecorder{}
	room := testRoom(recorder.client())
	var windows []connectorchat.RuntimeLimitWindow
	for i := 0; ; i++ {
		window := connectorchat.RuntimeLimitWindow{BucketID: fmt.Sprintf("bucket-%04d", i), Slot: "primary", Kind: "weekly",
			WindowMinutes: 10080, UsedPercent: 1, ObservedAt: runtimeObserved, Source: "codex.rollout.token_count"}
		candidate := append(append([]connectorchat.RuntimeLimitWindow(nil), windows...), window)
		if encoded, _ := json.Marshal(connectorchat.RuntimePatch{Limits: candidate}); len(encoded) > runtimeBudget {
			break
		}
		windows = candidate
	}
	if err := room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Limits: windows}); err != nil {
		t.Fatalf("a cache that fits was refused: %v", err)
	}
	before := string(room.statusBody())
	over := connectorchat.RuntimePatch{
		Model:  runtimeModel("gpt-x", runtimeObserved),
		Limits: []connectorchat.RuntimeLimitWindow{{BucketID: "bucket-overflow", Slot: "primary", Kind: "weekly", WindowMinutes: 10080, ObservedAt: runtimeObserved, Source: "s"}},
	}
	if err := room.UpdateRuntime(context.Background(), over); !errors.Is(err, ErrRuntimeBudget) {
		t.Fatalf("an overflowing patch = %v", err)
	}
	if after := string(room.statusBody()); after != before {
		t.Fatal("a refused patch changed the cache")
	}
	retry := runtimeObserved.Add(time.Hour)
	maximal := AgentStatus{Status: "unavailable", ObservedAt: &retry, Reason: &connectorchat.Reason{
		Code: strings.Repeat("x", 64), Summary: strings.Repeat("\x01", 1024), RetryAt: &retry}}
	if err := room.UpdateStatus(context.Background(), maximal); err != nil {
		t.Fatal(err)
	}
	if body := room.statusBody(); len(body) > maxStatusRequestBytes {
		t.Fatalf("a maximal activity beside a full cache is %d bytes, over %d", len(body), maxStatusRequestBytes)
	}
}

// Once accepted, items stay cached when the publication fails, so the next
// heartbeat carries them; the transport error is still returned.
func TestUpdateRuntimeKeepsItemsWhenThePublicationFails(t *testing.T) {
	recorder := &statusRecorder{fail: true}
	room := testRoom(recorder.client())
	if err := room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Model: runtimeModel("gpt-x", runtimeObserved)}); err == nil {
		t.Fatal("a failed publication returned no error")
	}
	if !strings.Contains(string(room.statusBody()), `"gpt-x"`) {
		t.Fatal("an accepted item was dropped after a failed publication")
	}
	if err := room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Model: &connectorchat.RuntimeModel{ID: "x", Source: "s"}}); err == nil {
		t.Fatal("an invalid item was accepted")
	}
}

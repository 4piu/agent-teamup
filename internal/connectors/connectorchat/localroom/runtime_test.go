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

func TestWakeLogDiagnosticPublishesSeparatelyFromActivity(t *testing.T) {
	recorder := &statusRecorder{}
	room := testRoom(recorder.client())
	before := room.status.Status
	if err := room.UpdateWakeLogDiagnostic(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	body := string(room.statusBody())
	if room.status.Status != before || !strings.Contains(body, `"wake_log_diagnostic":{"unavailable":true`) {
		t.Fatalf("diagnostic changed activity or was absent: status=%s body=%s", room.status.Status, body)
	}
	if err := room.UpdateWakeLogDiagnostic(context.Background(), false); err != nil || !strings.Contains(string(room.statusBody()), `"unavailable":false`) {
		t.Fatalf("diagnostic recovery was not published: %v %s", err, room.statusBody())
	}
}

// A definite server rejection restores the previous cache, so a rejected
// future observation cannot suppress later valid ones.
func TestRejectedRuntimeRestoresThePreviousCache(t *testing.T) {
	now := time.Now().UTC()
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		body, _ := io.ReadAll(request.Body)
		var document struct {
			Runtime connectorchat.RuntimePatch `json:"runtime"`
		}
		_ = json.Unmarshal(body, &document)
		if document.Runtime.Model != nil && document.Runtime.Model.ObservedAt.After(now.Add(time.Minute)) {
			return responseWith(http.StatusBadRequest, `{"error":{"code":"invalid_request","message":"observation is too far in the future"}}`), nil
		}
		return responseWith(http.StatusOK, `{}`), nil
	})}
	room := testRoom(client)
	if err := room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Model: runtimeModel("rejected-future", now.Add(24*time.Hour))}); err == nil {
		t.Fatal("a rejected publication returned no error")
	}
	if strings.Contains(string(room.statusBody()), "rejected-future") {
		t.Fatal("a rejected observation stayed cached")
	}
	if err := room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Model: runtimeModel("valid-current", now)}); err != nil || calls != 2 ||
		!strings.Contains(string(room.statusBody()), "valid-current") {
		t.Fatalf("a valid observation after a rejection: err=%v calls=%d body=%s", err, calls, room.statusBody())
	}
}

// Concurrent independent updates: one carries an item the server rejects on
// every request. The other must publish on its own and never inherit it.
func TestConcurrentUpdateNeverInheritsARejectedItem(t *testing.T) {
	now := time.Now().UTC()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(request.Body)
		entered <- struct{}{}
		<-release
		if strings.Contains(string(body), "rejected-future") {
			return responseWith(http.StatusBadRequest, `{"error":{"code":"invalid_request","message":"observation is too far in the future"}}`), nil
		}
		return responseWith(http.StatusOK, `{}`), nil
	})}
	room := testRoom(client)
	results := make(chan error, 2)
	go func() {
		results <- room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Model: runtimeModel("rejected-future", now.Add(24*time.Hour))})
	}()
	<-entered
	go func() {
		results <- room.UpdateRuntime(context.Background(), connectorchat.RuntimePatch{Branch: &connectorchat.RuntimeBranch{Name: "main", ObservedAt: now, Source: "codex.rollout.session_meta"}})
	}()
	close(release)
	var failures int
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			failures++
		}
	}
	body := string(room.statusBody())
	if failures != 1 || strings.Contains(body, "rejected-future") || !strings.Contains(body, `"main"`) {
		t.Fatalf("failures=%d body=%s", failures, body)
	}
}

// The reserved activity covers the largest status this room's own validation
// accepts; a change to those limits must change the reserve too.
func TestActivityReserveMatchesValidation(t *testing.T) {
	retry := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", -(23*3600+59*60)))
	largest := AgentStatus{Status: "unavailable", ObservedAt: &retry, Reason: &connectorchat.Reason{
		Code: strings.Repeat("x", 64), Summary: strings.Repeat("\x01", 1024), RetryAt: &retry}}
	if err := largest.validate(); err != nil {
		t.Fatalf("the reserve's largest activity is no longer valid: %v", err)
	}
	for name, status := range map[string]AgentStatus{
		"longer code":    {Status: "unavailable", Reason: &connectorchat.Reason{Code: strings.Repeat("x", 65), Summary: "s"}},
		"longer summary": {Status: "unavailable", Reason: &connectorchat.Reason{Code: "x", Summary: strings.Repeat("\x01", 1025)}},
	} {
		if status.validate() == nil {
			t.Errorf("%s is now valid, so the activity reserve undercounts", name)
		}
	}
	room := testRoom(&http.Client{})
	room.status = largest
	room.options.NativeSupport = connectorchat.NativeSupport{Start: true, Queue: true, Steer: true, Interrupt: true}
	if body := room.statusBody(); len(body) > maxActivityBytes() {
		t.Fatalf("largest activity body %d exceeds the reserve %d", len(body), maxActivityBytes())
	}
}

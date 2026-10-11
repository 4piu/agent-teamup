package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInstructionUpdatesCoalesceToChangedMarker(t *testing.T) {
	o, r, wire, _ := ownerWithRoom(t)
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`)) // the initial context
	changed := func() bool {
		t.Helper()
		return ownerCall(t, o, "chat.instruction_updates", json.RawMessage(`{}`)).(map[string]any)["changed"] == true
	}
	pending := func() []instruction {
		o.mu.Lock()
		defer o.mu.Unlock()
		return append([]instruction(nil), o.pendingInstructions...)
	}
	for revision := int64(2); revision <= 50; revision++ {
		wire.mu.Lock()
		wire.instructions = []instruction{{ChannelID: "chn_00000000000000000000000040", Text: "replacement", Revision: revision}}
		wire.mu.Unlock()
		if err := r.refreshContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !changed() {
		t.Fatal("instruction revisions did not set the changed marker")
	}
	if changed() {
		t.Fatal("instruction changed marker was not consumed")
	}
	if pending := pending(); len(pending) != 1 || pending[0].Revision != 50 {
		t.Fatalf("unread revisions were not coalesced to current settings: %+v", pending)
	}
	wire.mu.Lock()
	wire.instructions = nil
	wire.mu.Unlock()
	if err := r.refreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !changed() {
		t.Fatal("instruction removal did not set the changed marker")
	}
	if pending := pending(); len(pending) != 1 || !pending[0].Removed {
		t.Fatalf("removal did not replace the pending revision: %+v", pending)
	}
}

func TestCopilotStatusMethodAndReactiveFreshness(t *testing.T) {
	room := statusTestRoom(t)
	at := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	if err := room.observeNativeSignal(context.Background(), "working", "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	fresh := fixtureOf(t, room).lastStatus(t)
	support := fresh["native_support"].(map[string]any)
	if support["queue"] != true || support["steer"] != false || fresh["status"] != "busy" || fresh["methods"] != nil {
		t.Fatalf("fresh status = %#v", fresh)
	}
	room.mu.Lock()
	room.status = nativeStatus{availability: "available", workState: "working", observedAt: at}
	room.mu.Unlock()
	if busy := room.agentStatus(at.Add(time.Second)); busy.Status != "busy" || busy.ObservedAt == nil || !busy.ObservedAt.Equal(at) {
		t.Fatalf("fresh observation = %+v", busy)
	}
	if stale := room.agentStatus(at.Add(roomStatusFreshness)); stale.Status != "unknown" || stale.ObservedAt != nil {
		t.Fatalf("stale status = %+v", stale)
	}
	for _, mapping := range []struct{ errorType, reason string }{
		{errorType: "authentication", reason: "authentication_required"},
		{errorType: "authorization", reason: "authorization_required"},
		{errorType: "quota", reason: "quota_exhausted"},
		{errorType: "rate_limit", reason: "rate_limited"},
	} {
		errorType, reason := mapping.errorType, mapping.reason
		if err := room.observeNativeSignal(context.Background(), "error", errorType, at.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		room.mu.Lock()
		got := room.status.reasonCode
		room.mu.Unlock()
		if got != reason {
			t.Fatalf("%s reason = %q, want %q", errorType, got, reason)
		}
	}
	room.mu.Lock()
	errorEvidence := room.status.observedAt
	room.mu.Unlock()
	if err := room.observeNativeSignal(context.Background(), "idle", "", at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	retained := room.status
	room.mu.Unlock()
	if retained.availability != "unavailable" || retained.reasonCode != "rate_limited" || retained.workState != "idle" || !retained.observedAt.Equal(errorEvidence) {
		t.Fatalf("idle cleared unavailable evidence: %+v", retained)
	}
	if err := room.observeNativeSignal(context.Background(), "working", "", at.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	recovered := room.status
	room.mu.Unlock()
	if recovered.availability != "available" || recovered.reasonCode != "" || recovered.workState != "working" {
		t.Fatalf("healthy turn did not clear unavailable evidence: %+v", recovered)
	}
}

// statusTransport answers nothing itself: the room fixture serves the
// snapshot, agent status and session close.
type statusTransport struct{}

func (statusTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(bytes.NewBufferString(`{"error":{"code":"not_found"}}`)), Header: make(http.Header)}, nil
}

func statusTestRoom(t *testing.T) *copilotRoom {
	t.Helper()
	return newTransportRoom(t, statusTransport{}, sharedRoomOptions{})
}

// observeExpiring records a busy observation that expires after ttl and
// wakes the decay worker, as a signal would. A real signal cannot be
// backdated: an observation older than the current one is ignored.
func observeExpiring(room *copilotRoom, ttl time.Duration) {
	room.mu.Lock()
	room.status = nativeStatus{availability: "available", workState: "working", observedAt: time.Now().UTC().Add(ttl - roomStatusFreshness)}
	room.mu.Unlock()
	select {
	case room.statusWake <- struct{}{}:
	default:
	}
}

// waitStatus waits until the room has published a status of want.
func waitStatus(t *testing.T, room *copilotRoom, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for fixtureOf(t, room).lastStatus(t)["status"] != want {
		if time.Now().After(deadline) {
			t.Fatalf("status %q was not published: last %#v", want, fixtureOf(t, room).lastStatus(t))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCopilotStatusDecayIsKeptAcrossAFailedPublishAndReattach(t *testing.T) {
	transport := statusTransport{}
	room := statusTestRoom(t)
	observeExpiring(room, 300*time.Millisecond)
	if err := room.UpdateStatus(context.Background(), room.agentStatus(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, room, "busy")
	// The observation expires while the server is unreachable.
	setRoomTransport(t, room, ownerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/session/agent-status" {
			return nil, errors.New("server unreachable")
		}
		return transport.RoundTrip(r)
	}))
	waitStatus(t, room, "unknown")
	// The server returns; the dormant loop reattaches and republishes.
	fixture := fixtureOf(t, room)
	setRoomTransport(t, room, transport)
	published := fixture.statusCount()
	waitFor(t, "reattachment", func() bool { return room.Connected() && fixture.statusCount() > published })
	if last := fixture.lastStatus(t); last["status"] != "unknown" {
		t.Fatalf("reattach republished an expired observation: %#v", last)
	}
}

func TestCopilotFreshSignalIsPublishedAfterARacingDecay(t *testing.T) {
	transport := statusTransport{}
	room := statusTestRoom(t)
	decaying, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	setRoomTransport(t, room, ownerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/session/agent-status" {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"status":"unknown"`) {
				select {
				case <-decaying:
				default:
					close(decaying)
				}
				<-release
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		return transport.RoundTrip(r)
	}))
	observeExpiring(room, 50*time.Millisecond)
	select {
	case <-decaying:
	case <-time.After(5 * time.Second):
		t.Fatal("the observation did not decay")
	}
	signalled := make(chan error, 1)
	go func() { signalled <- room.observeNativeSignal(context.Background(), "working", "", time.Now().UTC()) }()
	select {
	case err := <-signalled:
		t.Fatalf("a fresh signal published while the decay was publishing: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	once.Do(func() { close(release) })
	if err := <-signalled; err != nil {
		t.Fatal(err)
	}
	if last := fixtureOf(t, room).lastStatus(t); last["status"] != "busy" {
		t.Fatalf("the decay overwrote the fresh signal: %#v", last)
	}
}

func TestCopilotBackgroundOperationsArePassive(t *testing.T) {
	for _, method := range []string{"chat.onboard", "session.signal"} {
		if !passiveBridgeOperation(method) {
			t.Errorf("%s is not passive", method)
		}
	}
	for _, method := range []string{"chat.status", "chat.send", "chat.history", "chat.inbox", "chat.acknowledge", "chat.instructions", "chat.leave"} {
		if passiveBridgeOperation(method) {
			t.Errorf("tool %s is passive", method)
		}
	}
}

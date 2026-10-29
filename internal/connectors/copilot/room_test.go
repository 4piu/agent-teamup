package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
	if later := room.agentStatus(at.Add(time.Hour)); later.Status != "busy" || later.ObservedAt == nil || !later.ObservedAt.Equal(at) {
		t.Fatalf("an old observation expired: %+v", later)
	}
	room.mu.Lock()
	room.status = nativeStatus{availability: "available", workState: "working"}
	room.mu.Unlock()
	if none := room.agentStatus(at); none.Status != "unknown" || none.ObservedAt != nil {
		t.Fatalf("status without an observation = %+v", none)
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

// The last observation, busy or unavailable with its reason, stays current:
// an ordinary status transport failure retains it without requesting attach.
func TestCopilotLastObservationIsKeptAcrossAFailedPublishWithoutReattach(t *testing.T) {
	transport := statusTransport{}
	room := statusTestRoom(t)
	if err := room.observeNativeSignal(context.Background(), "working", "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, room, "busy")
	fixture := fixtureOf(t, room)
	bootstraps := fixture.bootstrapCount()
	generation := room.SessionGeneration()
	setRoomTransport(t, room, ownerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/session/agent-status" {
			return nil, errors.New("server unreachable")
		}
		return transport.RoundTrip(r)
	}))
	observed := time.Now().UTC()
	if err := room.observeNativeSignal(context.Background(), "error", "quota", observed); err == nil {
		t.Fatal("publish reached an unreachable server")
	}
	retained := room.agentStatus(time.Now().UTC())
	if retained.Status != "unavailable" || retained.Reason == nil || retained.Reason.Code != "quota_exhausted" || retained.ObservedAt == nil || !retained.ObservedAt.Equal(observed) {
		t.Fatalf("failed publish lost the last observation: %+v", retained)
	}
	setRoomTransport(t, room, transport)
	if err := room.UpdateStatus(context.Background(), retained); err != nil {
		t.Fatal(err)
	}
	if !room.Connected() || room.SessionGeneration() != generation || fixture.bootstrapCount() != bootstraps {
		t.Fatal("ordinary status transport failure requested a new attachment")
	}
	last := fixture.lastStatus(t)
	reason, _ := last["reason"].(map[string]any)
	if last["status"] != "unavailable" || reason["code"] != "quota_exhausted" || last["observed_at"] == nil {
		t.Fatalf("successful publish did not preserve the last observation: %#v", last)
	}
}

// An observation older than the current one never replaces it.
func TestCopilotOlderSignalDoesNotReplaceNewerObservation(t *testing.T) {
	room := statusTestRoom(t)
	newer := time.Now().UTC()
	if err := room.observeNativeSignal(context.Background(), "working", "", newer); err != nil {
		t.Fatal(err)
	}
	if err := room.observeNativeSignal(context.Background(), "idle", "", newer.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if last := fixtureOf(t, room).lastStatus(t); last["status"] != "busy" {
		t.Fatalf("an older signal replaced a newer observation: %#v", last)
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

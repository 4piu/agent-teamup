package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
	"strings"
	"testing"
)

func TestCopilotRoomPolicyCommitsAfterOutputAndRetainsConcurrentEdit(t *testing.T) {
	o, r, wire, _ := ownerWithRoom(t)
	policy := testRoomPolicy(1, "first policy")
	policy.RoomID = r.CurrentRoomInstructions().RoomID
	wire.mu.Lock()
	wire.policy = policy
	wire.mu.Unlock()
	frame := Frame{ID: "policy", Method: "chat.status", Payload: json.RawMessage(`{}`)}
	failure := errors.New("fixture writer failed")
	if err := writePolicyResponse(context.Background(), frame, o.dispatch, func(Frame) error { return failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if r.PendingRoomInstructions() == nil || o.roomPolicy.pending == nil {
		t.Fatal("failed output drained policy")
	}
	var shown string
	if err := writePolicyResponse(context.Background(), frame, o.dispatch, func(value Frame) error {
		if value.Error != nil {
			t.Fatal(value.Error)
		}
		if err := json.Unmarshal(value.Payload, &shown); err != nil {
			t.Fatal(err)
		}
		newer := testRoomPolicy(2, "newer edit")
		newer.RoomID = policy.RoomID
		wire.mu.Lock()
		wire.policy = newer
		wire.mu.Unlock()
		_, err := r.ReadRoomInstructions(context.Background())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shown, "first policy") || !strings.Contains(shown, "higher-priority") {
		t.Fatal(shown)
	}
	pending := r.PendingRoomInstructions()
	if pending == nil || pending.Instructions.Revision != 2 {
		t.Fatal("concurrent edit drained")
	}
	next := ownerCall(t, o, "chat.status", json.RawMessage(`{}`)).(string)
	if !strings.Contains(next, "newer edit") {
		t.Fatal(next)
	}
	if again := ownerCall(t, o, "chat.status", json.RawMessage(`{}`)).(string); strings.Contains(again, "newer edit") {
		t.Fatal("repeated", again)
	}
}

func TestCopilotJoinPresentsReturnedPolicyWholeWithoutPolicyRead(t *testing.T) {
	o, room, wire, _ := ownerWithRoom(t)
	policy := testRoomPolicy(7, strings.Repeat("<&>é", 3000))
	policy.RoomID = room.CurrentRoomInstructions().RoomID
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: room.Attachment().MemberID, AuthorityEpoch: 1, RoomInstructions: policy}, nil
	}
	old := copilotProjectSettings
	copilotProjectSettings = func(context.Context, string) (settings.Settings, error) {
		p := settings.Defaults()
		p.MaxToolResultBytes = 8192
		p.MaxMessageBytes = 1024
		p.LandMessageBytes = 512
		p.MaxMessageAttachments = 1
		return p, nil
	}
	t.Cleanup(func() { copilotProjectSettings = old })
	value := ownerCall(t, o, "chat.join", json.RawMessage(`{"idempotency_key":"join-policy"}`)).(map[string]any)
	if value["room_instructions"] != policy || value["guidance"] == nil {
		t.Fatal("join lost whole policy", value)
	}
	wire.mu.Lock()
	defer wire.mu.Unlock()
	if wire.policyReads != 0 {
		t.Fatal("join issued policy GET")
	}
}

func TestCopilotExplicitRoomReadIsOneWholeGETWithoutChannels(t *testing.T) {
	o, r, wire, _ := ownerWithRoom(t)
	policy := testRoomPolicy(8, strings.Repeat("whole <&> é ", 3000))
	policy.RoomID = r.CurrentRoomInstructions().RoomID
	wire.mu.Lock()
	wire.policy = policy
	before := wire.calls
	wire.mu.Unlock()
	old := copilotProjectSettings
	copilotProjectSettings = func(context.Context, string) (settings.Settings, error) {
		p := settings.Defaults()
		p.MaxToolResultBytes = 8192
		p.MaxMessageBytes = 1024
		p.LandMessageBytes = 512
		p.MaxMessageAttachments = 1
		return p, nil
	}
	t.Cleanup(func() { copilotProjectSettings = old })
	text := ownerCall(t, o, "chat.instructions", json.RawMessage(`{"room":true}`)).(string)
	if !strings.Contains(text, policy.Text) || !strings.Contains(text, "oversized result") || strings.Contains(text, "Channel instruction updates") {
		t.Fatal("room read is not whole/room-only")
	}
	wire.mu.Lock()
	reads, calls := wire.policyReads, wire.calls
	wire.mu.Unlock()
	if reads != 1 || calls-before != 1 {
		t.Fatalf("explicit room read made extra calls: reads=%d total=%d", reads, calls-before)
	}
	if r.PendingRoomInstructions() != nil {
		t.Fatal("explicit body not consumed")
	}
	o.mu.Lock()
	channels := len(o.pendingInstructions)
	o.mu.Unlock()
	if channels != 1 {
		t.Fatal("room read drained channel context")
	}
	for _, raw := range []string{`{"room":true,"channel_id":""}`, `{"room":true,"revision":null}`, `{"room":null}`} {
		if _, err := o.dispatch(context.Background(), "chat.instructions", json.RawMessage(raw)); err == nil {
			t.Fatal("invalid selector accepted", raw)
		}
	}
}

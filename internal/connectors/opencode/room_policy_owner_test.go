package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"strings"
	"testing"
)

type policyOwnedRoom struct {
	*ownerRoom
	*policyTestSource
}

func TestOpenCodeRoomPolicyOutputFailureReplacementAndManagedOnboard(t *testing.T) {
	o, _ := newOwnerFixture(t, true)
	source := &policyTestSource{}
	source.set(testRoomPolicy(1, "initial policy"), 1)
	room := &policyOwnedRoom{newOwnerRoom("mem_00000000000000000000000004", initialInstructions), source}
	o.factory = func(context.Context, context.Context) (ownedRoom, error) { return room, nil }
	frame := bridgeFrame{ID: "policy", Method: "chat.status", Payload: json.RawMessage(`{}`)}
	failed := errors.New("output failed")
	if err := writePolicyResponse(context.Background(), frame, o.dispatch, func(bridgeFrame) error { return failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if source.PendingRoomInstructions() == nil {
		t.Fatal("output failure drained policy")
	}
	var text string
	if err := writePolicyResponse(context.Background(), frame, o.dispatch, func(value bridgeFrame) error {
		if value.Error != nil {
			t.Fatal(value.Error)
		}
		if err := json.Unmarshal(value.Payload, &text); err != nil {
			t.Fatal(err)
		}
		source.set(testRoomPolicy(2, "newest policy"), 1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "initial policy") {
		t.Fatal(text)
	}
	if source.PendingRoomInstructions() == nil {
		t.Fatal("concurrent update drained")
	}
	bridge := &managedBridge{room: room}
	value, err := bridge.dispatch(context.Background(), "chat.onboard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	shown := value.(map[string]any)
	if shown["room_instructions"].(*connectorchat.RoomInstructions).Text != "newest policy" || shown["guidance"] == nil {
		t.Fatal(shown)
	}
	if source.PendingRoomInstructions() != nil {
		t.Fatal("managed initial output not consumed")
	}
}

func TestOpenCodeJoinReturnedPolicyAndOtherOutcomes(t *testing.T) {
	for _, outcome := range []localroom.JoinOutcome{localroom.JoinEnrolled, localroom.JoinManagedOwned, localroom.JoinDismissed} {
		o, f := newOwnerFixture(t, false)
		policy := testRoomPolicy(3, strings.Repeat("\"é", 10000))
		o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
			f.mu.Lock()
			f.enrolled = true
			f.mu.Unlock()
			return localroom.JoinResult{Outcome: outcome, MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1, RoomInstructions: policy}, nil
		}
		value, err := o.dispatch(context.Background(), "chat.join", json.RawMessage(`{"idempotency_key":"join-policy"}`))
		if err != nil {
			t.Fatal(err)
		}
		got := value.(map[string]any)
		if outcome == localroom.JoinEnrolled {
			if got["room_instructions"] != policy || got["guidance"] == nil {
				t.Fatal(got)
			}
		} else if got["room_instructions"] != (*connectorchat.RoomInstructions)(nil) || got["guidance"] != nil {
			t.Fatal("policy on nonjoin", got)
		}
	}
}

func TestOpenCodeExplicitRoomReadDoesNotPresentPendingChannels(t *testing.T) {
	o, _ := newOwnerFixture(t, true)
	source := &policyTestSource{}
	source.set(testRoomPolicy(9, "only room guidance"), 1)
	room := &policyOwnedRoom{newOwnerRoom("mem_00000000000000000000000004", initialInstructions), source}
	o.factory = func(context.Context, context.Context) (ownedRoom, error) { return room, nil }
	value, err := o.dispatch(context.Background(), "chat.read_instructions", json.RawMessage(`{"room":true}`))
	if err != nil {
		t.Fatal(err)
	}
	text := value.(string)
	if !strings.Contains(text, "only room guidance") || strings.Contains(text, "Channel instruction updates") {
		t.Fatal(text)
	}
	if source.reads != 1 || source.PendingRoomInstructions() != nil {
		t.Fatal("read/consume mismatch")
	}
	o.mu.Lock()
	channels := len(o.presentation.pendingList())
	o.mu.Unlock()
	if channels != 1 {
		t.Fatal("room read drained channel context")
	}
}

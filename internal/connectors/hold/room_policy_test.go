package hold

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func seedHoldPolicyWire(wire *roomtest.Wire, role, roomID, handle, member string) {
	policy := connectorchat.RoomInstructions{RoomID: roomID}
	bootstrap, _ := json.Marshal(map[string]any{"session_handle": handle, "session": map[string]string{"id": "ses_fixture"}, "member": map[string]any{"id": member, "authority_epoch": 1}, "channel_ids": []string{}, "instructions": []any{}, "room_instructions": policy})
	snapshot, _ := json.Marshal(map[string]any{"members": []any{}, "channels": []any{}, "through_sequence": 1, "room_instructions": policy})
	wire.Set(role, "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201, Body: string(bootstrap)})
	wire.Set(role, "GET", "/v1/snapshot", roomtest.Reply{Status: 200, Body: string(snapshot)})
}

type holdPolicyWakeFixture struct {
	*holdFakeRoom
	paused   bool
	activity string
}

func (r *holdPolicyWakeFixture) WaitRoomInstructionsChange(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (r *holdPolicyWakeFixture) IsCurrentRoomInstructions(p *connectorchat.PresentedRoomInstructions) bool {
	return p != nil && r.pendingPolicy != nil && p.SessionGeneration == r.generation && p.Instructions.Equal(r.pendingPolicy.Instructions)
}
func (r *holdPolicyWakeFixture) Snapshot(ctx context.Context) (map[string]any, error) {
	if !connectorchat.IsPassive(ctx) {
		return nil, context.Canceled
	}
	return map[string]any{"members": []any{map[string]any{"id": r.member, "authority_epoch": r.Attachment().AuthorityEpoch, "kind": "agent", "membership": "active", "presence": "online", "delivery_paused": r.paused, "activity": map[string]any{"status": r.activity, "historical": false, "observed_at": "2026-10-16T07:00:00Z"}}}}, nil
}
func TestHoldRoomPolicyIdleHintUsesOneNativeCallAndDoesNotConsume(t *testing.T) {
	r := &holdPolicyWakeFixture{holdFakeRoom: newHoldFakeRoom(), activity: "idle"}
	r.policy = holdTestPolicy(1, "secret policy body")
	r.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: r.policy.Clone(), SessionGeneration: 1}
	stream := &managedStream{pending: make(map[uint64]chan managedFrame)}
	calls := 0
	stream.encode = func(frame managedFrame) error {
		calls++
		if frame.Kind != "delivery_request" || strings.Contains(frame.Text, "secret policy body") || !strings.Contains(frame.Text, `{"room":true}`) {
			t.Errorf("bad hint %+v", frame)
		}
		go stream.resolve(managedFrame{ID: frame.ID, InputID: frame.InputID, Outcome: "succeeded", Code: "native_message_queued"})
		return nil
	}
	pump := newManagedWakePump(r, stream, map[string]ManagedMethod{"start": {MethodID: "fixture/start", NativeAction: "start", ResponseKind: "queued"}}, "fixture", "idle")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	pump.submitPolicy(ctx, r, r.pendingPolicy.Clone())
	if calls != 1 || r.pendingPolicy == nil {
		t.Fatal("hint not submitted or consumed policy")
	}
	r.paused = true
	pump.submitPolicy(ctx, r, r.pendingPolicy.Clone())
	r.paused = false
	pump.activity = "busy"
	pump.submitPolicy(ctx, r, r.pendingPolicy.Clone())
	pump.activity = "idle"
	stale := r.pendingPolicy.Clone()
	stale.SessionGeneration = 2
	pump.submitPolicy(ctx, r, stale)
	if calls != 1 {
		t.Fatalf("paused/busy/stale hint submitted: %d", calls)
	}
}

func holdTestPolicy(revision int64, text string) *connectorchat.RoomInstructions {
	role, stamp := "operator", time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	return &connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000000", Text: text, Revision: revision, AuthorRole: &role, UpdatedAt: &stamp}
}

func TestHoldRoomPolicyCoalescesAcrossBorrowsAndClear(t *testing.T) {
	room := newHoldFakeRoom()
	room.policy = holdTestPolicy(1, "first room policy")
	room.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone(), SessionGeneration: 1}
	owner := &holdOwner{}
	owner.presentation.capture(room)
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: func(s string) (int, error) { return len(s), nil }}
	base, _ := receiptResult(map[string]bool{"ok": true}, p)
	encoded, err := owner.present(base)
	if err != nil || !strings.Contains(string(encoded), "first room policy") || owner.presentation.pendingRoomPolicy != nil {
		t.Fatalf("first=%s %v", encoded, err)
	}
	// A fresh borrow still has its initial body pending; the owner's known
	// revision prevents repeated injection on every foreground tool call.
	owner.presentation.capture(room)
	encoded, err = owner.present(base)
	if err != nil || strings.Contains(string(encoded), "first room policy") {
		t.Fatalf("repeated=%s %v", encoded, err)
	}
	room.policy = holdTestPolicy(2, "")
	room.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone(), SessionGeneration: 2}
	owner.presentation.capture(room)
	encoded, err = owner.present(base)
	if err != nil || !strings.Contains(string(encoded), `\"revision\":2`) || owner.presentation.pendingRoomPolicy != nil {
		t.Fatalf("clear=%s %v", encoded, err)
	}
}

func TestHoldRoomPolicyWithheldAndFailedOutputRemainPending(t *testing.T) {
	owner := &holdOwner{}
	policy := holdTestPolicy(3, strings.Repeat("x", 65536))
	owner.presentation.captureRoomPolicy(policy, nil)
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: func(s string) (int, error) { return len(s), nil }}
	base, _ := receiptResult(map[string]bool{"ok": true}, p)
	encoded, err := owner.present(base)
	if err != nil || owner.presentation.pendingRoomPolicy == nil || strings.Contains(string(encoded), policy.Text) {
		t.Fatalf("withheld=%v", err)
	}
	selected := owner.presentation.pendingRoomPolicy.Clone()
	policy = holdTestPolicy(4, "newer")
	owner.presentation.captureRoomPolicy(policy, nil)
	owner.presentation.consumeRoomPolicy(selected)
	if owner.presentation.pendingRoomPolicy.Instructions.Revision != 4 {
		t.Fatal("old output consumed newer policy")
	}
	p.EncodedSize = func(string) (int, error) { return -1, nil }
	base.presentation = p
	if _, err := owner.present(base); err == nil || owner.presentation.pendingRoomPolicy == nil {
		t.Fatal("failed output consumed policy")
	}
}

func TestHoldRoomPolicyPresentationAlsoConsumesCurrentRoomSignal(t *testing.T) {
	r := newHoldFakeRoom()
	r.policy = holdTestPolicy(1, "already presented whole policy")
	r.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: r.policy.Clone(), SessionGeneration: 1}
	var cache holdPresentation
	cache.capture(r)
	cache.consumeRoomPolicy(cache.pendingRoomPolicy.Clone())
	if cache.pendingRoomPolicy != nil || r.PendingRoomInstructions() != nil {
		t.Fatal("owner presentation left the current room's idle-hint signal pending")
	}
	r.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: r.policy.Clone(), SessionGeneration: 2}
	cache.capture(r)
	if cache.pendingRoomPolicy != nil {
		t.Fatal("ordinary borrow repeated an already presented revision")
	}
	r.policy = holdTestPolicy(2, "next update")
	r.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: r.policy.Clone(), SessionGeneration: 2}
	cache.capture(r)
	old := cache.pendingRoomPolicy.Clone()
	r.pendingPolicy.SessionGeneration = 3
	cache.capture(r)
	cache.consumeRoomPolicy(old)
	if cache.pendingRoomPolicy == nil || r.PendingRoomInstructions() == nil {
		t.Fatal("a stale session's output consumed the replacement's signal")
	}
	cache.consumeRoomPolicy(cache.pendingRoomPolicy.Clone())
	if cache.pendingRoomPolicy != nil || r.PendingRoomInstructions() != nil {
		t.Fatal("replacement's actual presentation did not consume its signal")
	}
}

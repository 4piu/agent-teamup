package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestCopilotOwnerReplacementKeepsPinUntilFreshJoin(t *testing.T) {
	o := ownerFixture(t)
	first, _, _ := ownerRoom(o.ctx)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return first, nil }
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	old := *o.pins.Pin()
	first.markFenced(nil)
	o.mu.Lock()
	o.retireLocked(a)
	o.mu.Unlock()
	ownerAwait(t, a.done)
	fresh := connectorchat.PinnedMember{MemberID: "mem_0000000000000000000000000c", AuthorityEpoch: 1}
	builds := 0
	o.factory = func(_, life context.Context) (*copilotRoom, error) {
		builds++
		if pin := connectorchat.PinnedMemberFromContext(life); pin == nil || *pin != *o.pins.Pin() {
			t.Fatal("replacement lost inherited pin")
		}
		r, _, _ := ownerRoom(life)
		r.attachment.MemberID = fresh.MemberID
		return r, nil
	}
	if _, err := o.borrow(context.Background()); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replacement adopted M2: %v", err)
	}
	if _, err := o.borrow(context.Background()); !errors.Is(err, connectorchat.ErrPinConflict) || builds != 1 {
		t.Fatalf("permanent refusal retried: %v", err)
	}
	if *o.pins.Pin() != old {
		t.Fatal("replacement erased M1 pin")
	}
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: fresh.MemberID, AuthorityEpoch: 1, Replayed: true}, nil
	}
	if _, err := o.join(context.Background(), json.RawMessage(`{"idempotency_key":"old-key"}`)); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replay changed pin: %v", err)
	}
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: fresh.MemberID, AuthorityEpoch: 1}, nil
	}
	if _, err := o.join(context.Background(), json.RawMessage(`{"idempotency_key":"fresh-key"}`)); err != nil {
		t.Fatal(err)
	}
	if *o.pins.Pin() != fresh {
		t.Fatal("fresh join failed to select M2")
	}
}

func TestSharedHoldOwnerReplacementKeepsPinUntilFreshJoin(t *testing.T) {
	o, f := newHoldFixture(t, true, false)
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	old := *o.pins.Pin()
	a.room.(*holdFakeRoom).fenceWith(nil)
	o.mu.Lock()
	o.retireLocked(a)
	o.mu.Unlock()
	ownerAwait(t, a.done)
	fresh := connectorchat.PinnedMember{MemberID: "mem_0000000000000000000000000g", AuthorityEpoch: 1}
	f.next = func() *holdFakeRoom { r := newHoldFakeRoom(""); r.member = fresh.MemberID; return r }
	if _, err := o.borrow(context.Background()); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replacement adopted M2: %v", err)
	}
	if *o.pins.Pin() != old {
		t.Fatal("replacement erased M1 pin")
	}
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: fresh.MemberID, AuthorityEpoch: 1, Replayed: true}, nil
	}
	if _, err := o.join(context.Background(), json.RawMessage(`{"idempotency_key":"old-key"}`)); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replay changed pin: %v", err)
	}
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: fresh.MemberID, AuthorityEpoch: 1}, nil
	}
	if _, err := o.join(context.Background(), json.RawMessage(`{"idempotency_key":"fresh-key"}`)); err != nil {
		t.Fatal(err)
	}
	if *o.pins.Pin() != fresh {
		t.Fatal("fresh join failed to select M2")
	}
}

package hold

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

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

func ownerAwait(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("bounded owner wait did not complete")
	}
}

package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestOpenCodeRejectsInvalidLeaveBeforeAttaching(t *testing.T) {
	o, f := newOwnerFixture(t, false)
	for _, raw := range []string{`{}`, `null`, `{"idempotency_key":""}`, `{"idempotency_key":"leave","extra":true}`, `{"idempotency_key":"leave"} {}`} {
		if _, err := o.dispatch(context.Background(), "chat.leave", []byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.builds != 0 {
		t.Fatalf("invalid leave built %d rooms", f.builds)
	}
}

func TestOpenCodeReportsPinBeforeToolResultAndOnlyFreshJoinClearsRefusal(t *testing.T) {
	o, _ := newOwnerFixture(t, true)
	var reported []bool
	o.onPin = func(pin connectorchat.PinnedMember, fresh bool) error {
		if err := pin.Validate(); err != nil {
			return err
		}
		reported = append(reported, fresh)
		return nil
	}
	if _, err := ownerText(t, o, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	if len(reported) == 0 || reported[0] {
		t.Fatalf("first attach report = %v", reported)
	}
	pin := *o.pins.Pin()
	o.mu.Lock()
	a := o.active
	o.retireLocked(a)
	o.refusal = connectorchat.ErrPinConflict
	o.refusalUntil = time.Time{}
	o.mu.Unlock()
	waitFor(t, "retirement", func() bool {
		select {
		case <-a.done:
			return true
		default:
			return false
		}
	})
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: pin.MemberID, AuthorityEpoch: pin.AuthorityEpoch, Replayed: true}, nil
	}
	if _, err := o.join(context.Background(), json.RawMessage(`{"idempotency_key":"replay"}`)); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	refusal := o.refusal
	o.mu.Unlock()
	if refusal == nil || reported[len(reported)-1] {
		t.Fatalf("replay cleared refusal or claimed fresh: %v %v", refusal, reported)
	}
}

func TestOpenCodeOwnerReplacementKeepsPinUntilFreshJoin(t *testing.T) {
	o, f := newOwnerFixture(t, true)
	if _, err := ownerText(t, o, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	old := *o.pins.Pin()
	room := f.room(0)
	room.fenceWith(nil)
	waitFor(t, "old attachment retirement", func() bool { o.mu.Lock(); defer o.mu.Unlock(); return o.active == nil && o.nativeReadyLocked() })
	fresh := connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000008", AuthorityEpoch: 1}
	f.nextRoom = func() *ownerRoom { return newOwnerRoom(fresh.MemberID, initialInstructions) }
	if _, err := o.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`)); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replacement adopted M2: %v", err)
	}
	if *o.pins.Pin() != old {
		t.Fatal("replacement erased M1 pin")
	}
	builds := f.buildCount()
	if _, err := o.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`)); !errors.Is(err, connectorchat.ErrPinConflict) || f.buildCount() != builds {
		t.Fatalf("permanent refusal retried: %v", err)
	}
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: fresh.MemberID, AuthorityEpoch: 1, Replayed: true}, nil
	}
	if _, err := ownerCall(t, o, "chat.join", `{"idempotency_key":"old-key"}`); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replay changed pin: %v", err)
	}
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: fresh.MemberID, AuthorityEpoch: 1}, nil
	}
	if _, err := ownerCall(t, o, "chat.join", `{"idempotency_key":"fresh-key"}`); err != nil {
		t.Fatal(err)
	}
	if *o.pins.Pin() != fresh {
		t.Fatal("fresh join failed to select M2")
	}
}

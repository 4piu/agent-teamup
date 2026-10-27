package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestReplayedJoinCannotOriginatePin(t *testing.T) {
	owner, _ := NewPinOwner(nil)
	pin := PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 1}
	if changed, err := owner.ApplyJoin(pin, true); changed || err != nil || owner.Pin() != nil {
		t.Fatalf("replay originated pin: changed=%v err=%v pin=%+v", changed, err, owner.Pin())
	}
	child := WithPinOwner(context.Background(), owner)
	if err := ObservePinnedAttachment(child, pin); err != nil {
		t.Fatal(err)
	}
	refreshed := RefreshPinContext(child)
	if got := PinnedMemberFromContext(refreshed); got == nil || *got != pin {
		t.Fatalf("refresh=%+v", got)
	}
}

func TestOwnerContextSurvivesReplacementAndFreshJoinFencesOldFrames(t *testing.T) {
	old := PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 2}
	fresh := PinnedMember{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1}
	owner, _ := NewPinOwner(nil)
	first := WithPinOwner(context.Background(), owner)
	if got := PinnedMemberFromContext(first); got != nil {
		t.Fatal("invented initial pin")
	}
	if err := ObservePinnedAttachment(first, old); err != nil {
		t.Fatal(err)
	}
	replacement := WithPinOwner(context.Background(), owner)
	if got := PinnedMemberFromContext(replacement); got == nil || *got != old {
		t.Fatalf("replacement lost incarnation: %+v", got)
	}
	if _, err := owner.ApplyJoin(fresh, true); !errors.Is(err, ErrPinConflict) {
		t.Fatalf("replayed join selected replacement: %v", err)
	}
	if _, err := owner.ApplyJoin(fresh, false); err != nil {
		t.Fatal(err)
	}
	if err := ObservePinnedAttachment(replacement, old); err != nil {
		t.Fatal(err)
	}
	if *owner.Pin() != fresh {
		t.Fatal("late status undid fresh join")
	}
	next := WithPinOwner(context.Background(), owner)
	pin := PinnedMemberFromContext(next)
	pin.AuthorityEpoch = 99
	if owner.Pin().AuthorityEpoch != 1 {
		t.Fatal("child mutated host pin")
	}
}

func TestPinOwnerSurvivesReplacementAndRejectsReplayedIncarnationChanges(t *testing.T) {
	old := PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 1}
	fresh := PinnedMember{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1}
	owner, err := NewPinOwner(&old)
	if err != nil {
		t.Fatal(err)
	}
	first, hello := owner.NextChild()
	if *hello != old {
		t.Fatalf("first hello=%+v", hello)
	}
	hello.MemberID = fresh.MemberID
	if *owner.Pin() != old {
		t.Fatal("hello mutated owner pin")
	}
	second, hello := owner.NextChild()
	if second == first || *hello != old {
		t.Fatalf("replacement lost pin: generation=%d hello=%+v", second, hello)
	}
	if changed, err := owner.Observe(second, &fresh, false); !errors.Is(err, ErrPinConflict) || changed {
		t.Fatalf("reattach/replayed join changed pin: changed=%v err=%v", changed, err)
	}
	if changed, err := owner.Observe(second, &fresh, true); err != nil || !changed {
		t.Fatalf("fresh explicit join: changed=%v err=%v", changed, err)
	}
	if changed, err := owner.Observe(first, &old, true); err != nil || changed || *owner.Pin() != fresh {
		t.Fatalf("late child status replaced fresh pin: changed=%v err=%v", changed, err)
	}
	if _, err := owner.Observe(second, nil, false); err != nil || *owner.Pin() != fresh {
		t.Fatal("unjoined ready erased pin")
	}
}

func TestPinOwnerInitialAttachmentAndMemberAreValidated(t *testing.T) {
	owner, err := NewPinOwner(nil)
	if err != nil {
		t.Fatal(err)
	}
	generation, hello := owner.NextChild()
	if hello != nil {
		t.Fatalf("initial hello fabricated pin: %+v", hello)
	}
	pin := PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 3}
	if changed, err := owner.Observe(generation, &pin, false); err != nil || !changed {
		t.Fatalf("first attach: changed=%v err=%v", changed, err)
	}
	if changed, err := owner.Observe(generation, &pin, false); err != nil || changed {
		t.Fatalf("same incarnation: changed=%v err=%v", changed, err)
	}
	pin.AuthorityEpoch++
	if changed, err := owner.Observe(generation, &pin, false); err != nil || changed {
		t.Fatalf("process-local epoch changed the member pin: %v %v", changed, err)
	}
	for _, invalid := range []PinnedMember{{MemberID: "bad", AuthorityEpoch: 1}} {
		if _, err := NewPinOwner(&invalid); err == nil {
			t.Fatalf("invalid initial pin accepted: %+v", invalid)
		}
		if _, err := owner.Observe(generation, &invalid, true); err == nil {
			t.Fatalf("invalid update accepted: %+v", invalid)
		}
	}
}

func TestBootstrapPinIsExactAndExclusiveWithManagedAuthority(t *testing.T) {
	profile := Profile{AdapterID: "codex", AdapterVersion: "test", SubjectNamespace: "codex", DisplayPrefix: "Codex", Description: "fixture"}
	pin := PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 7}
	body, err := BootstrapBodyWithAuthority(profile, "thread-1234", nil, &pin)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	var got PinnedMember
	if err := json.Unmarshal(fields["pinned_member"], &got); err != nil || got.MemberID != pin.MemberID || got.AuthorityEpoch != 0 {
		t.Fatalf("bootstrap pin=%+v err=%v", got, err)
	}
	if _, exists := fields["managed_owner"]; exists {
		t.Fatal("BYOC pin added managed authority")
	}
	if _, err := BootstrapBodyWithAuthority(profile, "thread-1234", &ManagedContext{}, &pin); err == nil {
		t.Fatal("accepted both authority kinds")
	}
	bad := pin
	bad.MemberID = "bad"
	if _, err := BootstrapBodyWithAuthority(profile, "thread-1234", nil, &bad); err == nil {
		t.Fatal("accepted malformed pin")
	}
	body, err = BootstrapBody(profile, "thread-1234")
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if _, exists := fields["pinned_member"]; exists {
		t.Fatal("initial lookup fabricated a pin")
	}
}

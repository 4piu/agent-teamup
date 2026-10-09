package claude

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestSameClaudeConnectorRebuildUsesCurrentPinAndCachesConflict(t *testing.T) {
	owner, _ := connectorchat.NewPinOwner(nil)
	old := connectorchat.PinnedMember{MemberID: claudeRouterMember(testSessionID), AuthorityEpoch: 4}
	calls := 0
	connector, err := NewBYOCConnector(connectorchat.WithPinOwner(context.Background(), owner), testSessionID, func(ctx context.Context, subject string) (Room, error) {
		calls++
		pin := connectorchat.PinnedMemberFromContext(ctx)
		if calls == 1 {
			if pin != nil {
				t.Fatal("invented initial pin")
			}
			return &fakeRoom{attachment: connectorchat.Attachment{MemberID: old.MemberID, AuthorityEpoch: old.AuthorityEpoch, NativeSubject: subject}, connected: true}, nil
		}
		if pin == nil || *pin != old {
			t.Fatalf("room rebuild omitted learned pin: %+v", pin)
		}
		return nil, connectorchat.ErrPinConflict
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, err := connector.bind(); err != nil {
		t.Fatal(err)
	}
	connector.mu.Lock()
	room := connector.room
	connector.detachFencedLocked(room, errors.New("non-permanent fence"))
	connector.mu.Unlock()
	_ = room.Close(context.Background())
	for i := 0; i < 3; i++ {
		if _, err := connector.bind(); !errors.Is(err, connectorchat.ErrPinConflict) {
			t.Fatalf("rebuild = %v", err)
		}
	}
	if calls != 2 || !connector.refusalUntil.IsZero() {
		t.Fatalf("conflict not permanently cached: calls=%d expiry=%v", calls, connector.refusalUntil)
	}
}

func TestRouterPinSurvivesSwitchBackAndOnlyFreshJoinCanChangeIt(t *testing.T) {
	old := connectorchat.PinnedMember{MemberID: claudeRouterMember(testSessionID), AuthorityEpoch: 3}
	newPin := connectorchat.PinnedMember{MemberID: claudeRouterMember("replacement"), AuthorityEpoch: 1}
	var seen []*connectorchat.PinnedMember
	replacement := false
	replayed := true
	factory := func(ctx context.Context, subject string) (Room, error) {
		pin := connectorchat.PinnedMemberFromContext(ctx)
		if subject == testSessionID {
			seen = append(seen, pin)
			if replacement && pin != nil && *pin == old {
				return nil, localroom.ErrMemberDismissed
			}
		}
		member := connectorchat.PinnedMember{MemberID: claudeRouterMember(subject), AuthorityEpoch: 1}
		if subject == testSessionID {
			member = old
			if replacement {
				member = newPin
			}
		}
		return &fakeRoom{attachment: connectorchat.Attachment{MemberID: member.MemberID, AuthorityEpoch: member.AuthorityEpoch, NativeSubject: subject}, connected: true}, nil
	}
	router, err := NewRouter(context.Background(), testSessionID, factory, func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: newPin.MemberID, AuthorityEpoch: newPin.AuthorityEpoch, Replayed: replayed}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = router.Close(context.Background()) })
	first, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	if err := router.switchTo(context.Background(), routerOtherSession); err != nil {
		t.Fatal(err)
	}
	other, err := router.resolve(routerOtherSession)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	replacement = true
	if err := router.switchTo(context.Background(), testSessionID); err != nil {
		t.Fatal(err)
	}
	returned, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := returned.readyBYOC(); !errors.Is(err, localroom.ErrMemberDismissed) {
		t.Fatalf("switch-back adopted replacement: %v", err)
	}
	if len(seen) != 2 || seen[0] != nil || seen[1] == nil || *seen[1] != old {
		t.Fatalf("host pin lost: %+v", seen)
	}
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "old-key"}); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replay changed pin: %v", err)
	}
	replayed = false
	_, result, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "fresh-key"})
	if err != nil || result.Outcome != "joined_ready" {
		t.Fatalf("fresh join: %+v %v", result, err)
	}
	if last := seen[len(seen)-1]; last == nil || *last != newPin {
		t.Fatalf("fresh join omitted new pin: %+v", last)
	}
}

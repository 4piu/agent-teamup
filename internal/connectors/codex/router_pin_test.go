package codex

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type leavingRouterRoom struct {
	*routerTestRoom
	causeMu sync.Mutex
	cause   error
}

func (r *leavingRouterRoom) TerminalCause() error {
	r.causeMu.Lock()
	defer r.causeMu.Unlock()
	return r.cause
}
func (r *leavingRouterRoom) Leave(context.Context, connectorchat.LeaveInput) (map[string]any, error) {
	r.causeMu.Lock()
	r.cause = localroom.ErrMemberDismissed
	r.causeMu.Unlock()
	r.fenceOnce.Do(func() { close(r.fenced) })
	return map[string]any{"result": "dismissed"}, nil
}

func TestThreadSlotPermanentRefusalRequiresFreshJoin(t *testing.T) {
	for _, scenario := range []string{"dismissed", "pin conflict", "leave"} {
		t.Run(scenario, func(t *testing.T) {
			old := connectorchat.PinnedMember{MemberID: codexRouterMember(testThreadID), AuthorityEpoch: 1}
			fresh := connectorchat.PinnedMember{MemberID: codexRouterMember("new incarnation"), AuthorityEpoch: 1}
			var builds atomic.Int32
			replayed := true
			factory := func(_ context.Context, lifetime context.Context, subject string) (pushRoom, error) {
				builds.Add(1)
				pin := connectorchat.PinnedMemberFromContext(lifetime)
				if pin != nil && *pin == fresh {
					r := newRouterTestRoom(subject)
					r.attachment.MemberID = fresh.MemberID
					return r, nil
				}
				if scenario == "dismissed" {
					return nil, localroom.ErrMemberDismissed
				}
				r := newRouterTestRoom(subject)
				if scenario == "pin conflict" {
					r.attachment.MemberID = fresh.MemberID
					return r, nil
				}
				return &leavingRouterRoom{routerTestRoom: r}, nil
			}
			router := newBYOCRouter(context.Background(), nil, factory, func(context.Context, string, string) (localroom.JoinResult, error) {
				pin := old
				if !replayed {
					pin = fresh
				}
				return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: pin.MemberID, AuthorityEpoch: pin.AuthorityEpoch, Replayed: replayed, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
			})
			routerTestCleanup(t, router)
			_, slot, done, err := router.begin(context.Background(), routerRequest(testThreadID))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := slot.pins.ApplyJoin(old, false); err != nil {
				t.Fatal(err)
			}
			done()
			_, _, err = router.status(context.Background(), routerRequest(testThreadID), statusInput{})
			want := error(localroom.ErrMemberDismissed)
			if scenario == "pin conflict" {
				want = connectorchat.ErrPinConflict
			}
			if scenario == "leave" {
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err = router.leave(context.Background(), routerRequest(testThreadID), connectorchat.LeaveInput{IdempotencyKey: "leave"}); err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, want) {
				t.Fatalf("first refusal=%v", err)
			}
			for range 3 {
				if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); !errors.Is(err, want) {
					t.Fatalf("cached refusal=%v", err)
				}
			}
			if builds.Load() != 1 {
				t.Fatalf("repeated refusal rebuilt %d rooms", builds.Load())
			}
			_, result, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "replay"})
			if err != nil || result.Outcome != "joined_offline" || builds.Load() != 1 {
				t.Fatalf("replay cleared refusal: %+v %v builds=%d", result, err, builds.Load())
			}
			replayed = false
			_, result, err = router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "fresh"})
			if err != nil || result.Outcome != "joined_ready" || builds.Load() != 2 {
				t.Fatalf("fresh join: %+v %v builds=%d", result, err, builds.Load())
			}
			router.rememberRefusal(slot, &old, localroom.ErrMemberDismissed)
			if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
				t.Fatalf("late old fence poisoned fresh pin: %v", err)
			}
			if builds.Load() != 2 {
				t.Fatalf("fresh attachment rebuilt %d rooms", builds.Load())
			}
		})
	}
}

func TestThreadSlotPinSurvivesReplacementAndRejectsJoinReplay(t *testing.T) {
	old := connectorchat.PinnedMember{MemberID: codexRouterMember(testThreadID), AuthorityEpoch: 2}
	newPin := connectorchat.PinnedMember{MemberID: codexRouterMember("replacement"), AuthorityEpoch: 1}
	var mu sync.Mutex
	var seen []*connectorchat.PinnedMember
	replacement, replayed := false, true
	factory := func(_ context.Context, lifetime context.Context, subject string) (pushRoom, error) {
		mu.Lock()
		defer mu.Unlock()
		pin := connectorchat.PinnedMemberFromContext(lifetime)
		room := newRouterTestRoom(subject)
		if subject == testThreadID {
			seen = append(seen, pin)
			room.attachment.MemberID, room.attachment.AuthorityEpoch = old.MemberID, old.AuthorityEpoch
			if replacement {
				if pin == nil || *pin != newPin {
					return nil, localroom.ErrMemberDismissed
				}
				room.attachment.MemberID, room.attachment.AuthorityEpoch = newPin.MemberID, newPin.AuthorityEpoch
			}
		}
		return room, nil
	}
	router := newBYOCRouter(context.Background(), nil, factory, func(context.Context, string, string) (localroom.JoinResult, error) {
		mu.Lock()
		defer mu.Unlock()
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: newPin.MemberID, AuthorityEpoch: newPin.AuthorityEpoch, Replayed: replayed, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	replacement = true
	mu.Unlock()
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); !errors.Is(err, localroom.ErrMemberDismissed) {
		t.Fatalf("replacement adopted: %v", err)
	}
	mu.Lock()
	if len(seen) != 2 || seen[0] != nil || seen[1] == nil || *seen[1] != old {
		t.Fatalf("pin lost: %+v", seen)
	}
	mu.Unlock()
	if _, _, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "old-key"}); !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("replay changed pin: %v", err)
	}
	mu.Lock()
	replayed = false
	mu.Unlock()
	_, result, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "fresh-key"})
	if err != nil || result.Outcome != "joined_ready" {
		t.Fatalf("fresh join: %+v %v", result, err)
	}
}

package chat

import (
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
)

func drainedGate(t *testing.T) *activity.Gate {
	t.Helper()
	gate := activity.New(activity.Config{StartupGrace: time.Millisecond, IdleTimeout: time.Millisecond, Recheck: time.Millisecond})
	gate.SetReady()
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
	return gate
}

func TestHoldCreatorsAreRefusedAfterGateDrain(t *testing.T) {
	room := newRoomFixture(t)
	room.repo.gate = drainedGate(t)
	if _, err := room.repo.StartDeliveryInput(room.ctx, room.actor, StartDeliveryInputRequest{Kind: "backlog", IdempotencyKey: "after-drain"}); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("input start after drain = %v", err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, DismissRequest{IdempotencyKey: "after-drain", ExpectedRevision: 1}); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("dismissal after drain = %v", err)
	}
}

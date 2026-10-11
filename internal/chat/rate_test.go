package chat

import (
	"errors"
	"testing"
	"time"
)

func TestCreateRateActorProjectSharingRefillReplayAndInvalidExemption(t *testing.T) {
	t.Run("operator messages share actor", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 2, CreateActorPerMinute: 1,
			CreateProjectBurst: 20, CreateProjectPerMinute: 20,
		}})
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "rate-first", []string{room.boot.Human.ID})); err != nil {
			t.Fatal(err)
		}
		second, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "rate-second", []string{room.boot.Human.ID}))
		if err != nil {
			t.Fatal(err)
		}
		beforeMessages := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "rate-third", []string{room.boot.Human.ID})); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("shared actor limit = %v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", beforeMessages)
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", beforeEvents)

		// Durable replay precedes rate charging.
		replay, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "rate-second", []string{room.boot.Human.ID}))
		if err != nil || !replay.Replayed || replay.Message.ID != second.Message.ID {
			t.Fatalf("rate-exempt replay = %#v, %v", replay, err)
		}

		room.clock.Advance(time.Minute)
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "rate-after-refill", []string{room.boot.Human.ID})); err != nil {
			t.Fatalf("refilled create bucket = %v", err)
		}
	})

	t.Run("invalid request does not charge", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 1, CreateActorPerMinute: 1,
			CreateProjectBurst: 10, CreateProjectPerMinute: 10,
		}})
		invalid := basicMessageRequest(room, "invalid-rate", []string{room.boot.Human.ID})
		invalid.Priority = "impossible"
		if _, err := room.repo.SendMessage(room.ctx, room.actor, invalid); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("invalid request = %v", err)
		}
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "valid-after-invalid", []string{room.boot.Human.ID})); err != nil {
			t.Fatalf("invalid request consumed rate = %v", err)
		}
	})

	t.Run("project scope across actors", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 10, CreateActorPerMinute: 10,
			CreateProjectBurst: 2, CreateProjectPerMinute: 1,
		}})
		first := mustAttachAgent(t, room, "rate-project-first")
		second := mustAttachAgent(t, room, "rate-project-second")
		third := mustAttachAgent(t, room, "rate-project-third")
		for index, agent := range []AgentAttachment{first, second} {
			request := basicMessageRequest(room, "project-rate-"+string(rune('a'+index)), []string{room.boot.Human.ID})
			if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), request); err != nil {
				t.Fatal(err)
			}
		}
		before := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
		_, err := room.repo.SendMessage(room.ctx, ActorFromSession(third.Issued.Session),
			basicMessageRequest(room, "project-rate-c", []string{room.boot.Human.ID}))
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("project create limit = %v", err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", before)
		var detail *RateLimitError
		if !errors.As(err, &detail) || detail.Scope != "project" || detail.RetryAfter <= 0 {
			t.Fatalf("rate detail = %#v", detail)
		}
	})

	t.Run("paired buckets charge atomically", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{RateLimits: RateLimits{
			CreateActorBurst: 1, CreateActorPerMinute: 1,
			CreateProjectBurst: 2, CreateProjectPerMinute: 1,
		}})
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "paired-operator-first", []string{room.boot.Human.ID})); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, "paired-operator-rejected", []string{room.boot.Human.ID})); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("actor rejection = %v", err)
		}
		firstAgent := mustAttachAgent(t, room, "paired-agent-first")
		if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(firstAgent.Issued.Session),
			basicMessageRequest(room, "paired-agent-accepted", []string{room.boot.Human.ID})); err != nil {
			t.Fatalf("actor rejection consumed project token: %v", err)
		}
		secondAgent := mustAttachAgent(t, room, "paired-agent-second")
		if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(secondAgent.Issued.Session),
			basicMessageRequest(room, "paired-project-rejected", []string{room.boot.Human.ID})); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("project bucket was not exhausted = %v", err)
		}
	})
}

package chat

import (
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestHumanStatusTransitions(t *testing.T) {
	room := newRoomFixtureWithSessions(t, Config{}, session.Config{LeaseDuration: time.Hour})
	set := func(state string, automatic bool) HumanStatus {
		t.Helper()
		idleMinutes := 0
		if state == HumanAway && automatic {
			idleMinutes = 5
		}
		status, err := room.repo.SetHumanStatus(room.ctx, room.actor, state, automatic, idleMinutes)
		if err != nil {
			t.Fatalf("set %s automatic=%v: %v", state, automatic, err)
		}
		return status
	}
	events := func() int {
		return queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'")
	}
	member, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || member.HumanStatus == nil || member.HumanStatus.State != HumanAvailable || member.HumanStatus.Automatic {
		t.Fatalf("initial = %+v, %v", member.HumanStatus, err)
	}
	before := events()
	// A manual busy is never overridden by a late automatic away.
	if got := set(HumanBusy, false); got.State != HumanBusy {
		t.Fatalf("busy = %+v", got)
	}
	if got := set(HumanAway, true); got.State != HumanBusy || got.Automatic {
		t.Fatalf("late automatic away over busy = %+v", got)
	}
	// Automatic available returns only from an automatic away.
	if got := set(HumanAvailable, true); got.State != HumanBusy {
		t.Fatalf("automatic available over busy = %+v", got)
	}
	if got := set(HumanAway, false); got.State != HumanAway || got.Automatic {
		t.Fatalf("manual away = %+v", got)
	}
	if got := set(HumanAvailable, true); got.State != HumanAway {
		t.Fatalf("automatic available over manual away = %+v", got)
	}
	// A manual available does not prevent automatic away after the idle time.
	room.clock.Advance(5 * time.Minute)
	set(HumanAvailable, false)
	if got := set(HumanAway, true); got.State != HumanAway || !got.Automatic {
		t.Fatalf("automatic away from available = %+v", got)
	}
	if got := set(HumanAvailable, true); got.State != HumanAvailable || got.Automatic {
		t.Fatalf("automatic available from automatic away = %+v", got)
	}
	// Changes: busy, away, available, automatic away, automatic available.
	// The four no-ops emit nothing.
	if got := events() - before; got != 5 {
		t.Fatalf("member.updated events = %d, want 5", got)
	}
	set(HumanAvailable, false) // already available: no-op
	if got := events() - before; got != 5 {
		t.Fatalf("no-op emitted an event: %d", got)
	}
	if _, err := room.repo.SetHumanStatus(room.ctx, room.actor, HumanBusy, true, 0); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("automatic busy = %v", err)
	}
	if _, err := room.repo.SetHumanStatus(room.ctx, room.actor, "lunch", false, 0); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("unknown state = %v", err)
	}
	// Durable across a restart.
	set(HumanBusy, false)
	reopened, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	member, err = reopened.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || member.HumanStatus.State != HumanBusy {
		t.Fatalf("after reopen = %+v, %v", member.HumanStatus, err)
	}
}

func TestAutomaticAwayUsesRoomActivity(t *testing.T) {
	room := newRoomFixtureWithSessions(t, Config{}, session.Config{LeaseDuration: time.Hour})
	other, err := room.repo.IssueOperatorSession(room.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	tryAway := func(repo *Repository, minutes int) (HumanStatus, error) {
		t.Helper()
		return repo.SetHumanStatus(room.ctx, ActorFromSession(other.Session), HumanAway, true, minutes)
	}
	expectRefusal := func(repo *Repository, minutes int, retryAfter time.Duration) {
		t.Helper()
		before, err := repo.GetMember(room.ctx, room.boot.Human.ID)
		if err != nil {
			t.Fatal(err)
		}
		events := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'")
		var refusal *HumanActiveElsewhereError
		if _, err := tryAway(repo, minutes); !errors.As(err, &refusal) || refusal.RetryAfter != retryAfter {
			t.Fatalf("automatic away refusal = %v (%+v), want %v", err, refusal, retryAfter)
		}
		after, err := repo.GetMember(room.ctx, room.boot.Human.ID)
		if err != nil || after.Revision != before.Revision || *after.HumanStatus != *before.HumanStatus {
			t.Fatalf("refusal changed status/revision: before=%+v after=%+v err=%v", before.HumanStatus, after.HumanStatus, err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'", events)
	}
	expectAway := func(repo *Repository, minutes int) {
		t.Helper()
		events := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'")
		if status, err := tryAway(repo, minutes); err != nil || status.State != HumanAway || !status.Automatic {
			t.Fatalf("automatic away = %+v %v", status, err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'", events+1)
	}

	room.clock.Advance(4 * time.Minute)
	expectRefusal(room.repo, 5, time.Minute)
	room.clock.Advance(time.Minute)
	expectAway(room.repo, 5)

	if _, err := room.repo.SetHumanStatus(room.ctx, room.actor, HumanAvailable, true, 0); err != nil {
		t.Fatal(err)
	}
	events := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'")
	if err := room.repo.RecordHumanActivity(room.ctx, room.actor); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'", events)
	room.clock.Advance(9 * time.Minute)
	expectRefusal(room.repo, 10, time.Minute)
	room.clock.Advance(time.Minute)
	expectAway(room.repo, 10)

	if _, err := room.repo.SetHumanStatus(room.ctx, room.actor, HumanAvailable, true, 0); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.BeginDrain() })
	expectRefusal(reopened, 5, 5*time.Minute)
}

func TestHumanActivityRestoresOnlyAutomaticAway(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     string
		automatic bool
		want      string
		revisions int64
	}{
		{"automatic away", HumanAway, true, HumanAvailable, 1},
		{"manual away", HumanAway, false, HumanAway, 0},
		{"busy", HumanBusy, false, HumanBusy, 0},
		{"available", HumanAvailable, false, HumanAvailable, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := newRoomFixtureWithSessions(t, Config{}, session.Config{LeaseDuration: time.Hour})
			idleMinutes := 0
			if tc.automatic {
				idleMinutes = 5
				room.clock.Advance(5 * time.Minute)
			}
			if _, err := room.repo.SetHumanStatus(room.ctx, room.actor, tc.state, tc.automatic, idleMinutes); err != nil {
				t.Fatal(err)
			}
			before, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
			if err != nil {
				t.Fatal(err)
			}
			const eventsSQL = "SELECT count(*) FROM durable_events WHERE event_type = 'member.updated'"
			events := queryCount(t, room.store.DB(), eventsSQL)
			room.clock.Advance(time.Second)

			if err := room.repo.RecordHumanActivity(room.ctx, room.actor); err != nil {
				t.Fatal(err)
			}
			after, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.HumanStatus == nil || after.HumanStatus.State != tc.want || after.HumanStatus.Automatic {
				t.Fatalf("status after activity = %+v, want %q with automatic false", after.HumanStatus, tc.want)
			}
			if tc.revisions == 0 && *after.HumanStatus != *before.HumanStatus {
				t.Fatalf("activity changed status metadata: before=%+v after=%+v", before.HumanStatus, after.HumanStatus)
			}
			if got := after.Revision - before.Revision; got != tc.revisions {
				t.Fatalf("revision delta = %d, want %d", got, tc.revisions)
			}
			assertCount(t, room.store.DB(), eventsSQL, events+int(tc.revisions))
		})
	}
}

func TestHumanActivityAndAutomaticAwayOrdering(t *testing.T) {
	for _, awayFirst := range []bool{true, false} {
		name := "activity before away"
		if awayFirst {
			name = "away before activity"
		}
		t.Run(name, func(t *testing.T) {
			room := newRoomFixtureWithSessions(t, Config{}, session.Config{LeaseDuration: time.Hour})
			other, err := room.repo.IssueOperatorSession(room.ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			away := func() (HumanStatus, error) {
				return room.repo.SetHumanStatus(room.ctx, ActorFromSession(other.Session), HumanAway, true, 5)
			}
			room.clock.Advance(5 * time.Minute)
			if awayFirst {
				status, err := away()
				if err != nil || status.State != HumanAway || !status.Automatic {
					t.Fatalf("automatic away before activity = %+v, %v", status, err)
				}
			}
			if err := room.repo.RecordHumanActivity(room.ctx, room.actor); err != nil {
				t.Fatal(err)
			}
			if !awayFirst {
				room.clock.Advance(time.Second)
				var refusal *HumanActiveElsewhereError
				if _, err := away(); !errors.As(err, &refusal) || refusal.RetryAfter != 5*time.Minute-time.Second {
					t.Fatalf("automatic away after activity = %v (%+v), want active_elsewhere with 4m59s remaining", err, refusal)
				}
			}
			human, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
			if err != nil {
				t.Fatal(err)
			}
			if human.HumanStatus == nil || human.HumanStatus.State != HumanAvailable || human.HumanStatus.Automatic {
				t.Fatalf("final status = %+v, want available with automatic false", human.HumanStatus)
			}
		})
	}
}

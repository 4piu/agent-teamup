package chat

import (
	"errors"
	"testing"
)

func TestHumanStatusTransitions(t *testing.T) {
	room := newRoomFixture(t)
	set := func(state string, automatic bool) HumanStatus {
		t.Helper()
		status, err := room.repo.SetHumanStatus(room.ctx, room.actor, state, automatic)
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
	// Best effort: a late automatic away after a manual available lands.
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
	if _, err := room.repo.SetHumanStatus(room.ctx, room.actor, HumanBusy, true); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("automatic busy = %v", err)
	}
	if _, err := room.repo.SetHumanStatus(room.ctx, room.actor, "lunch", false); !errors.Is(err, ErrInvalidRequest) {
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

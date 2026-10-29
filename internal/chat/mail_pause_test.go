package chat

import (
	"encoding/json"
	"testing"
)

func TestMailPauseEmitsLiveMember(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "pause-publication")
	observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	if _, err := room.repo.DrainLive(observer); err != nil {
		t.Fatal(err)
	}
	for _, paused := range []bool{true, false} {
		if err := room.repo.SetMailPaused(room.ctx, agent.Member.ID, paused); err != nil {
			t.Fatal(err)
		}
		events, err := room.repo.DrainLive(observer)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0].Kind != "live.member" || events[0].Member == nil || events[0].Member.MemberID != agent.Member.ID || events[0].Member.Member.MailPaused != paused {
			t.Fatalf("SetMailPaused(%v) must emit one live.member with its new value: %+v", paused, events)
		}
	}
}

func TestMailPauseCanonicalAndLiveProjection(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "pause")
	for _, paused := range []bool{false, true, false} {
		if err := room.repo.SetMailPaused(room.ctx, a.Member.ID, paused); err != nil {
			t.Fatal(err)
		}
		m, err := room.repo.GetMember(room.ctx, a.Member.ID)
		if err != nil || m.MailPaused != paused {
			t.Fatalf("member=%+v %v", m, err)
		}
		live := room.repo.live.memberProjectionLocked(a.Member.ID)
		for _, value := range []any{m, live} {
			raw, e := json.Marshal(value)
			if e != nil {
				t.Fatal(e)
			}
			var d map[string]any
			if e = json.Unmarshal(raw, &d); e != nil {
				t.Fatal(e)
			}
			if v, ok := d["mail_paused"]; !ok || v != paused {
				t.Fatalf("wire=%s", raw)
			}
			if _, legacy := d["delivery_paused"]; legacy {
				t.Fatalf("R-1 predecessor pause field remains: %s", raw)
			}
		}
	}
	human, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(human)
	var d map[string]any
	_ = json.Unmarshal(raw, &d)
	if _, ok := d["mail_paused"]; ok {
		t.Fatal("human has agent flag")
	}
	if _, legacy := d["delivery_paused"]; legacy {
		t.Fatal("human has predecessor pause field")
	}
	if err := room.repo.SetMailPaused(room.ctx, human.ID, true); err == nil {
		t.Fatal("human setter accepted")
	}
}

func TestMailPauseFailureAndRestart(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "pause-restart")
	if err := room.repo.SetMailPaused(room.ctx, a.Member.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_pause BEFORE UPDATE OF mail_paused ON agent_members BEGIN SELECT RAISE(ABORT,'pause fault'); END`); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.SetMailPaused(room.ctx, a.Member.ID, false); err == nil {
		t.Fatal("write fault accepted")
	}
	live := room.repo.live.memberProjectionLocked(a.Member.ID)
	if !live.Member.MailPaused {
		t.Fatal("failed write changed live state")
	}
	restartR8Room(t, room, Config{}, "pause-restart")
	m, err := room.repo.GetMember(room.ctx, a.Member.ID)
	if err != nil || !m.MailPaused {
		t.Fatalf("restart lost flag: %+v %v", m, err)
	}
}

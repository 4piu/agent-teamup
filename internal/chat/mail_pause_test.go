package chat

import (
	"encoding/json"
	"testing"
)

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

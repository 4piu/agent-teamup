package chat

import "testing"

func TestAgentSessionRecordsMemberAuthorityEpoch(t *testing.T) {
	room := newRoomFixture(t)
	db := room.store.DB()

	first := mustAttachAgent(t, room, "epoch-agent")
	if first.Issued.Session.MemberEpoch != 1 {
		t.Fatalf("issued member epoch = %d, want 1", first.Issued.Session.MemberEpoch)
	}
	assertCountArgs(t, db, "SELECT count(*) FROM logical_sessions WHERE session_id = ? AND member_epoch = 1", 1, first.Issued.Session.ID)
	assertCountArgs(t, db, "SELECT count(*) FROM logical_sessions WHERE session_id = ? AND member_epoch IS NULL", 1, room.operator.Session.ID)

	if _, err := room.repo.CloseSession(room.ctx, first.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE members SET authority_epoch = 4 WHERE member_id = ?", first.Member.ID); err != nil {
		t.Fatal(err)
	}
	second := mustAttachAgent(t, room, "epoch-agent")
	if second.Member.ID != first.Member.ID {
		t.Fatalf("reattach created member %s, want %s", second.Member.ID, first.Member.ID)
	}
	if second.Issued.Session.MemberEpoch != 4 {
		t.Fatalf("issued member epoch = %d, want 4", second.Issued.Session.MemberEpoch)
	}
	assertCountArgs(t, db, "SELECT count(*) FROM logical_sessions WHERE session_id = ? AND member_epoch = 4", 1, second.Issued.Session.ID)
}

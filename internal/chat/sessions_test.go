package chat

import (
	"errors"
	"github.com/4piu/agent-teamup/internal/session"
	"strings"
	"testing"
)

func TestHumanTabReplacementAndCleanup(t *testing.T) {
	room := newRoomFixture(t)
	key := session.HumanKey{Client: "client-a", Tab: strings.Repeat("a", 32)}
	first, err := room.repo.IssueOperatorSession(room.ctx, true, key)
	if err != nil {
		t.Fatal(err)
	}
	otherKey := session.HumanKey{Client: "client-a", Tab: strings.Repeat("b", 32)}
	other, err := room.repo.IssueOperatorSession(room.ctx, true, otherKey)
	if err != nil {
		t.Fatal(err)
	}
	next, err := room.repo.IssueOperatorSession(room.ctx, true, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.LookupSession(room.ctx, first.Handle); !errors.Is(err, session.ErrSessionReplaced) {
		t.Fatalf("old = %v", err)
	}
	for _, h := range []session.Credential{other.Handle, next.Handle, room.operator.Handle} {
		if _, err := room.repo.LookupSession(room.ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	member, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || !member.Online {
		t.Fatalf("presence %v %v", member, err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "revoked", first.Session.ID)
	assertString(t, room.store.DB(), "SELECT close_code FROM logical_sessions WHERE session_id = ?", "replaced", first.Session.ID)
	room.clock.Advance(session.DefaultLeaseDuration)
	if err := room.repo.SweepEndedSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM logical_sessions WHERE session_id = ?", 0, first.Session.ID)
	if _, err := room.repo.LookupSession(room.ctx, first.Handle); !errors.Is(err, session.ErrUnauthenticated) {
		t.Fatalf("purged = %v", err)
	}
}

func TestFailedHumanReplacementLeavesPriorSessionLive(t *testing.T) {
	room := newRoomFixture(t)
	key := session.HumanKey{Client: "client", Tab: strings.Repeat("a", 32)}
	first, err := room.repo.IssueOperatorSession(room.ctx, true, key)
	if err != nil {
		t.Fatal(err)
	}
	_, err = room.store.DB().Exec(`CREATE TRIGGER s5_reject BEFORE INSERT ON logical_sessions BEGIN SELECT RAISE(ABORT, 'injected admission failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.IssueOperatorSession(room.ctx, true, key); err == nil {
		t.Fatal("expected insert failure")
	}
	if _, err := room.repo.LookupSession(room.ctx, first.Handle); err != nil {
		t.Fatalf("prior session lost: %v", err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "active", first.Session.ID)
}

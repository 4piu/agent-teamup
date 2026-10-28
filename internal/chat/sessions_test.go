package chat

import (
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/session"
	"math/rand"
	"strings"
	"testing"
	"time"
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
	stream, _, err := room.repo.RegisterLive(room.ctx, first.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(stream)
	if _, err := room.repo.CaptureLive(room.ctx, stream); err != nil {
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
	key.Member = room.boot.Human.ID
	if current, ok := room.sessions.CurrentHumanSession(key); !ok || current.ID != first.Session.ID {
		t.Fatalf("failed admission lost prior index: %v %v", current, ok)
	}
	if events, err := room.repo.DrainLive(stream); err != nil || len(events) != 0 {
		t.Fatalf("failed admission changed prior stream: %v %v", events, err)
	}
	select {
	case <-stream.Done():
		t.Fatal("failed admission ended prior stream")
	default:
	}

}

func TestEndedSessionReferenceGuardsAndMemoryPurge(t *testing.T) {
	for _, kind := range []string{"sender", "acknowledgment", "current-agent"} {
		t.Run(kind, func(t *testing.T) {
			room := newRoomFixture(t)
			target, err := room.repo.IssueOperatorSession(room.ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "sender":
				_, err = room.repo.SendMessage(room.ctx, ActorFromSession(target.Session), basicMessageRequest(room, "retained-sender", []string{room.boot.Human.ID}))
			case "acknowledgment":
				incoming := mustSend(t, room, basicMessageRequest(room, "incoming-to-ack", []string{room.boot.Human.ID}))
				_, err = room.repo.AcknowledgeInbox(room.ctx, ActorFromSession(target.Session), room.boot.Human.ID, []string{incoming.Message.ID})
			case "current-agent":
				attached := mustAttachAgent(t, room, "retained-agent")
				target = attached.Issued
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = room.repo.CloseSession(room.ctx, target.Handle); err != nil {
				t.Fatal(err)
			}
			if kind == "current-agent" {
				_, err = room.store.DB().Exec("UPDATE agent_members SET current_session_id=? WHERE member_id=?", target.Session.ID, target.Session.ActingMemberID)
				if err != nil {
					t.Fatal(err)
				}
			}
			unused, err := room.repo.IssueOperatorSession(room.ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = room.repo.CloseSession(room.ctx, unused.Handle); err != nil {
				t.Fatal(err)
			}
			// At runtime fresh ended rows are retained for a whole current timeout.
			if err := room.repo.SweepEndedSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
			assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM logical_sessions WHERE session_id=?", 1, unused.Session.ID)
			room.clock.Advance(session.DefaultLeaseDuration)
			if err := room.repo.SweepEndedSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
			assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM logical_sessions WHERE session_id=?", 0, unused.Session.ID)
			assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM logical_sessions WHERE session_id=?", 1, target.Session.ID)
			if _, err = room.sessions.Lookup(target.Handle); !errors.Is(err, session.ErrUnauthenticated) {
				t.Fatalf("referenced durable row retained bearer memory: %v", err)
			}
			if err := DeleteEndedSessionsAtStartup(room.ctx, room.store); err != nil {
				t.Fatal(err)
			}
			assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM logical_sessions WHERE session_id=?", 1, target.Session.ID)
		})
	}
}

func TestStartupCleanupSkipsAgeButKeepsActiveSessions(t *testing.T) {
	room := newRoomFixture(t)
	ended, err := room.repo.IssueOperatorSession(room.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, ended.Handle); err != nil {
		t.Fatal(err)
	}
	if err := DeleteEndedSessionsAtStartup(room.ctx, room.store); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM logical_sessions WHERE session_id=?", 0, ended.Session.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM logical_sessions WHERE session_id=?", 1, room.operator.Session.ID)
}

func TestHumanReplacementDrainsRoomTerminalWithoutOfflinePresence(t *testing.T) {
	room := newRoomFixture(t)
	key := session.HumanKey{Client: "client", Tab: strings.Repeat("c", 32)}
	first, err := room.repo.IssueOperatorSession(room.ctx, true, key)
	if err != nil {
		t.Fatal(err)
	}
	stream, _, err := room.repo.RegisterLive(room.ctx, first.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(stream)
	if _, err := room.repo.CaptureLive(room.ctx, stream); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.IssueOperatorSession(room.ctx, true, key); err != nil {
		t.Fatal(err)
	}
	events, err := room.repo.DrainLive(stream)
	if err != nil || len(events) != 1 || events[0].Kind != "connection.closed" || events[0].Connection.Reason != "replaced" {
		t.Fatalf("terminal %v %v", events, err)
	}
	select {
	case <-stream.Done():
	default:
		t.Fatal("terminal not drained before ending stream")
	}
	human, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || !human.Online {
		t.Fatal("replacement interrupted human presence")
	}
}

func TestHumanRepositoryPresenceModel(t *testing.T) {
	room := newRoomFixture(t)
	if _, err := room.repo.CloseSession(room.ctx, room.operator.Handle); err != nil {
		t.Fatal(err)
	}
	type expected struct {
		issued  session.Issued
		expires time.Time
	}
	current := map[int]expected{}
	rng := rand.New(rand.NewSource(531))
	keys := []session.HumanKey{{Client: "a", Tab: strings.Repeat("a", 32)}, {Client: "a", Tab: strings.Repeat("b", 32)}, {Client: "b", Tab: strings.Repeat("a", 32)}}
	for step := 0; step < 60; step++ {
		k := rng.Intn(len(keys))
		switch rng.Intn(6) {
		case 0, 1:
			issued, err := room.repo.IssueOperatorSession(room.ctx, true, keys[k])
			if err != nil {
				t.Fatal(err)
			}
			current[k] = expected{issued, issued.Session.ExpiresAt}
		case 2:
			if old, ok := current[k]; ok {
				if _, err := room.repo.CloseSession(room.ctx, old.issued.Handle); err != nil {
					t.Fatal(err)
				}
				delete(current, k)
			}
		case 3:
			if old, ok := current[k]; ok {
				got, err := room.repo.Heartbeat(room.ctx, old.issued.Handle)
				if !room.clock.Now().Before(old.expires) {
					if !errors.Is(err, session.ErrSessionExpired) {
						t.Fatal(err)
					}
					delete(current, k)
				} else {
					if err != nil {
						t.Fatal(err)
					}
					old.expires = got.ExpiresAt
					current[k] = old
				}
			}
		case 4:
			room.clock.Advance(100 * time.Second)
			if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
			if err := room.repo.SweepEndedSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
			for k, e := range current {
				if !room.clock.Now().Before(e.expires) {
					delete(current, k)
				}
			}
		case 5:
			manager, err := session.NewManager(fmt.Sprintf("restart-%d", step), session.Config{Clock: room.clock})
			if err != nil {
				t.Fatal(err)
			}
			repo, err := New(room.ctx, room.store, manager, Config{Clock: room.clock, Instructions: room.files})
			if err != nil {
				t.Fatal(err)
			}
			room.repo = repo
			room.sessions = manager
			current = map[int]expected{}
		}
		want := false
		for _, e := range current {
			want = want || room.clock.Now().Before(e.expires)
		}
		human, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
		if err != nil || human.Online != want {
			t.Fatalf("step %d presence online=%v want=%v err=%v", step, human.Online, want, err)
		}
	}
}

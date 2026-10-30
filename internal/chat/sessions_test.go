package chat

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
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
	assertSessionStatus(t, room.sessions, first.Session.ID, session.StatusReplaced)
	room.clock.Advance(session.DefaultLeaseDuration)
	room.sessions.PurgeEnded()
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
	bad := key
	bad.Client = ""
	if _, err := room.repo.IssueOperatorSession(room.ctx, true, bad); err == nil {
		t.Fatal("invalid issue accepted")
	}
	if _, err := room.repo.LookupSession(room.ctx, first.Handle); err != nil {
		t.Fatal(err)
	}
	key.Member = room.boot.Human.ID
	if current, ok := room.sessions.CurrentHumanSession(key); !ok || current.ID != first.Session.ID {
		t.Fatal("prior index lost")
	}
	if events, err := room.repo.DrainLive(stream); err != nil || len(events) != 0 {
		t.Fatalf("prior stream changed %v %v", events, err)
	}
	select {
	case <-stream.Done():
		t.Fatal("prior stream ended")
	default:
	}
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
			room.sessions.PurgeEnded()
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

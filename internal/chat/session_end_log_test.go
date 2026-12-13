package chat

import (
	"bytes"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

// captureLog collects what the room writes to its log while fn runs.
func captureLog(t *testing.T, room *roomFixture, fn func()) []string {
	t.Helper()
	var buffer bytes.Buffer
	log.SetOutput(&buffer)
	defer log.SetOutput(os.Stderr)
	fn()
	room.repo.agentSessions.flush()
	var found []string
	for _, line := range strings.Split(buffer.String(), "\n") {
		if strings.Contains(line, "Agent session for") {
			found = append(found, line[strings.Index(line, "Agent session for"):])
		}
	}
	return found
}

// Each way an agent's session ends is one line in the room's log, naming the
// member, which of its sessions and how it ended.
func TestAgentSessionEndsAreLogged(t *testing.T) {
	t.Run("its connector closed it", func(t *testing.T) {
		room := newRoomFixture(t)
		agent := mustAttachAgent(t, room, "ended-by-connector")
		got := captureLog(t, room, func() {
			if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
				t.Fatal(err)
			}
		})
		want := "Agent session for " + agent.Member.ID + " ended: its connector closed it."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("its lease expired", func(t *testing.T) {
		room := newRoomFixture(t)
		agent := mustAttachAgent(t, room, "ended-by-lease")
		got := captureLog(t, room, func() {
			room.clock.Advance(90 * time.Second)
			if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
			// A second pass finds nothing new.
			if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
		})
		want := "Agent session for " + agent.Member.ID + " ended: its lease expired."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("a new connection replaced it", func(t *testing.T) {
		room := newRoomFixture(t)
		request := testAgentRequest("ended-by-replacement")
		first := mustAttachAgent(t, room, "ended-by-replacement")
		got := captureLog(t, room, func() {
			if _, err := room.attachAgent(request); err != nil {
				t.Fatal(err)
			}
		})
		want := "Agent session for " + first.Member.ID + " ended: a new connection replaced it."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
		// The next end is the second session's.
		got = captureLog(t, room, func() {
			room.clock.Advance(90 * time.Second)
			if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
		})
		want = "Agent session for " + first.Member.ID + " ended: its lease expired."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("the member was dismissed", func(t *testing.T) {
		room := newRoomFixture(t)
		agent := mustAttachAgent(t, room, "ended-by-dismissal")
		got := captureLog(t, room, func() {
			if _, err := dismissMember(room, room.actor, agent.Member.ID); err != nil {
				t.Fatal(err)
			}
		})
		want := "Agent session for " + agent.Member.ID + " ended: the member was dismissed."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("the member left", func(t *testing.T) {
		room := newRoomFixture(t)
		agent := mustAttachAgent(t, room, "ended-by-detach")
		got := captureLog(t, room, func() {
			if _, err := room.repo.DetachCurrentSession(room.ctx, room.actor, agent.Member.ID, agent.Member.Revision); err != nil {
				t.Fatal(err)
			}
		})
		want := "Agent session for " + agent.Member.ID + " ended: the member left."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("the room stopped", func(t *testing.T) {
		room := newRoomFixture(t)
		first := mustAttachAgent(t, room, "ended-by-shutdown-1")
		second := mustAttachAgent(t, room, "ended-by-shutdown-2")
		got := captureLog(t, room, func() {
			if err := room.repo.ShutdownSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
		})
		seen := map[string]bool{}
		for _, line := range got {
			seen[line] = true
		}
		for _, id := range []string{first.Member.ID, second.Member.ID} {
			if !seen["Agent session for "+id+" ended: the room stopped."] {
				t.Fatalf("log = %q, missing a line for %s", got, id)
			}
		}
		if len(got) != 2 {
			t.Fatalf("log = %q, want one line per session", got)
		}
	})
	t.Run("its access was revoked", func(t *testing.T) {
		room := newRoomFixture(t)
		fenced := mustAttachAgent(t, room, "ended-by-fence")
		got := captureLog(t, room, func() {
			if !room.sessions.ClaimAgent(fenced.Member.ID, "ses_00000000000000000000000000", fenced.Issued.Session.ID) {
				t.Fatal("change current fence")
			}
			if _, err := room.repo.LookupSession(room.ctx, fenced.Issued.Handle); !errors.Is(err, ErrSessionFence) {
				t.Fatalf("lookup = %v", err)
			}
			// The same session is not logged again.
			_, _ = room.repo.LookupSession(room.ctx, fenced.Issued.Handle)
		})
		want := "Agent session for " + fenced.Member.ID + " ended: its access was revoked."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("the state that won names the end", func(t *testing.T) {
		// A connector's delete that arrives after the lease deadline finds the
		// session already expired: the line says so, not that the connector closed it.
		room := newRoomFixture(t)
		agent := mustAttachAgent(t, room, "late-delete")
		got := captureLog(t, room, func() {
			room.clock.Advance(90 * time.Second)
			_, _ = room.repo.CloseSession(room.ctx, agent.Issued.Handle)
		})
		want := "Agent session for " + agent.Member.ID + " ended: its lease expired."
		if len(got) != 1 || got[0] != want {
			t.Fatalf("log = %q, want %q", got, want)
		}
	})
	t.Run("an operator session writes no agent line", func(t *testing.T) {
		room := newRoomFixture(t)
		got := captureLog(t, room, func() {
			if _, err := room.repo.CloseSession(room.ctx, room.operator.Handle); err != nil {
				t.Fatal(err)
			}
		})
		if len(got) != 0 {
			t.Fatalf("log = %q", got)
		}
	})
}

// No session operation waits on the log: the line is written only after the
// repository lock it was recorded under is released.
func TestSessionEndLineIsWrittenAfterTheRepositoryUnlocks(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "written-after-unlock")
	var buffer bytes.Buffer
	log.SetOutput(&buffer)
	defer log.SetOutput(os.Stderr)
	room.repo.mu.Lock()
	ended := agent.Issued.Session
	ended.Status = session.StatusClosed
	room.repo.agentSessions.ended(ended, "")
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(buffer.String(), "Agent session for") {
		room.repo.mu.Unlock()
		t.Fatal("the line was written while the repository lock was held")
	}
	room.repo.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(buffer.String(), "Agent session for") {
		if time.Now().After(deadline) {
			t.Fatal("the line was never written")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

package chat

import (
	"fmt"
	"log"
	"sync"

	"github.com/4piu/agent-teamup/internal/session"
)

// agentSessionLog remembers which agent sessions the room has issued and not
// yet said how they ended, so each end is logged once, with the way it ended
// that the room learned of first. live is guarded by the repository lock, like
// the sessions it describes; the lines are written after that lock is free.
type agentSessionLog struct {
	live map[string]struct{} // session IDs issued and not yet ended in the log
	// afterUnlock returns once the repository lock the end was recorded under
	// has been released.
	afterUnlock func()
	mu          sync.Mutex // guards lines
	writeMu     sync.Mutex // keeps lines in order while they are written
	lines       []string
}

func (l *agentSessionLog) issue(sessionID string) {
	if l.live == nil {
		l.live = make(map[string]struct{})
	}
	l.live[sessionID] = struct{}{}
}

// ended says that an agent's session has ended, the first time it is told of
// it. The way is the terminal state the session manager reports, because
// another transition may have won a race with the one the caller made: a
// closed, expired or replaced state names itself, and only a revoked state
// takes the caller's reason (dismissal, leaving, shutdown or a fence), which
// may be empty where the caller only found the session already ended.
func (l *agentSessionLog) ended(s session.Session, revokedBy string) {
	if s.Role != session.RoleAgent || s.ActingMemberID == "" {
		return
	}
	if _, known := l.live[s.ID]; !known {
		return
	}
	var how string
	switch s.Status {
	case session.StatusClosed:
		how = endedByConnector
	case session.StatusExpired:
		how = endedByLease
	case session.StatusReplaced:
		how = endedByNewer
	case session.StatusRevoked:
		how = revokedBy
	}
	if how == "" {
		return
	}
	delete(l.live, s.ID)
	l.hold(fmt.Sprintf("Agent session for %s ended: %s.", s.ActingMemberID, how))
}

// hold keeps a line until the repository lock is released: the log may be
// slow, and no session operation waits on it.
func (l *agentSessionLog) hold(line string) {
	l.mu.Lock()
	l.lines = append(l.lines, line)
	l.mu.Unlock()
	go func() {
		if l.afterUnlock != nil {
			l.afterUnlock()
		}
		l.flush()
	}()
}

// flush writes the held lines in order. It never runs under the repository lock.
func (l *agentSessionLog) flush() {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	l.mu.Lock()
	lines := l.lines
	l.lines = nil
	l.mu.Unlock()
	for _, line := range lines {
		log.Print(line)
	}
}

const (
	endedByConnector = "its connector closed it"
	endedByLease     = "its lease expired"
	endedByNewer     = "a new connection replaced it"
	endedByDismissal = "the member was dismissed"
	endedByLeaving   = "the member left"
	endedByShutdown  = "the room stopped"
	endedByFence     = "its access was revoked"
)

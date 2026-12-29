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
	lines       []*heldLine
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

// heldLine is one line waiting for the repository lock it was recorded under
// to be released.
type heldLine struct {
	text  string
	ready bool
}

// hold keeps a line until the repository lock is released: the log may be
// slow, and no session operation waits on it. A line is written only once its
// own operation has unlocked, and never before an earlier line.
func (l *agentSessionLog) hold(text string) {
	line := &heldLine{text: text}
	l.mu.Lock()
	l.lines = append(l.lines, line)
	l.mu.Unlock()
	go func() {
		if l.afterUnlock != nil {
			l.afterUnlock()
		}
		l.mu.Lock()
		line.ready = true
		l.mu.Unlock()
		l.flush(false)
	}()
}

// flush writes the lines at the front of the queue whose operations have
// unlocked, in order. With force, the caller says every operation has unlocked.
// It never runs under the repository lock.
func (l *agentSessionLog) flush(force bool) {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	l.mu.Lock()
	n := 0
	for n < len(l.lines) && (force || l.lines[n].ready) {
		n++
	}
	lines := l.lines[:n:n]
	l.lines = l.lines[n:]
	l.mu.Unlock()
	for _, line := range lines {
		log.Print(line.text)
	}
}

const (
	endedByConnector     = "its connector closed it"
	endedByLease         = "its lease expired"
	endedByNewer         = "a new connection replaced it"
	endedByDismissal     = "the member was dismissed"
	endedByLeaving       = "the member left"
	endedByShutdown      = "the room stopped"
	endedByRevokedAccess = "its access was revoked"
)

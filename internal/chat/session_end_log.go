package chat

import (
	"log"

	"github.com/4piu/agent-teamup/internal/session"
)

// agentSessionLog remembers which agent sessions the room has issued and not
// yet said how they ended, so each end is logged once, with the way it ended
// that the room learned of first. It is guarded by the repository lock, like
// the sessions it describes.
type agentSessionLog struct {
	live map[string]struct{} // session IDs issued and not yet ended in the log
}

func (l *agentSessionLog) issue(sessionID string) {
	if l.live == nil {
		l.live = make(map[string]struct{})
	}
	l.live[sessionID] = struct{}{}
}

// ended writes one line for the end of an agent's session, the first time it
// is told of it.
func (l *agentSessionLog) ended(s session.Session, how string) {
	if s.Role != session.RoleAgent || s.ActingMemberID == "" {
		return
	}
	if _, known := l.live[s.ID]; !known {
		return
	}
	delete(l.live, s.ID)
	log.Printf("Agent session for %s ended: %s.", s.ActingMemberID, how)
}

// endedByStatus is ended for a session found already terminal, named by what
// ended it.
func (l *agentSessionLog) endedByStatus(s session.Session) {
	switch s.Status {
	case session.StatusExpired:
		l.ended(s, endedByLease)
	case session.StatusClosed:
		l.ended(s, endedByConnector)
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

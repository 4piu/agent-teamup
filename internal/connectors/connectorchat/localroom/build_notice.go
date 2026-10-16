package localroom

import "github.com/4piu/agent-teamup/internal/connectors/connectorchat"

// PendingConnectorBuildNotice is the notice earned by the current session, or
// nil once it was delivered or when the server reads the build as anything
// but different. A new attach resets it.
func (room *Room) PendingConnectorBuildNotice() *connectorchat.BuildNotice {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.closed || !room.pendingBuildNotice {
		return nil
	}
	return &connectorchat.BuildNotice{Text: connectorchat.ConnectorBuildNotice, SessionGeneration: room.session.generation}
}

// ConsumeConnectorBuildNotice spends the notice after a result carrying it
// was delivered. A result from an earlier session can't spend a newer one.
func (room *Room) ConsumeConnectorBuildNotice(shown *connectorchat.BuildNotice) bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed || shown == nil || !room.pendingBuildNotice || room.session.generation != shown.SessionGeneration {
		return false
	}
	room.pendingBuildNotice = false
	return true
}

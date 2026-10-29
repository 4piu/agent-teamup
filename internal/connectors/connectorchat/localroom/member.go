package localroom

import "github.com/4piu/agent-teamup/internal/connectors/connectorchat"

func (room *Room) OwnMember() connectorchat.Member {
	room.mu.RLock()
	defer room.mu.RUnlock()
	for _, m := range room.contextSnapshot.Members {
		if m.ID == room.attachment.MemberID {
			return m
		}
	}
	return connectorchat.Member{ID: room.attachment.MemberID}
}

package copilot

import (
	"context"
	"errors"
	"net/http"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func (room *copilotRoom) Leave(ctx context.Context, input connectorchat.LeaveInput) (map[string]any, error) {
	if err := room.closedErr(); err != nil {
		return nil, err
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return nil, errors.New("Teamup agent session is disconnected")
	}
	ctx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	a := room.Attachment()
	return connectorchat.LeaveOnce(ctx, connectorchat.PinnedMember{MemberID: a.MemberID, AuthorityEpoch: a.AuthorityEpoch}, input,
		func(ctx context.Context, body []byte, target *map[string]any) error {
			return roomRequest(ctx, current.client, http.MethodPost, "/v1/session:leave", body, current.handle, nil, target)
		},
		func() { room.markFenced(localroom.ErrMemberDismissed) })
}

func (room holdPresentingRoom) Leave(ctx context.Context, input connectorchat.LeaveInput) (map[string]any, error) {
	return connectorchat.ExecuteLeave(ctx, room.holdRoom, input)
}

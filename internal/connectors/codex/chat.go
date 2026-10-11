package codex

import "context"

func (room *localRoom) send(ctx context.Context, input sendRequest) (map[string]any, error) {
	return room.Room.Send(ctx, input)
}

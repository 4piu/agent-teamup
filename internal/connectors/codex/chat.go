package codex

import "context"

func (room *localRoom) snapshot(ctx context.Context) (map[string]any, error) {
	return room.Room.Snapshot(ctx)
}
func (room *localRoom) history(ctx context.Context, input historyRequest, inbox bool) (map[string]any, error) {
	return room.Room.History(ctx, input, inbox)
}
func (room *localRoom) send(ctx context.Context, input sendRequest) (map[string]any, error) {
	return room.Room.Send(ctx, input)
}
func (room *localRoom) acknowledge(ctx context.Context, throughSequence int64) (map[string]any, error) {
	return room.Room.Acknowledge(ctx, throughSequence)
}

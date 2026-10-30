package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

type adminCountingRoom struct {
	*persistentFakeRoom
	calls int
}

func (room *adminCountingRoom) RoomAdmin(ctx context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	room.calls++
	if connectorchat.IsPassive(ctx) {
		return connectorchat.RoomAdminResponse{}, errors.New("admin write was passive")
	}
	return connectorchat.RoomAdminResponse{Status: 201, Body: map[string]any{"id": "chn_test", "revision": json.Number("1")}}, nil
}

func TestOpenCodeRoomAdminPreflightAndFrame(t *testing.T) {
	room := &adminCountingRoom{persistentFakeRoom: newPersistentFakeRoom(connectorchat.Attachment{})}
	room.settingsErr = errors.New("policy unavailable")
	bridge := &presentedToolFixture{room: room}
	const input = `{"idempotency_key":"create-once","name":"Work <&>"}`
	saved := opencodeProjectSettings
	t.Cleanup(func() { opencodeProjectSettings = saved })
	opencodeProjectSettings = func(context.Context, string) (settings.Settings, error) {
		return settings.Settings{}, errors.New("policy unavailable")
	}
	if _, err := bridge.dispatch(context.Background(), "chat.create_channel", json.RawMessage(input)); err == nil || room.calls != 0 {
		t.Fatalf("policy preflight: calls=%d err=%v", room.calls, err)
	}
	opencodeProjectSettings = func(context.Context, string) (settings.Settings, error) { return settings.Defaults(), nil }
	room.settingsErr = nil
	if _, err := bridge.dispatch(context.Background(), "chat.create_channel", json.RawMessage(`{"idempotency_key":"k","name":"x","instruction":"bad"}`)); err == nil || room.calls != 0 {
		t.Fatalf("argument preflight: calls=%d err=%v", room.calls, err)
	}
	value, err := bridge.dispatch(context.Background(), "chat.create_channel", json.RawMessage(input))
	text, ok := value.(string)
	if err != nil || !ok || room.calls != 1 || !strings.Contains(text, `"result":"created"`) || strings.Contains(text, "Work") {
		t.Fatalf("result=%v calls=%d err=%v", value, room.calls, err)
	}
	if size, err := frameTextSize(text); err != nil || size > int(settings.Defaults().MaxToolResultBytes) {
		t.Fatalf("frame size=%d err=%v", size, err)
	}
}

func TestOpenCodeRoomAdminUsesAttachedSnapshot(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	saved := opencodeProjectSettings
	t.Cleanup(func() { opencodeProjectSettings = saved })
	opencodeProjectSettings = func(context.Context, string) (settings.Settings, error) {
		return settings.Settings{}, errors.New("policy unavailable")
	}
	_, err := owner.dispatch(context.Background(), "chat.create_channel", json.RawMessage(`{"idempotency_key":"k","name":"work"}`))
	if !errors.Is(err, connectorchat.ErrUnsupportedToolMethod) || fixture.buildCount() != 1 {
		t.Fatalf("attached snapshot was not used: err=%v builds=%d", err, fixture.buildCount())
	}
}

package hold

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestManagedHoldRoomAdminPreflightAndRenderedReceipt(t *testing.T) {
	wire := roomtest.NewWire()
	wire.Set("admin", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201, Body: `{"session_handle":"hold-admin","session":{"id":"ses_admin"},"member":{"id":"mem_00000000000000000000000004","authority_epoch":1},"channel_ids":[],"instructions":[]}`})
	wire.Set("admin", "POST", "/v1/channels", roomtest.Reply{Status: 201, Body: `{"id":"chn_test","revision":1,"name":"Work <&>"}`})
	wire.Set("admin", "DELETE", "/v1/session", roomtest.Reply{Status: 204})
	wire.Set("admin", "PUT", "/v1/session/agent-status", roomtest.Reply{Status: 200, Body: `{}`})
	server := roomtest.NewWireServer(t, wire, "admin")
	seedHoldPolicyWire(wire, "admin", server.ProjectID, "hold-admin", holdQAMember)
	room, err := localroom.NewWithSetup(context.Background(), connectorchat.Passive(context.Background()), localroom.Options{ProjectRoot: server.ProjectRoot, ExpectedRoomID: server.ProjectID, Subject: "123e4567-e89b-12d3-a456-426614174000", Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "Fixture", Description: "Hold test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	const input = `{"idempotency_key":"create-once","name":"Work <&>"}`
	saved := holdProjectSettings
	t.Cleanup(func() { holdProjectSettings = saved })
	holdProjectSettings = func(context.Context) (settings.Settings, error) {
		return settings.Settings{}, errors.New("policy unavailable")
	}
	if _, err := executeManagedTool(context.Background(), room, 1, "create_channel", []byte(input), nil); err == nil || wire.Count("admin", "POST", "/v1/channels") != 0 {
		t.Fatalf("policy preflight: %v", err)
	}
	holdProjectSettings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	if _, err := executeManagedTool(context.Background(), room, 1, "set_instruction", []byte(`{"channel_id":"chn_test","expected_revision":0}`), nil); err == nil {
		t.Fatal("missing text accepted")
	}
	raw, err := executeManagedTool(context.Background(), room, 2, "create_channel", []byte(input), &resultEnvelope{Kind: "mcp", ProtocolVersion: "2026-07-28", ServerName: "copilot", ServerVersion: "1"})
	var text string
	if err != nil || json.Unmarshal(raw, &text) != nil || !strings.Contains(text, `"result":"created"`) || strings.Contains(text, "Work") || wire.Count("admin", "POST", "/v1/channels") != 1 {
		t.Fatalf("receipt=%s err=%v", raw, err)
	}
	for _, request := range wire.Requests() {
		if request.Path == "/v1/channels" && (request.Intent != connectorchat.IntentUse || request.IdempotencyKey != "create-once") {
			t.Fatalf("request: %+v", request)
		}
	}
}

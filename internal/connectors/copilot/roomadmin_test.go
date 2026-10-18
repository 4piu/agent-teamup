package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestCopilotRoomAdminPreflightAndReceipt(t *testing.T) {
	o := ownerFixture(t)
	var calls atomic.Int32
	r := newTransportRoomWithLifetime(t, o.ctx, ownerRoundTrip(func(request *http.Request) (*http.Response, error) {
		// The ordinary access check that precedes the one-exchange write.
		if request.URL.Path == "/v1/project" && request.Method == http.MethodGet {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"project_id":"prj_test"}`))}, nil
		}
		if request.URL.Path == "/v1/channels" && request.Method == http.MethodPost {
			calls.Add(1)
			if request.Header.Get("Idempotency-Key") != "create-once" || request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentUse {
				t.Errorf("headers: %v", request.Header)
			}
			return &http.Response{StatusCode: 201, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"id":"chn_test","revision":1,"name":"Work <&>"}`))}, nil
		}
		return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	}), sharedRoomOptions{})
	var attachments atomic.Int32
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { attachments.Add(1); return r, nil }
	if _, err := o.dispatch(context.Background(), "chat.create_channel", json.RawMessage(`{"idempotency_key":"bad key","name":"work"}`)); err == nil || attachments.Load() != 0 {
		t.Fatalf("invalid input attached: %v %d", err, attachments.Load())
	}
	saved := copilotProjectSettings
	t.Cleanup(func() { copilotProjectSettings = saved })
	copilotProjectSettings = func(context.Context, string) (settings.Settings, error) {
		return settings.Settings{}, errors.New("policy unavailable")
	}
	const input = `{"idempotency_key":"create-once","name":"Work <&>"}`
	if _, err := o.dispatch(context.Background(), "chat.create_channel", json.RawMessage(input)); err == nil || calls.Load() != 0 {
		t.Fatalf("policy preflight: calls=%d err=%v", calls.Load(), err)
	}
	if attachments.Load() != 0 {
		t.Fatal("policy failure attached a room")
	}
	copilotProjectSettings = func(context.Context, string) (settings.Settings, error) { return settings.Defaults(), nil }
	value, err := o.dispatch(context.Background(), "chat.create_channel", json.RawMessage(input))
	text, ok := value.(string)
	if err != nil || !ok || calls.Load() != 1 || !strings.Contains(text, `"result":"created"`) || strings.Contains(text, "Work") {
		t.Fatalf("result=%v calls=%d err=%v", value, calls.Load(), err)
	}
}

func TestCopilotRoomAdminSchemas(t *testing.T) {
	for _, tool := range connectorchat.RoomAdminTools {
		schema := roomAdminSchema(tool)
		required := schema["required"].([]string)
		if schema["additionalProperties"] != false || schema["properties"] == nil || (tool != connectorchat.ToolWorkerMessage && len(required) == 0) {
			t.Fatalf("%s schema: %v", tool, schema)
		}
		encoded, err := json.Marshal(schema)
		if err != nil || strings.Contains(string(encoded), `"required":null`) {
			t.Fatalf("%s encoded schema: %s (%v)", tool, encoded, err)
		}
	}
	properties := roomAdminSchema(connectorchat.ToolSetChannelAgents)["properties"].(map[string]any)
	if properties["member_ids"].(map[string]any)["minItems"] != nil {
		t.Fatal("empty cohort must be accepted")
	}
}
